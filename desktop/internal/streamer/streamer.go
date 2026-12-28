package streamer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/unedtamps/orbit-desktop/internal/diag"
	"golang.org/x/time/rate"
)

const (
	defaultMaxPeersPerTorrent = 32
	defaultReadaheadBytes     = int64(20 << 20) // 20 MiB steady-state sequential readahead
	initialReadaheadBytes     = int64(6 << 20)  // 6 MiB tight startup/post-seek readahead
	readaheadRampBytes        = int64(4 << 20)  // widen to steady-state after 4 MiB served
	seekResetThresholdBytes   = int64(2 << 20)  // treat jumps > 2 MiB as seeks
	headPriorityBytes         = int64(4 << 20)  // first 4 MiB for instant start
	tailPriorityBytes         = int64(8 << 20)  // last 8 MiB (large MP4 moov atoms / MKV Cues)
	rateSampleMinInterval     = 250 * time.Millisecond
	rateSmoothingAlpha        = 0.35
	capEnforceInterval        = 5 * time.Second
	progressSyncInterval      = 1 * time.Second
)

var publicTrackers = [][]string{
	{"udp://tracker.opentrackr.org:1337/announce"},
	{"udp://open.stealth.si:80/announce"},
	{"udp://tracker.torrent.eu.org:451/announce"},
	{"udp://exodus.desync.com:6969/announce"},
	{"udp://open.demonii.com:1337/announce"},
	{"udp://tracker.dler.org:6969/announce"},
	{"http://tracker.opentrackr.org:1337/announce"},
}

var videoExtensions = map[string]string{
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".mkv":  "video/x-matroska",
	".webm": "video/webm",
	".mov":  "video/quicktime",
	".avi":  "video/x-msvideo",
}

// Options configures the streaming torrent engine.
type Options struct {
	RingBufferBytes    int64
	CacheDir           string // disk cache root when CacheMaxBytes > 0
	CacheMaxBytes      int64  // 0 = RAM-only RingStorage; >0 = capped disk cache with LRU
	MaxPeersPerTorrent int
	ReadaheadBytes     int64
	DHTCachePath       string
	Seed               SeedConfig
	Debug              bool
}

// FileInfo describes a file contained in the active torrent.
type FileInfo struct {
	Index   int    `json:"index"`
	Path    string `json:"path"`
	Name    string `json:"name"`
	Length  int64  `json:"length"`
	IsVideo bool   `json:"isVideo"`
}

// Stats is a snapshot of the active torrent stream state.
type Stats struct {
	State           string  `json:"state"`
	Title           string  `json:"title"`
	InfoHash        string  `json:"infoHash"`
	FileName        string  `json:"fileName"`
	FileIndex       int     `json:"fileIndex"`
	FileLength      int64   `json:"fileLength"`
	NumPeers        int     `json:"numPeers"`
	ActivePeers     int     `json:"activePeers"`
	DownloadRate    float64 `json:"downloadRate"`
	DownloadedBytes int64   `json:"downloadedBytes"`
	BufferPercent   float64 `json:"bufferPercent"`
	RingUsedBytes   int64   `json:"ringUsedBytes"`
	RingCapBytes    int64   `json:"ringCapBytes"`
	Ready           bool    `json:"ready"`
	RemuxAvailable  bool    `json:"remuxAvailable"`
	Error           string  `json:"error"`
}

// Engine manages a lightweight BitTorrent client backed by either an in-memory
// ring buffer or a capped LRU disk cache, and serves active streams over a
// local HTTP server.
type Engine struct {
	mu              sync.Mutex
	seedReconcileMu sync.Mutex
	client          *torrent.Client
	ring            *RingStorage
	diskCache       *DiskCacheStorage
	listener        net.Listener
	httpServer      *http.Server
	baseURL         string
	readaheadBytes  int64
	dhtCachePath    string
	ffmpegPath      string
	active          *Session
	closed          bool
	nextID          atomic.Uint64

	seedCfg         SeedConfig
	uploadLimiter   *rate.Limiter
	seeds           map[string]*seedEntry
	seedDone        chan struct{}
	seedWG          sync.WaitGroup
	pausedForLeech  bool
	totalUploadRate float64

	downloads map[string]*downloadEntry
	dlWG      sync.WaitGroup
}

// New initializes the BitTorrent client with either in-memory ring storage or
// a capped sparse-file disk cache, and starts the local HTTP streaming server
// on an ephemeral loopback port.
func New(opts Options) (*Engine, error) {
	if opts.RingBufferBytes <= 0 {
		opts.RingBufferBytes = defaultRingBufferBytes
	}
	if opts.MaxPeersPerTorrent <= 0 {
		opts.MaxPeersPerTorrent = defaultMaxPeersPerTorrent
	}
	if opts.ReadaheadBytes <= 0 {
		opts.ReadaheadBytes = defaultReadaheadBytes
	}

	cfg := torrent.NewDefaultClientConfig()

	var (
		ring      *RingStorage
		diskCache *DiskCacheStorage
		err       error
	)
	if opts.CacheMaxBytes > 0 && strings.TrimSpace(opts.CacheDir) != "" {
		diskCache, err = NewDiskCacheStorage(opts.CacheDir, opts.CacheMaxBytes)
		if err != nil {
			return nil, fmt.Errorf("init disk cache: %w", err)
		}
		diskCache.EnforceCap("")
		cfg.DefaultStorage = diskCache
	} else {
		ring = NewRingStorage(opts.RingBufferBytes)
		cfg.DefaultStorage = ring
	}

	opts.Seed = normalizeSeedConfig(opts.Seed)
	uploadLimit, uploadBurst := limiterParams(opts.Seed.MaxUploadKBps)
	uploadLimiter := rate.NewLimiter(uploadLimit, uploadBurst)

	cfg.DataDir = ""
	cfg.NoUpload = false
	cfg.UploadRateLimiter = uploadLimiter
	if diskCache != nil {
		cfg.Seed = true
		cfg.DisableAggressiveUpload = true
		cfg.DropMutuallyCompletePeers = true
	} else {
		cfg.Seed = false
	}
	cfg.DisableWebtorrent = true
	cfg.DisableWebseeds = false
	cfg.DropDuplicatePeerIds = true
	cfg.EstablishedConnsPerTorrent = opts.MaxPeersPerTorrent
	cfg.HalfOpenConnsPerTorrent = min(35, opts.MaxPeersPerTorrent)
	cfg.TotalHalfOpenConns = max(70, opts.MaxPeersPerTorrent*2)
	cfg.ListenPort = 0
	cfg.MaxAllocPeerRequestDataPerConn = 256 << 10
	if opts.Debug {
		cfg.Slogger = diag.Logger()
	} else {
		cfg.Slogger = slog.New(slog.DiscardHandler)
	}
	if opts.DHTCachePath != "" {
		cfg.DhtStartingNodes = makeDHTStartingNodes(opts.DHTCachePath)
	}

	closeStorage := func() {
		if diskCache != nil {
			_ = diskCache.Close()
		}
		if ring != nil {
			_ = ring.Close()
		}
	}

	cl, err := torrent.NewClient(cfg)
	if err != nil {
		closeStorage()
		return nil, fmt.Errorf("create torrent client: %w", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = cl.Close()
		closeStorage()
		return nil, fmt.Errorf("listen local stream server: %w", err)
	}

	ffmpegPath, _ := exec.LookPath("ffmpeg")

	e := &Engine{
		client:         cl,
		ring:           ring,
		diskCache:      diskCache,
		listener:       ln,
		baseURL:        fmt.Sprintf("http://%s", ln.Addr().String()),
		readaheadBytes: opts.ReadaheadBytes,
		dhtCachePath:   opts.DHTCachePath,
		ffmpegPath:     ffmpegPath,
		seedCfg:        opts.Seed,
		uploadLimiter:  uploadLimiter,
		seeds:          make(map[string]*seedEntry),
		downloads:      make(map[string]*downloadEntry),
	}
	if diskCache != nil {
		e.seedDone = make(chan struct{})
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/stream/", e.handleStream)
	if opts.Debug {
		mux.Handle("/debug/", diag.Handler())
	}

	e.httpServer = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		_ = e.httpServer.Serve(ln)
	}()

	diag.RegisterProvider("engine", e.DebugSnapshot)
	if opts.Debug {
		diag.Info("diag", "debug endpoint ready", "url", e.baseURL+"/debug/state")
	}

	if diskCache != nil {
		e.startSeedMonitor()
		if e.hasStartupSeedWork() {
			e.reconcileSeedsAsync()
		}
	}

	return e, nil
}

// DebugSnapshot returns a JSON-serializable snapshot of engine, active session,
// cache, and seeding state for /debug/state.
func (e *Engine) DebugSnapshot() any {
	if e == nil {
		return nil
	}
	sess := e.Active()
	out := map[string]any{
		"base_url":         e.baseURL,
		"ffmpeg_available": e.HasFFmpeg(),
		"cache":            e.CacheSummary(),
		"seeding":          e.SeedSummary(),
		"seed_config":      e.SeedConfig(),
		"downloads":        e.ActiveDownloads(),
	}
	if sess != nil {
		st := sess.Stats()
		out["active_session"] = map[string]any{
			"id":                   sess.ID(),
			"local_path":           sess.LocalPath(),
			"stats":                st,
			"contiguous_ahead_b0":  sess.ContiguousAheadBytes(0),
			"active_file_complete": sess.ActiveFileComplete(),
		}
	}
	return out
}

// HasFFmpeg reports whether ffmpeg is available for on-the-fly MP4 remuxing.
func (e *Engine) HasFFmpeg() bool {
	return e.ffmpegPath != ""
}

// Active returns the currently active streaming session, or nil if idle.
func (e *Engine) Active() *Session {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.active
}

// StartMagnet replaces any active torrent session, resets the ring buffer
// (when in RAM-only mode), adds the magnet URI, and asynchronously resolves
// metadata and selects the largest video file. It returns the Session
// immediately without blocking.
func (e *Engine) StartMagnet(ctx context.Context, magnetURI, displayTitle string) (*Session, error) {
	return e.StartMagnetWithMeta(ctx, magnetURI, CacheMeta{Title: displayTitle})
}

// StartMagnetWithMeta replaces any active session, records/updates cache
// metadata when disk caching is enabled, enforces the LRU cap (excluding the
// incoming infohash), and asynchronously resolves torrent metadata.
func (e *Engine) StartMagnetWithMeta(ctx context.Context, magnetURI string, meta CacheMeta) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	magnetURI = strings.TrimSpace(magnetURI)
	if magnetURI == "" {
		return nil, errors.New("magnet URI is required")
	}

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, errors.New("streamer engine is closed")
	}
	prev := e.active
	e.active = nil
	e.mu.Unlock()

	if prev != nil {
		e.detachActiveSeed(prev.infoHash)
		prev.stop()
	}
	if e.ring != nil {
		e.ring.Reset()
	}

	if spec, err := torrent.TorrentSpecFromMagnetUri(magnetURI); err == nil {
		incomingIH := normalizeInfoHash(spec.InfoHash.HexString())
		if incomingIH != "" {
			e.stopSeedForEviction(incomingIH)
		}
	}

	t, err := e.client.AddMagnet(magnetURI)
	if err != nil {
		return nil, fmt.Errorf("add magnet: %w", err)
	}

	if magnetTrackerCount(magnetURI) < 3 {
		t.AddTrackers(publicTrackers)
	}

	ih := normalizeInfoHash(t.InfoHash().HexString())
	if e.diskCache != nil {
		if infoBytes := e.diskCache.LoadInfoBytes(ih); len(infoBytes) > 0 {
			_ = t.SetInfoBytes(infoBytes)
		}
		meta.InfoHash = ih
		meta.MagnetURI = magnetURI
		meta.LastWatchedAt = time.Now()
		e.diskCache.UpsertMeta(meta)
		e.enforceCacheCap(ih)
	}

	sessCtx, cancel := context.WithCancel(ctx)
	id := strconv.FormatUint(e.nextID.Add(1), 10)

	s := &Session{
		id:              id,
		engine:          e,
		torrent:         t,
		ctx:             sessCtx,
		cancel:          cancel,
		readyCh:         make(chan struct{}),
		state:           "metadata",
		title:           meta.Title,
		infoHash:        ih,
		targetSeason:    meta.Season,
		targetEpisode:   meta.Episode,
		fileIndex:       -1,
		prefetchedIndex: -1,
		cmds:            make(map[*exec.Cmd]struct{}),
	}

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		s.stop()
		return nil, errors.New("streamer engine is closed")
	}
	e.active = s
	e.mu.Unlock()

	if e.diskCache != nil {
		e.reconcileSeeds()
	}

	go s.awaitInfo()

	return s, nil
}

// StartLocalFile plays a cached video item from disk. If the item is fully
// downloaded on disk, it creates an offline local-file Session (no torrent or
// peers required). If partial and a MagnetURI is saved, it resumes via
// StartMagnetWithMeta reusing all already-downloaded pieces.
func (e *Engine) StartLocalFile(ctx context.Context, infoHash string) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e.diskCache == nil {
		return nil, errors.New("disk cache is disabled")
	}
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return nil, errors.New("invalid info hash")
	}

	meta, ok := e.diskCache.Get(ih)
	if !ok {
		return nil, fmt.Errorf("cached item %q not found", ih)
	}

	absPath, diskMeta, exists := e.diskCache.LocalFilePath(ih)
	if exists && diskMeta.Complete() {
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return nil, errors.New("streamer engine is closed")
		}
		prev := e.active
		e.active = nil
		e.mu.Unlock()

		if prev != nil {
			e.detachActiveSeed(prev.infoHash)
			prev.stop()
		}
		if e.ring != nil {
			e.ring.Reset()
		}

		e.diskCache.Touch(ih)

		fileName := diskMeta.FileName
		if fileName == "" {
			fileName = filepath.Base(absPath)
		}
		fileLength := diskMeta.FileLength
		if fileLength <= 0 {
			if st, err := os.Stat(absPath); err == nil {
				fileLength = st.Size()
			}
		}
		title := diskMeta.Title
		if title == "" {
			title = fileName
		}

		sessCtx, cancel := context.WithCancel(ctx)
		id := strconv.FormatUint(e.nextID.Add(1), 10)

		s := &Session{
			id:            id,
			engine:        e,
			localPath:     absPath,
			localMeta:     diskMeta,
			ctx:           sessCtx,
			cancel:        cancel,
			readyCh:       make(chan struct{}),
			state:         "streaming",
			title:         title,
			infoHash:      ih,
			targetSeason:  diskMeta.Season,
			targetEpisode: diskMeta.Episode,
			files: []FileInfo{{
				Index:   0,
				Path:    diskMeta.FileRelPath,
				Name:    fileName,
				Length:  fileLength,
				IsVideo: isVideoFile(fileName),
			}},
			fileIndex:       0,
			prefetchedIndex: -1,
			ready:           true,
			cmds:            make(map[*exec.Cmd]struct{}),
		}
		s.readyOnce.Do(func() { close(s.readyCh) })

		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			s.stop()
			return nil, errors.New("streamer engine is closed")
		}
		e.active = s
		e.mu.Unlock()

		return s, nil
	}

	if strings.TrimSpace(meta.MagnetURI) != "" {
		return e.StartMagnetWithMeta(ctx, meta.MagnetURI, meta)
	}
	if !exists {
		return nil, fmt.Errorf("cached file for %q is missing on disk and no magnet URI is saved", ih)
	}
	return nil, fmt.Errorf("cached file for %q is incomplete and no magnet URI is saved", ih)
}

// CacheSummary returns aggregate disk cache state and space usage.
func (e *Engine) CacheSummary() CacheSummary {
	if e.diskCache == nil {
		return CacheSummary{}
	}
	return e.diskCache.Summary()
}

// ListCache returns all cached items sorted by LastWatchedAt descending.
func (e *Engine) ListCache() []CacheMeta {
	if e.diskCache == nil {
		return nil
	}
	return e.diskCache.List()
}

// SetCacheCapBytes updates the disk cache cap and immediately enforces LRU
// eviction while sparing pinned items and any currently active item.
func (e *Engine) SetCacheCapBytes(maxBytes int64) {
	if e.diskCache == nil {
		return
	}
	e.diskCache.SetCapBytes(maxBytes)
	e.enforceCacheCap(e.activeInfoHash())
}

// SetPinned toggles whether a cached item is pinned/saved (exempt from LRU eviction).
func (e *Engine) SetPinned(infoHash string, pinned bool) error {
	if e.diskCache == nil {
		return errors.New("disk cache is disabled")
	}
	return e.diskCache.SetPinned(infoHash, pinned)
}

// SaveResume persists the playback resume timestamp for a cached item.
func (e *Engine) SaveResume(infoHash string, pos time.Duration) {
	if e.diskCache == nil {
		return
	}
	e.diskCache.SaveResume(infoHash, pos)
}

// PruneEmptyCacheItem removes an unpinned cache entry if it never downloaded
// any media bytes (for example, a dead server that failed during failover).
func (e *Engine) PruneEmptyCacheItem(infoHash string) {
	if e.diskCache == nil {
		return
	}
	e.diskCache.PruneEmpty(infoHash)
}

// DeleteCacheItem stops the item if currently active, then removes its cached
// files and index entry from disk.
func (e *Engine) DeleteCacheItem(infoHash string) error {
	if e.diskCache == nil {
		return nil
	}
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return errors.New("invalid info hash")
	}

	e.mu.Lock()
	var toStop *Session
	if e.active != nil && normalizeInfoHash(e.active.infoHash) == ih {
		toStop = e.active
		e.active = nil
	}
	e.mu.Unlock()

	if toStop != nil {
		e.detachActiveSeed(ih)
		toStop.stop()
	}
	_ = e.CancelDownload(ih)
	e.stopSeedForEviction(ih)
	return e.diskCache.Delete(ih)
}

// ClearCache deletes all unpinned cached items except the currently active one.
func (e *Engine) ClearCache() error {
	if e.diskCache == nil {
		return nil
	}
	exclude := e.activeInfoHash()
	for _, m := range e.diskCache.List() {
		ih := normalizeInfoHash(m.InfoHash)
		if !m.Pinned && ih != exclude {
			e.stopSeedForEviction(ih)
		}
	}
	return e.diskCache.ClearUnpinned(exclude)
}

func (e *Engine) activeInfoHash() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.active == nil {
		return ""
	}
	return normalizeInfoHash(e.active.infoHash)
}

// Stop cancels the active session, drops its torrent, kills any running ffmpeg
// remux processes, and either flushes the disk cache or resets the ring buffer.
func (e *Engine) Stop() {
	e.mu.Lock()
	s := e.active
	e.active = nil
	e.mu.Unlock()

	if s != nil {
		e.detachActiveSeed(s.infoHash)
		s.stop()
	}
	if e.diskCache != nil {
		_ = e.diskCache.Flush()
		e.enforceCacheCap("")
		e.reconcileSeeds()
	} else if e.ring != nil {
		e.ring.Reset()
	}
	if e.dhtCachePath != "" && e.client != nil {
		_ = saveCachedDHTNodes(e.dhtCachePath, e.client.DhtServers())
	}
}

// Close stops the active session, shuts down the local HTTP server, and closes
// the torrent client and storage backend. Calling Close more than once is safe.
func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	s := e.active
	e.active = nil
	seedDone := e.seedDone
	dlEntries := make([]*downloadEntry, 0, len(e.downloads))
	for _, entry := range e.downloads {
		dlEntries = append(dlEntries, entry)
	}
	e.mu.Unlock()

	if seedDone != nil {
		close(seedDone)
	}
	e.seedWG.Wait()

	for _, entry := range dlEntries {
		entry.cancel()
		if entry.status().State == "queued" {
			entry.closeDone()
		}
	}
	e.dlWG.Wait()

	e.flushAndStopAllSeeds()
	if s != nil {
		s.stop()
	}
	if e.dhtCachePath != "" && e.client != nil {
		_ = saveCachedDHTNodes(e.dhtCachePath, e.client.DhtServers())
	}

	var errs []error
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := e.httpServer.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		errs = append(errs, err)
	}
	if clErrs := e.client.Close(); len(clErrs) > 0 {
		errs = append(errs, clErrs...)
	}
	if e.diskCache != nil {
		if err := e.diskCache.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if e.ring != nil {
		if err := e.ring.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Session represents a single active torrent or local-file streaming session.
type Session struct {
	id        string
	engine    *Engine
	torrent   *torrent.Torrent
	localPath string
	localMeta CacheMeta
	ctx       context.Context
	cancel    context.CancelFunc

	readyOnce sync.Once
	readyCh   chan struct{}

	mu              sync.Mutex
	state           string
	title           string
	infoHash        string
	targetSeason    int
	targetEpisode   int
	files           []FileInfo
	fileIndex       int
	prefetchedIndex int
	ready           bool
	stopped         bool
	errMsg          string
	activeReaders   int
	cmds            map[*exec.Cmd]struct{}

	lastSampleTime    time.Time
	lastSampleBytes   int64
	lastByteTime      time.Time
	downloadRate      float64
	lastCapCheck      time.Time
	lastProgressSync  time.Time
	lastProgressBytes int64
}

// ID returns the session's unique identifier used in stream URLs.
func (s *Session) ID() string {
	return s.id
}

// LocalPath returns the local disk path when serving a completed offline file
// directly from disk cache, or "" for torrent-backed streams.
func (s *Session) LocalPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.localPath
}

// StreamURL returns the local HTTP URL for playing the currently selected file.
// When remux is true and ffmpeg is available, it returns the fragmented MP4
// remux endpoint.
func (s *Session) StreamURL(remux bool) string {
	return s.StreamURLAt(remux, 0)
}

// StreamURLAt returns the local HTTP URL for playing the currently selected
// file, optionally starting a remux stream at start offset.
func (s *Session) StreamURLAt(remux bool, start time.Duration) string {
	s.mu.Lock()
	idx := s.fileIndex
	s.mu.Unlock()
	if idx < 0 {
		idx = 0
	}
	mode := "raw"
	if remux && s.engine.HasFFmpeg() {
		mode = "remux"
	}
	u := fmt.Sprintf("%s/stream/%s/%s?file=%d", s.engine.baseURL, s.id, mode, idx)
	if mode == "remux" && start > 0 {
		u += fmt.Sprintf("&start=%.3f", start.Seconds())
	}
	return u
}

// Files returns a copy of the files present in this torrent.
func (s *Session) Files() []FileInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.files) == 0 {
		return nil
	}
	out := make([]FileInfo, len(s.files))
	copy(out, s.files)
	return out
}

// SelectFile switches the active file index and re-prioritizes piece downloads
// for immediate sequential streaming.
func (s *Session) SelectFile(index int) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return errors.New("session is stopped")
	}
	if !s.ready {
		s.mu.Unlock()
		return errors.New("torrent metadata not ready yet")
	}
	if index < 0 || index >= len(s.files) {
		s.mu.Unlock()
		return fmt.Errorf("file index %d out of range [0, %d)", index, len(s.files))
	}
	s.fileIndex = index
	s.prefetchedIndex = -1
	if s.localPath != "" {
		s.mu.Unlock()
		return nil
	}
	files := s.torrent.Files()
	fi := s.files[index]
	ih := s.infoHash
	s.mu.Unlock()

	if index < len(files) {
		prioritizeFile(s.torrent, files, index, s.engine.ring)
		if s.engine.diskCache != nil {
			s.engine.diskCache.UpdateFile(ih, fi.Name, fi.Path, index, fi.Length)
		}
	}
	return nil
}

// BatchEpisodes extracts episode files from the session and enriches each item
// with live download completion bytes and percentage.
func (s *Session) BatchEpisodes(targetSeason int) []BatchEpisode {
	episodes := ExtractBatchEpisodes(s.Files(), targetSeason)
	if len(episodes) == 0 {
		return nil
	}

	s.mu.Lock()
	localPath := s.localPath
	stopped := s.stopped
	activeIdx := s.fileIndex
	t := s.torrent
	s.mu.Unlock()

	if localPath != "" {
		for i := range episodes {
			if episodes[i].Length > 0 {
				episodes[i].BytesCompleted = episodes[i].Length
				episodes[i].Percent = 100
			}
		}
		return episodes
	}
	if stopped || t == nil {
		return episodes
	}

	info := t.Info()
	var pieceLen int64
	if info != nil {
		pieceLen = info.PieceLength
	}

	tFiles := t.Files()
	for i := range episodes {
		idx := episodes[i].FileIndex
		if idx < 0 || idx >= len(tFiles) {
			continue
		}
		tf := tFiles[idx]
		completed := tf.BytesCompleted()
		// Ignore boundary-piece spillover from an adjacent episode's EOF/header
		// piece on non-active files (e.g. an 8 MiB piece spanning E01's tail
		// and E02's head) when none of this file's own interior pieces exist.
		if completed > 0 && idx != activeIdx && pieceLen > 0 && !fileHasExclusiveCompletedPiece(t, tf, pieceLen) {
			completed = 0
		}
		episodes[i].BytesCompleted = completed
		if episodes[i].Length > 0 {
			pct := float64(completed) * 100.0 / float64(episodes[i].Length)
			if pct < 0 {
				pct = 0
			} else if pct > 100 {
				pct = 100
			}
			episodes[i].Percent = pct
		}
	}
	return episodes
}

func fileHasExclusiveCompletedPiece(t *torrent.Torrent, f *torrent.File, pieceLen int64) bool {
	if t == nil || f == nil || pieceLen <= 0 {
		return false
	}
	fStart := f.Offset()
	fEnd := fStart + f.Length()
	begin := f.BeginPieceIndex()
	end := f.EndPieceIndex()
	for p := begin; p < end; p++ {
		pStart := int64(p) * pieceLen
		pEnd := pStart + pieceLen
		if pStart >= fStart && pEnd <= fEnd && t.PieceState(p).Complete {
			return true
		}
	}
	return false
}

// SelectEpisodeFile locates the torrent file matching episode within
// targetSeason, switches active playback to it, and returns its file index.
func (s *Session) SelectEpisodeFile(targetSeason, episode int) (int, bool) {
	for _, be := range s.BatchEpisodes(targetSeason) {
		if be.Episode == episode {
			if err := s.SelectFile(be.FileIndex); err != nil {
				return -1, false
			}
			return be.FileIndex, true
		}
	}
	return -1, false
}

// NextBatchEpisode returns the episode immediately following currentEpisode
// within targetSeason (or the next file after the active file when
// currentEpisode <= 0).
func (s *Session) NextBatchEpisode(targetSeason, currentEpisode int) (BatchEpisode, bool) {
	if s == nil {
		return BatchEpisode{}, false
	}
	episodes := s.BatchEpisodes(targetSeason)
	if len(episodes) == 0 {
		return BatchEpisode{}, false
	}
	activeIdx := s.currentFileIndex()

	if currentEpisode > 0 {
		var best BatchEpisode
		found := false
		for _, be := range episodes {
			if be.Episode > currentEpisode && (!found || be.Episode < best.Episode) {
				best = be
				found = true
			}
		}
		if !found || best.FileIndex == activeIdx {
			return BatchEpisode{}, false
		}
		return best, true
	}

	for i, be := range episodes {
		if be.FileIndex == activeIdx && i+1 < len(episodes) {
			next := episodes[i+1]
			if next.FileIndex == activeIdx {
				return BatchEpisode{}, false
			}
			return next, true
		}
	}
	return BatchEpisode{}, false
}

// PrefetchFile lightly prioritizes the head and tail of fileIndex so the next
// episode in a batch starts faster without starving the active stream.
func (s *Session) PrefetchFile(fileIndex int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.stopped || !s.ready || s.localPath != "" || s.torrent == nil ||
		fileIndex < 0 || fileIndex == s.fileIndex || s.prefetchedIndex == fileIndex ||
		(len(s.files) > 0 && fileIndex >= len(s.files)) {
		s.mu.Unlock()
		return
	}
	t := s.torrent
	activeIdx := s.fileIndex
	prevPrefetch := s.prefetchedIndex
	var ring *RingStorage
	var hasDiskCache bool
	if s.engine != nil {
		ring = s.engine.ring
		hasDiskCache = s.engine.diskCache != nil
	}
	s.mu.Unlock()

	files := t.Files()
	if fileIndex >= len(files) {
		return
	}

	activeBegin, activeEnd := -1, -1
	activeComplete := false
	if activeIdx >= 0 && activeIdx < len(files) {
		af := files[activeIdx]
		activeBegin = af.BeginPieceIndex()
		activeEnd = af.EndPieceIndex()
		activeComplete = af.Length() > 0 && af.BytesCompleted() >= af.Length()
	}

	if prevPrefetch >= 0 && prevPrefetch != fileIndex && prevPrefetch != activeIdx && prevPrefetch < len(files) {
		clearFilePriorities(t, files[prevPrefetch], activeBegin, activeEnd)
	}

	info := t.Info()
	if info == nil || info.PieceLength <= 0 {
		return
	}

	headBytes := int64(8 << 20)
	tailBytes := int64(4 << 20)
	if ring != nil && !hasDiskCache {
		// In RAM-only ring mode, stay conservative so ring eviction never
		// starves active playback.
		headBytes = 4 << 20
		tailBytes = 2 << 20
	}

	f := files[fileIndex]
	begin := f.BeginPieceIndex()
	end := f.EndPieceIndex()
	if begin >= end {
		return
	}

	// anacrolix/torrent has no PiecePriorityLow; PiecePriorityNormal is the
	// lowest non-None priority (strictly below High/Readahead/Next/Now).
	setPiece := func(p int, prio torrent.PiecePriority) {
		if p >= activeBegin && p < activeEnd {
			return
		}
		t.Piece(p).SetPriority(prio)
	}

	headPieces := max(1, int((headBytes+info.PieceLength-1)/info.PieceLength))
	headEnd := min(end, begin+headPieces)
	for p := begin; p < headEnd; p++ {
		setPiece(p, torrent.PiecePriorityNormal)
	}

	tailPieces := max(1, int((tailBytes+info.PieceLength-1)/info.PieceLength))
	tailBegin := max(headEnd, end-tailPieces)
	for p := tailBegin; p < end; p++ {
		setPiece(p, torrent.PiecePriorityNormal)
	}

	if activeComplete {
		bumpPieces := max(1, int((int64(2<<20)+info.PieceLength-1)/info.PieceLength))
		bumpEnd := min(headEnd, begin+bumpPieces)
		for p := begin; p < bumpEnd; p++ {
			setPiece(p, torrent.PiecePriorityReadahead)
		}
	}

	s.mu.Lock()
	if !s.stopped && s.fileIndex != fileIndex {
		s.prefetchedIndex = fileIndex
	}
	s.mu.Unlock()
}

// clearFilePriorities resets both file-level and explicit piece-level
// priorities on f (skipping any piece shared with [skipBegin, skipEnd)) so
// anacrolix/torrent's Piece.purePriority() immediately stops requesting them.
func clearFilePriorities(t *torrent.Torrent, f *torrent.File, skipBegin, skipEnd int) {
	if t == nil || f == nil {
		return
	}
	f.SetPriority(torrent.PiecePriorityNone)
	begin := f.BeginPieceIndex()
	end := f.EndPieceIndex()
	for p := begin; p < end; p++ {
		if p >= skipBegin && p < skipEnd {
			continue
		}
		t.Piece(p).SetPriority(torrent.PiecePriorityNone)
	}
}

// ClearPrefetch resets the previously prefetched file (including explicit
// piece-level priorities) back to PiecePriorityNone without disturbing the
// active file.
func (s *Session) ClearPrefetch() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.prefetchedIndex < 0 {
		s.mu.Unlock()
		return
	}
	idx := s.prefetchedIndex
	s.prefetchedIndex = -1
	stopped := s.stopped
	t := s.torrent
	activeIdx := s.fileIndex
	s.mu.Unlock()

	if stopped || t == nil || idx == activeIdx {
		return
	}
	files := t.Files()
	if idx >= len(files) {
		return
	}
	activeBegin, activeEnd := -1, -1
	if activeIdx >= 0 && activeIdx < len(files) {
		activeBegin = files[activeIdx].BeginPieceIndex()
		activeEnd = files[activeIdx].EndPieceIndex()
	}
	clearFilePriorities(t, files[idx], activeBegin, activeEnd)
}

func (s *Session) isLeeching() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	localPath := s.localPath
	stopped := s.stopped
	t := s.torrent
	s.mu.Unlock()
	if stopped || localPath != "" || t == nil {
		return false
	}
	return !s.ActiveFileComplete()
}

// ActiveFileComplete reports whether the currently active local or torrent
// video file has finished downloading completely.
func (s *Session) ActiveFileComplete() bool {
	s.mu.Lock()
	localPath := s.localPath
	stopped := s.stopped
	ready := s.ready
	idx := s.fileIndex
	t := s.torrent
	s.mu.Unlock()

	if localPath != "" {
		return true
	}
	if stopped || !ready || t == nil || idx < 0 {
		return false
	}
	files := t.Files()
	if idx >= len(files) {
		return false
	}
	f := files[idx]
	return f.Length() > 0 && f.BytesCompleted() >= f.Length()
}

// ContiguousAheadBytes returns how many contiguous bytes of the currently
// active video file are already downloaded starting at byteOffset. Used by the
// player watchdog to distinguish a genuine network buffer wait from GStreamer's
// downloadbuffer wedging on already-downloaded bytes.
func (s *Session) ContiguousAheadBytes(byteOffset int64) int64 {
	if s == nil {
		return 0
	}
	if byteOffset < 0 {
		byteOffset = 0
	}
	s.mu.Lock()
	localPath := s.localPath
	stopped := s.stopped
	ready := s.ready
	idx := s.fileIndex
	t := s.torrent
	var fileLen int64
	if idx >= 0 && idx < len(s.files) {
		fileLen = s.files[idx].Length
	}
	s.mu.Unlock()

	if localPath != "" {
		if byteOffset >= fileLen {
			return 0
		}
		return fileLen - byteOffset
	}
	if stopped || !ready || t == nil || idx < 0 {
		return 0
	}
	info := t.Info()
	if info == nil || info.PieceLength <= 0 {
		return 0
	}
	files := t.Files()
	if idx >= len(files) {
		return 0
	}
	f := files[idx]
	fLen := f.Length()
	if fLen <= 0 || byteOffset >= fLen {
		return 0
	}

	pieceLen := info.PieceLength
	absStart := f.Offset() + byteOffset
	absEnd := f.Offset() + fLen
	startPiece := int(absStart / pieceLen)
	endPiece := f.EndPieceIndex()
	if startPiece < 0 || startPiece >= endPiece {
		return 0
	}

	var contiguous int64
	for p := startPiece; p < endPiece; p++ {
		if !t.PieceState(p).Complete {
			break
		}
		pStart := int64(p) * pieceLen
		pEnd := pStart + pieceLen
		if pStart < absStart {
			pStart = absStart
		}
		if pEnd > absEnd {
			pEnd = absEnd
		}
		if pEnd > pStart {
			contiguous += pEnd - pStart
		}
	}
	return contiguous
}

// WaitReady blocks until torrent metadata is resolved, the session is stopped
// or fails, or ctx is canceled.
func (s *Session) WaitReady(ctx context.Context) error {
	select {
	case <-s.readyCh:
	case <-s.ctx.Done():
		s.mu.Lock()
		msg := s.errMsg
		s.mu.Unlock()
		if msg != "" {
			return errors.New(msg)
		}
		return s.ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.errMsg != "" {
		return errors.New(s.errMsg)
	}
	if s.stopped {
		return errors.New("session stopped")
	}
	return nil
}

// WaitPlayable waits until metadata is ready, a playable video file is
// selected, and either useful data is arriving or active peers/seeders are
// connected. Opening the HTTP reader immediately once peers connect lets the
// sequential readahead window ramp naturally without prematurely killing good
// servers while remote seeders unchoke.
func (s *Session) WaitPlayable(ctx context.Context) error {
	if err := s.WaitReady(ctx); err != nil {
		return err
	}

	s.mu.Lock()
	localPath := s.localPath
	idx := s.fileIndex
	hasVideo := idx >= 0 && idx < len(s.files) && s.files[idx].IsVideo
	t := s.torrent
	s.mu.Unlock()
	if localPath != "" {
		return nil
	}
	if !hasVideo || t == nil {
		return errors.New("no playable video file in source")
	}

	// If verified pieces of this video are already cached on disk, playback can
	// begin immediately without waiting for network peers (which connect in
	// parallel to stream the remainder).
	if files := t.Files(); idx >= 0 && idx < len(files) && files[idx].BytesCompleted() > 0 {
		return nil
	}

	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		st := t.Stats()
		if st.BytesReadUsefulData.Int64() > 0 || st.ConnectedSeeders > 0 || st.ActivePeers > 0 {
			return nil
		}

		select {
		case <-ctx.Done():
			return errors.New("no peers available")
		case <-s.ctx.Done():
			return errors.New("session stopped")
		case <-ticker.C:
		}
	}
}

// Stats returns a thread-safe snapshot of stream progress and peer metrics.
func (s *Session) Stats() Stats {
	s.mu.Lock()
	var (
		ringUsed int64
		ringCap  int64
	)
	if s.engine.ring != nil {
		ringUsed = s.engine.ring.UsedBytes()
		ringCap = s.engine.ring.CapBytes()
	}

	st := Stats{
		State:          s.state,
		Title:          s.title,
		InfoHash:       s.infoHash,
		FileIndex:      s.fileIndex,
		Ready:          s.ready,
		RemuxAvailable: s.engine.HasFFmpeg(),
		RingUsedBytes:  ringUsed,
		RingCapBytes:   ringCap,
		Error:          s.errMsg,
	}

	if s.fileIndex >= 0 && s.fileIndex < len(s.files) {
		fi := s.files[s.fileIndex]
		st.FileName = fi.Name
		st.FileLength = fi.Length
	}

	if s.localPath != "" {
		st.State = "streaming"
		st.Ready = true
		st.DownloadedBytes = st.FileLength
		st.BufferPercent = 100
		if s.stopped {
			st.State = "stopped"
		}
		s.mu.Unlock()
		return st
	}

	if s.stopped || s.torrent == nil {
		s.mu.Unlock()
		return st
	}

	tStats := s.torrent.Stats()
	st.NumPeers = tStats.TotalPeers
	st.ActivePeers = tStats.ActivePeers

	now := time.Now()
	curBytes := tStats.BytesReadUsefulData.Int64()
	st.DownloadedBytes = curBytes
	if s.lastSampleTime.IsZero() {
		s.lastSampleTime = now
		s.lastSampleBytes = curBytes
		if curBytes > 0 {
			s.lastByteTime = now
		}
	} else if dt := now.Sub(s.lastSampleTime); dt >= rateSampleMinInterval {
		delta := curBytes - s.lastSampleBytes
		if delta < 0 {
			delta = 0
		}
		if delta > 0 {
			s.lastByteTime = now
			instRate := float64(delta) / dt.Seconds()
			if s.downloadRate == 0 {
				s.downloadRate = instRate
			} else {
				s.downloadRate = rateSmoothingAlpha*instRate + (1-rateSmoothingAlpha)*s.downloadRate
			}
		} else if s.lastByteTime.IsZero() || now.Sub(s.lastByteTime) >= 2*time.Second {
			// Snap cleanly to 0 B/s after 2s of silence instead of decaying to 97 B/s.
			s.downloadRate = 0
		} else {
			s.downloadRate = (1 - rateSmoothingAlpha) * s.downloadRate
		}
		s.lastSampleTime = now
		s.lastSampleBytes = curBytes
	}
	st.DownloadRate = s.downloadRate

	var (
		updateProgress bool
		bytesCompleted int64
		checkCap       bool
		ih             = s.infoHash
	)
	if s.ready && s.fileIndex >= 0 {
		files := s.torrent.Files()
		if s.fileIndex < len(files) {
			f := files[s.fileIndex]
			bytesCompleted = f.BytesCompleted()
			if s.engine.diskCache != nil {
				length := f.Length()
				completed := length > 0 && bytesCompleted >= length
				justCompleted := completed && s.lastProgressBytes < length
				if justCompleted || s.lastProgressSync.IsZero() || now.Sub(s.lastProgressSync) >= progressSyncInterval {
					updateProgress = true
					s.lastProgressSync = now
					s.lastProgressBytes = bytesCompleted
				}
			}
			if length := f.Length(); length > 0 {
				pct := float64(bytesCompleted) * 100.0 / float64(length)
				if pct > 100 {
					pct = 100
				}
				st.BufferPercent = pct
			}
		}
	}
	if s.engine.diskCache != nil && (s.lastCapCheck.IsZero() || now.Sub(s.lastCapCheck) >= capEnforceInterval) {
		s.lastCapCheck = now
		checkCap = true
	}

	if s.errMsg != "" {
		st.State = "error"
	} else if !s.ready {
		st.State = "metadata"
	} else if s.activeReaders > 0 {
		st.State = "streaming"
	} else {
		st.State = "buffering"
	}
	s.mu.Unlock()

	if updateProgress {
		s.engine.diskCache.UpdateProgress(ih, bytesCompleted)
	}
	if checkCap {
		s.engine.enforceCacheCap(ih)
	}

	return st
}

func (s *Session) awaitInfo() {
	select {
	case <-s.ctx.Done():
		s.stop()
		return
	case <-s.torrent.GotInfo():
	}

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		s.readyOnce.Do(func() { close(s.readyCh) })
		return
	}

	tFiles := s.torrent.Files()
	infos := buildFileInfos(tFiles)
	bestIdx := selectBestFile(infos)
	if s.targetEpisode > 0 && len(infos) > 1 {
		for _, be := range ExtractBatchEpisodes(infos, s.targetSeason) {
			if be.Episode == s.targetEpisode {
				bestIdx = be.FileIndex
				break
			}
		}
	}

	if s.title == "" {
		if info := s.torrent.Info(); info != nil && info.Name != "" {
			s.title = info.Name
		} else if bestIdx >= 0 && bestIdx < len(infos) {
			s.title = infos[bestIdx].Name
		}
	}

	s.files = infos
	s.fileIndex = bestIdx
	s.ready = true
	s.state = "buffering"
	ih := s.infoHash
	title := s.title
	s.mu.Unlock()

	if bestIdx >= 0 && bestIdx < len(tFiles) {
		diag.Info("streamer", "metadata ready", "hash", ih, "file", infos[bestIdx].Name, "index", bestIdx, "size", infos[bestIdx].Length)
		prioritizeFile(s.torrent, tFiles, bestIdx, s.engine.ring)
		if s.engine.diskCache != nil {
			if ib := s.torrent.Metainfo().InfoBytes; len(ib) > 0 {
				s.engine.diskCache.SaveInfoBytes(ih, ib)
			}
			fi := infos[bestIdx]
			s.engine.diskCache.UpsertMeta(CacheMeta{InfoHash: ih, Title: title})
			s.engine.diskCache.UpdateFile(ih, fi.Name, fi.Path, bestIdx, fi.Length)
		}
	}
	s.readyOnce.Do(func() { close(s.readyCh) })
}

func (s *Session) stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	s.state = "stopped"
	s.cancel()
	cmds := make([]*exec.Cmd, 0, len(s.cmds))
	for cmd := range s.cmds {
		cmds = append(cmds, cmd)
	}
	clear(s.cmds)
	t := s.torrent
	s.mu.Unlock()

	for _, cmd := range cmds {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}
	if t != nil {
		t.Drop()
	}
	s.readyOnce.Do(func() { close(s.readyCh) })
}

func (s *Session) fileForRequest(r *http.Request) (*torrent.File, int, error) {
	s.mu.Lock()
	idx := s.fileIndex
	stopped := s.stopped
	s.mu.Unlock()

	if stopped {
		return nil, -1, errors.New("session is stopped")
	}
	if q := r.URL.Query().Get("file"); q != "" {
		parsed, err := strconv.Atoi(q)
		if err != nil {
			return nil, -1, fmt.Errorf("invalid file index %q", q)
		}
		idx = parsed
	}
	files := s.torrent.Files()
	if idx < 0 || idx >= len(files) {
		return nil, -1, fmt.Errorf("file index %d out of range", idx)
	}
	return files[idx], idx, nil
}

func (s *Session) incReaders() {
	s.mu.Lock()
	s.activeReaders++
	if !s.stopped && s.ready {
		s.state = "streaming"
	}
	s.mu.Unlock()
}

func (s *Session) decReaders() {
	s.mu.Lock()
	if s.activeReaders > 0 {
		s.activeReaders--
	}
	if !s.stopped && s.ready && s.activeReaders == 0 {
		s.state = "buffering"
	}
	s.mu.Unlock()
}

func (s *Session) trackCmd(cmd *exec.Cmd) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return
	}
	s.cmds[cmd] = struct{}{}
	s.mu.Unlock()
}

func (s *Session) untrackCmd(cmd *exec.Cmd) {
	s.mu.Lock()
	delete(s.cmds, cmd)
	s.mu.Unlock()
}

func (e *Engine) handleStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	trimmed := strings.TrimPrefix(r.URL.Path, "/stream/")
	parts := strings.SplitN(trimmed, "/", 2)
	if len(parts) != 2 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	sessionID, mode := parts[0], parts[1]

	s := e.Active()
	if s == nil || s.ID() != sessionID {
		http.NotFound(w, r)
		return
	}

	switch mode {
	case "raw":
		e.serveRaw(w, r, s)
	case "remux":
		e.serveRemux(w, r, s)
	default:
		http.NotFound(w, r)
	}
}

func (e *Engine) serveRaw(w http.ResponseWriter, r *http.Request, s *Session) {
	if err := s.WaitReady(r.Context()); err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if s.localPath != "" {
		s.mu.Lock()
		localPath := s.localPath
		stopped := s.stopped
		s.mu.Unlock()
		if stopped {
			http.Error(w, "session is stopped", http.StatusServiceUnavailable)
			return
		}
		f, err := os.Open(localPath)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		defer f.Close()

		s.incReaders()
		defer s.decReaders()

		w.Header().Set("Content-Type", contentTypeForFile(localPath))
		http.ServeContent(w, r, filepath.Base(localPath), time.Time{}, f)
		return
	}

	f, idx, err := s.fileForRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if idx != s.currentFileIndex() {
		_ = s.SelectFile(idx)
	}

	reader := f.NewReader()
	defer reader.Close()
	reader.SetContext(r.Context())
	reader.SetResponsive()

	// Adaptive readahead: start tight (6 MiB) so all peers focus on immediate
	// playhead pieces for fastest first frame and snappy seeks, then ramp to
	// e.readaheadBytes (20 MiB) once playback flows steadily.
	adaptive := newAdaptiveReadaheadReader(reader, initialReadaheadBytes, e.readaheadBytes, readaheadRampBytes)

	s.incReaders()
	defer s.decReaders()

	if diag.Enabled() {
		diag.Info("streamer", "serve raw", "session", s.id, "file", idx, "range", r.Header.Get("Range"))
	}
	w.Header().Set("Content-Type", contentTypeForFile(f.Path()))
	http.ServeContent(w, r, filepath.Base(f.Path()), time.Time{}, adaptive)
}

type readaheadReadSeeker interface {
	io.ReadSeeker
	SetReadahead(int64)
}

type adaptiveReadaheadReader struct {
	r              readaheadReadSeeker
	initial        int64
	steady         int64
	rampThreshold  int64
	current        int64
	pos            int64
	servedSinceSet int64
}

func newAdaptiveReadaheadReader(r readaheadReadSeeker, initial, steady, rampThreshold int64) *adaptiveReadaheadReader {
	if steady <= 0 {
		steady = defaultReadaheadBytes
	}
	if initial <= 0 || initial > steady {
		initial = steady
	}
	if rampThreshold <= 0 {
		rampThreshold = readaheadRampBytes
	}
	r.SetReadahead(initial)
	return &adaptiveReadaheadReader{
		r:             r,
		initial:       initial,
		steady:        steady,
		rampThreshold: rampThreshold,
		current:       initial,
	}
}

func (a *adaptiveReadaheadReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		a.pos += int64(n)
		a.servedSinceSet += int64(n)
		if a.current < a.steady && a.servedSinceSet >= a.rampThreshold {
			a.current = a.steady
			a.r.SetReadahead(a.steady)
		}
	}
	return n, err
}

func (a *adaptiveReadaheadReader) Seek(offset int64, whence int) (int64, error) {
	newPos, err := a.r.Seek(offset, whence)
	if err != nil {
		return newPos, err
	}
	delta := newPos - a.pos
	if delta < 0 {
		delta = -delta
	}
	a.pos = newPos
	// On a real seek jump, narrow readahead briefly so the target offset fills
	// first before widening back out for steady streaming.
	if delta > seekResetThresholdBytes {
		a.servedSinceSet = 0
		if a.current != a.initial {
			a.current = a.initial
			a.r.SetReadahead(a.initial)
		}
	}
	return newPos, nil
}

func (e *Engine) serveRemux(w http.ResponseWriter, r *http.Request, s *Session) {
	if !e.HasFFmpeg() {
		http.Error(w, "ffmpeg not available", http.StatusNotImplemented)
		return
	}
	if err := s.WaitReady(r.Context()); err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	idx := 0
	if s.localPath == "" {
		var err error
		_, idx, err = s.fileForRequest(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if idx != s.currentFileIndex() {
			_ = s.SelectFile(idx)
		}
	}

	cmdCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stopCancel := context.AfterFunc(s.ctx, cancel)
	defer stopCancel()

	// Feed FFmpeg from our own local HTTP range endpoint so -ss before -i
	// performs an instant byte-range seek instead of downloading from byte 0.
	rawURL := fmt.Sprintf("%s/stream/%s/raw?file=%d", e.baseURL, s.id, idx)

	args := []string{
		"-hide_banner",
		"-loglevel", "error",
	}
	if startStr := strings.TrimSpace(r.URL.Query().Get("start")); startStr != "" {
		if sec, err := strconv.ParseFloat(startStr, 64); err == nil && sec > 0 {
			args = append(args, "-ss", strconv.FormatFloat(sec, 'f', 3, 64))
		}
	}
	args = append(args,
		"-i", rawURL,
		"-map", "0:v:0",
		"-map", "0:a:0?",
		"-c:v", "copy",
		"-c:a", "aac",
		"-ac", "2",
		"-b:a", "192k",
	)
	contentType := "video/mp4"
	if runtime.GOOS == "linux" {
		// GStreamer playbin + mygo's GST_PLAY_FLAG_DOWNLOAD stalls on chunked
		// fragmented MP4 (empty_moov), whereas streamed Matroska starts in ~1.5s
		// for both H.264 and 10-bit HEVC with zero video re-encoding.
		args = append(args, "-f", "matroska", "pipe:1")
		contentType = "video/x-matroska"
	} else {
		args = append(args,
			"-movflags", "frag_keyframe+empty_moov+default_base_moof",
			"-f", "mp4",
			"pipe:1",
		)
	}

	cmd := exec.CommandContext(cmdCtx, e.ffmpegPath, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		http.Error(w, "failed to open ffmpeg stdout", http.StatusInternalServerError)
		return
	}

	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		http.Error(w, fmt.Sprintf("failed to start ffmpeg: %v", err), http.StatusInternalServerError)
		return
	}
	s.trackCmd(cmd)
	defer func() {
		cancel()
		_ = cmd.Wait()
		s.untrackCmd(cmd)
	}()

	s.incReaders()
	defer s.decReaders()

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	diag.Info("streamer", "serve remux", "session", s.id, "file", idx, "content_type", contentType, "start", r.URL.Query().Get("start"))

	flusher, canFlush := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, readErr := stdout.Read(buf)
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				break
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if readErr != nil {
			break
		}
	}
}

func isVideoFile(name string) bool {
	_, ok := videoExtensions[strings.ToLower(path.Ext(name))]
	return ok
}

func contentTypeForFile(name string) string {
	if ct, ok := videoExtensions[strings.ToLower(path.Ext(name))]; ok {
		return ct
	}
	return "application/octet-stream"
}

func buildFileInfos(files []*torrent.File) []FileInfo {
	out := make([]FileInfo, len(files))
	for i, f := range files {
		p := f.DisplayPath()
		name := path.Base(p)
		out[i] = FileInfo{
			Index:   i,
			Path:    p,
			Name:    name,
			Length:  f.Length(),
			IsVideo: isVideoFile(name),
		}
	}
	return out
}

func selectBestFile(files []FileInfo) int {
	if len(files) == 0 {
		return -1
	}
	bestVideo := -1
	var bestVideoLen int64 = -1
	bestAny := 0
	var bestAnyLen int64 = files[0].Length

	for i, f := range files {
		if f.Length > bestAnyLen {
			bestAny = i
			bestAnyLen = f.Length
		}
		if f.IsVideo && f.Length > bestVideoLen {
			bestVideo = i
			bestVideoLen = f.Length
		}
	}
	if bestVideo >= 0 {
		return bestVideo
	}
	return bestAny
}

func (s *Session) currentFileIndex() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fileIndex
}

func prioritizeFile(t *torrent.Torrent, files []*torrent.File, selected int, ring *RingStorage) {
	info := t.Info()
	if info == nil || info.PieceLength <= 0 {
		return
	}
	// Set PiecePriorityNone on ALL files AND explicitly clear every piece's
	// priority so anacrolix/torrent never retains stale piece-level priorities
	// from a previously selected or prefetched episode.
	for _, f := range files {
		f.SetPriority(torrent.PiecePriorityNone)
	}
	for p := 0; p < t.NumPieces(); p++ {
		t.Piece(p).SetPriority(torrent.PiecePriorityNone)
	}

	f := files[selected]
	begin := f.BeginPieceIndex()
	end := f.EndPieceIndex()
	if begin >= end {
		return
	}

	// Laser-focus piece 0 first (PiecePriorityNow) so container headers finish
	// as quickly as possible instead of splitting peer bandwidth across 10 MiB.
	// Tail piece gets High for MP4 moov / MKV Cues; piece 1 gets Next; the
	// remaining opening window gets Readahead.
	t.Piece(begin).SetPriority(torrent.PiecePriorityNow)
	if begin+1 < end {
		t.Piece(begin + 1).SetPriority(torrent.PiecePriorityNext)
	}

	headPieces := max(2, int((4<<20+info.PieceLength-1)/info.PieceLength))
	headEnd := min(end, begin+headPieces)
	for p := begin + 2; p < headEnd; p++ {
		t.Piece(p).SetPriority(torrent.PiecePriorityReadahead)
	}

	// Prioritize the final ~8 MiB (up to 3 pieces) for large MP4 moov atoms / MKV Cues at EOF.
	tailPieces := max(1, int((tailPriorityBytes+info.PieceLength-1)/info.PieceLength))
	if tailPieces > 3 {
		tailPieces = 3
	}
	tailBegin := max(headEnd, end-tailPieces)
	if end-1 >= tailBegin {
		t.Piece(end - 1).SetPriority(torrent.PiecePriorityHigh)
	}
	for p := tailBegin; p < end-1; p++ {
		t.Piece(p).SetPriority(torrent.PiecePriorityNext)
	}

	// Pin the immediate container header (first 2 pieces) and tail (last 2 pieces)
	// in the RAM ring buffer so LRU eviction never drops headers/moov/Cues.
	if ring != nil {
		nowEnd := min(headEnd, begin+2)
		var pinned []int
		for p := begin; p < nowEnd; p++ {
			pinned = append(pinned, p)
		}
		tailPinBegin := max(nowEnd, end-min(2, tailPieces))
		for p := tailPinBegin; p < end; p++ {
			pinned = append(pinned, p)
		}
		ring.PinPieces(t.InfoHash(), pinned...)
	}
}

func magnetTrackerCount(magnetURI string) int {
	u, err := url.Parse(magnetURI)
	if err != nil {
		return 0
	}
	return len(u.Query()["tr"])
}
