package streamer

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	g "github.com/anacrolix/generics"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

const (
	cacheIndexFileName   = "index.json"
	pieceBitmapFileName  = "pieces.bin"
	infoBytesFileName    = "info.bin"
	cacheDataDirName     = "data"
	pieceBitmapMagic     = "OBPC"
	pieceBitmapHeaderLen = 20 // 4B magic + 8B pieceLength + 8B totalLength
	diskFlushDebounce    = 1 * time.Second
)

// CacheMeta describes a cached or saved video item stored on disk.
type CacheMeta struct {
	InfoHash       string    `json:"info_hash"`
	Title          string    `json:"title"`
	Kind           string    `json:"kind,omitempty"` // "movie" or "episode"
	MediaID        int       `json:"media_id,omitempty"`
	Season         int       `json:"season,omitempty"`
	Episode        int       `json:"episode,omitempty"`
	PosterPath     string    `json:"poster_path,omitempty"`
	Quality        string    `json:"quality,omitempty"`
	MagnetURI      string    `json:"magnet_uri,omitempty"`
	FileName       string    `json:"file_name,omitempty"`
	FileRelPath    string    `json:"file_rel_path,omitempty"`
	FileIndex      int       `json:"file_index"`
	FileLength     int64     `json:"file_length"`
	BytesCompleted int64     `json:"bytes_completed"`
	DiskBytes      int64     `json:"disk_bytes"`
	Pinned         bool      `json:"pinned"`
	SeedPaused     bool      `json:"seed_paused,omitempty"`
	SeedForced     bool      `json:"seed_forced,omitempty"`
	UploadedBytes  int64     `json:"uploaded_bytes,omitempty"`
	LastWatchedAt  time.Time `json:"last_watched_at"`
	CreatedAt      time.Time `json:"created_at"`
	ResumeSeconds  float64   `json:"resume_seconds,omitempty"`
}

// SeedRatio returns the upload-to-file-length ratio, or 0 if unavailable.
func (m CacheMeta) SeedRatio() float64 {
	if m.FileLength <= 0 || m.UploadedBytes <= 0 {
		return 0
	}
	return float64(m.UploadedBytes) / float64(m.FileLength)
}

// Complete reports whether the cached video file has finished downloading.
func (m CacheMeta) Complete() bool {
	return m.FileLength > 0 && m.BytesCompleted >= m.FileLength
}

// Percent returns the download completion percentage clamped to [0, 100].
func (m CacheMeta) Percent() float64 {
	if m.FileLength <= 0 {
		return 0
	}
	pct := float64(m.BytesCompleted) * 100.0 / float64(m.FileLength)
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

// CacheSummary reports current disk cache state and space usage.
type CacheSummary struct {
	Enabled     bool   `json:"enabled"`
	Dir         string `json:"dir"`
	CapBytes    int64  `json:"cap_bytes"`
	UsedBytes   int64  `json:"used_bytes"`   // total disk bytes across all cached + pinned items
	PinnedBytes int64  `json:"pinned_bytes"` // disk bytes used by pinned/saved items
	ItemCount   int    `json:"item_count"`
}

// DiskCacheStorage implements storage.ClientImplCloser using sparse OS files
// under <dir>/<infohash>/data/<relpath> and a pure-Go piece-completion bitmap
// file <dir>/<infohash>/pieces.bin (zero SQLite, CGO_ENABLED=0 safe).
type DiskCacheStorage struct {
	flushMu    sync.Mutex // serializes disk writes; never acquired while holding mu
	mu         sync.Mutex
	dir        string
	capBytes   int64
	index      map[string]CacheMeta
	open       map[string]*diskTorrent
	indexDirty bool
	flushTimer *time.Timer
	closed     bool
}

var _ storage.ClientImplCloser = (*DiskCacheStorage)(nil)

// NewDiskCacheStorage opens or initializes a disk cache rooted at dir with the
// given unpinned byte cap. It loads index.json, reconciles missing directories,
// and recomputes disk usage from persisted piece bitmaps.
func NewDiskCacheStorage(dir string, capBytes int64) (*DiskCacheStorage, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("disk cache directory is required")
	}
	if capBytes < 0 {
		capBytes = 0
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve cache dir: %w", err)
	}
	if err := os.MkdirAll(absDir, 0o755); err != nil {
		return nil, fmt.Errorf("create cache dir: %w", err)
	}

	d := &DiskCacheStorage{
		dir:      absDir,
		capBytes: capBytes,
		index:    make(map[string]CacheMeta),
		open:     make(map[string]*diskTorrent),
	}
	d.loadAndReconcileLocked()
	return d, nil
}

// Dir returns the absolute root directory of the disk cache.
func (d *DiskCacheStorage) Dir() string {
	return d.dir
}

// CapBytes returns the configured unpinned cache byte cap.
func (d *DiskCacheStorage) CapBytes() int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.capBytes
}

// SetCapBytes updates the unpinned byte cap.
func (d *DiskCacheStorage) SetCapBytes(capBytes int64) {
	if capBytes < 0 {
		capBytes = 0
	}
	d.mu.Lock()
	d.capBytes = capBytes
	d.mu.Unlock()
}

// Summary returns aggregate disk usage and item counts.
func (d *DiskCacheStorage) Summary() CacheSummary {
	d.mu.Lock()
	defer d.mu.Unlock()

	var used, pinned int64
	for _, m := range d.index {
		used += m.DiskBytes
		if m.Pinned {
			pinned += m.DiskBytes
		}
	}
	return CacheSummary{
		Enabled:     d.capBytes > 0,
		Dir:         d.dir,
		CapBytes:    d.capBytes,
		UsedBytes:   used,
		PinnedBytes: pinned,
		ItemCount:   len(d.index),
	}
}

// List returns all tracked CacheMeta entries sorted by LastWatchedAt descending,
// excluding empty unpinned placeholder entries from failed connection attempts.
func (d *DiskCacheStorage) List() []CacheMeta {
	d.mu.Lock()
	out := make([]CacheMeta, 0, len(d.index))
	for _, m := range d.index {
		if !m.Pinned && m.DiskBytes <= 0 && m.BytesCompleted <= 0 && m.FileLength <= 0 {
			continue
		}
		out = append(out, m)
	}
	d.mu.Unlock()

	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastWatchedAt.Equal(out[j].LastWatchedAt) {
			return out[i].LastWatchedAt.After(out[j].LastWatchedAt)
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].InfoHash < out[j].InfoHash
	})
	return out
}

// FindPinnedByMedia scans the index for a pinned cache item matching kind and
// mediaID without copying or sorting the full list. Complete items are
// preferred over incomplete ones; ties pick the most recently watched entry.
func (d *DiskCacheStorage) FindPinnedByMedia(kind string, mediaID int) (CacheMeta, bool) {
	if mediaID <= 0 {
		return CacheMeta{}, false
	}
	kind = strings.ToLower(strings.TrimSpace(kind))

	d.mu.Lock()
	defer d.mu.Unlock()

	var (
		best  CacheMeta
		found bool
	)
	for _, m := range d.index {
		if !m.Pinned || m.MediaID != mediaID {
			continue
		}
		itemKind := cacheItemKind(m)
		if kind != "" && itemKind != kind {
			continue
		}
		if !found || cacheMetaPreferred(m, best) {
			best = m
			found = true
		}
	}
	return best, found
}

func cacheMetaPreferred(a, b CacheMeta) bool {
	if a.Complete() != b.Complete() {
		return a.Complete()
	}
	if !a.LastWatchedAt.Equal(b.LastWatchedAt) {
		return a.LastWatchedAt.After(b.LastWatchedAt)
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.After(b.CreatedAt)
	}
	return a.InfoHash < b.InfoHash
}

// TotalUploadedBytes sums persisted UploadedBytes across tracked entries,
// taking the max of live in-memory upload counters for active seeds. It scans
// the index directly under d.mu with no slice copy or sort.
func (d *DiskCacheStorage) TotalUploadedBytes(live map[string]int64) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()

	var total int64
	seenLive := make(map[string]bool, len(live))
	for ih, m := range d.index {
		if !m.Pinned && m.DiskBytes <= 0 && m.BytesCompleted <= 0 && m.FileLength <= 0 {
			continue
		}
		u := m.UploadedBytes
		if l, ok := live[ih]; ok {
			if l > u {
				u = l
			}
			seenLive[ih] = true
		}
		total += u
	}
	for ih, l := range live {
		if !seenLive[ih] {
			total += l
		}
	}
	return total
}

// Get returns the metadata for infoHash if present in the cache index.
func (d *DiskCacheStorage) Get(infoHash string) (CacheMeta, bool) {
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return CacheMeta{}, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.index[ih]
	return m, ok
}

// LocalFilePath returns the absolute path on disk and CacheMeta if the item's
// FileRelPath exists on disk as a regular file.
func (d *DiskCacheStorage) LocalFilePath(infoHash string) (string, CacheMeta, bool) {
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return "", CacheMeta{}, false
	}
	d.mu.Lock()
	m, ok := d.index[ih]
	d.mu.Unlock()
	if !ok || m.FileRelPath == "" {
		return "", CacheMeta{}, false
	}
	rel, err := sanitizeRelPath(m.FileRelPath)
	if err != nil {
		return "", CacheMeta{}, false
	}
	abs := filepath.Join(d.dir, ih, cacheDataDirName, filepath.FromSlash(rel))
	st, err := os.Stat(abs)
	if err != nil || st.IsDir() {
		return "", CacheMeta{}, false
	}
	return abs, m, true
}

// UpsertMeta inserts or updates metadata for a torrent infohash while
// preserving existing pin state, creation time, resume position, and file
// progress when not explicitly replaced.
func (d *DiskCacheStorage) UpsertMeta(meta CacheMeta) CacheMeta {
	ih := normalizeInfoHash(meta.InfoHash)
	if ih == "" {
		return meta
	}
	now := time.Now()

	d.mu.Lock()
	existing, exists := d.index[ih]
	if !exists {
		existing = CacheMeta{
			InfoHash:   ih,
			CreatedAt:  now,
			SeedPaused: meta.SeedPaused,
			SeedForced: meta.SeedForced,
		}
	}
	existing.InfoHash = ih
	if meta.Title != "" {
		existing.Title = meta.Title
	}
	if meta.Kind != "" {
		existing.Kind = meta.Kind
	}
	if meta.MediaID > 0 {
		existing.MediaID = meta.MediaID
	}
	if meta.Season > 0 {
		existing.Season = meta.Season
	}
	if meta.Episode > 0 {
		existing.Episode = meta.Episode
	}
	if meta.PosterPath != "" {
		existing.PosterPath = meta.PosterPath
	}
	if meta.Quality != "" {
		existing.Quality = meta.Quality
	}
	if meta.MagnetURI != "" {
		existing.MagnetURI = meta.MagnetURI
	}
	if meta.FileName != "" {
		existing.FileName = meta.FileName
	}
	if meta.FileRelPath != "" {
		if clean, err := sanitizeRelPath(meta.FileRelPath); err == nil {
			existing.FileRelPath = clean
		}
	}
	if meta.FileLength > 0 {
		existing.FileLength = meta.FileLength
		existing.FileIndex = meta.FileIndex
	}
	if meta.BytesCompleted > existing.BytesCompleted {
		existing.BytesCompleted = meta.BytesCompleted
	}
	if meta.DiskBytes > existing.DiskBytes {
		existing.DiskBytes = meta.DiskBytes
	}
	if meta.Pinned {
		existing.Pinned = true
	}
	if meta.UploadedBytes > existing.UploadedBytes {
		existing.UploadedBytes = meta.UploadedBytes
	}
	if meta.ResumeSeconds > 0 && existing.ResumeSeconds == 0 {
		existing.ResumeSeconds = meta.ResumeSeconds
	}
	if existing.CreatedAt.IsZero() {
		existing.CreatedAt = now
	}
	if !meta.LastWatchedAt.IsZero() {
		existing.LastWatchedAt = meta.LastWatchedAt
	} else {
		existing.LastWatchedAt = now
	}

	d.index[ih] = existing
	d.indexDirty = true
	d.scheduleFlushLocked()
	d.mu.Unlock()
	return existing
}

// Touch updates LastWatchedAt for infoHash to now if it exists.
func (d *DiskCacheStorage) Touch(infoHash string) {
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return
	}
	d.mu.Lock()
	if m, ok := d.index[ih]; ok {
		m.LastWatchedAt = time.Now()
		d.index[ih] = m
		d.indexDirty = true
		d.scheduleFlushLocked()
	}
	d.mu.Unlock()
}

// UpdateFile records the selected video file details for an active torrent.
func (d *DiskCacheStorage) UpdateFile(infoHash, fileName, fileRelPath string, fileIndex int, fileLength int64) {
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return
	}
	cleanRel, _ := sanitizeRelPath(fileRelPath)

	d.mu.Lock()
	m, ok := d.index[ih]
	if !ok {
		now := time.Now()
		m = CacheMeta{
			InfoHash:      ih,
			CreatedAt:     now,
			LastWatchedAt: now,
		}
	}
	changed := false
	if fileName != "" && m.FileName != fileName {
		m.FileName = fileName
		changed = true
	}
	if cleanRel != "" && m.FileRelPath != cleanRel {
		m.FileRelPath = cleanRel
		changed = true
	}
	if m.FileIndex != fileIndex {
		m.FileIndex = fileIndex
		changed = true
	}
	if fileLength > 0 && m.FileLength != fileLength {
		m.FileLength = fileLength
		changed = true
	}
	if changed {
		d.index[ih] = m
		d.indexDirty = true
		d.scheduleFlushLocked()
	}
	d.mu.Unlock()
}

// UpdateProgress updates BytesCompleted (and DiskBytes from bitmap or bytesCompleted).
func (d *DiskCacheStorage) UpdateProgress(infoHash string, bytesCompleted int64) {
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return
	}
	d.mu.Lock()
	m, ok := d.index[ih]
	if !ok {
		d.mu.Unlock()
		return
	}
	diskBytes := m.DiskBytes
	if dt := d.open[ih]; dt != nil {
		if b := dt.diskBytes(); b > diskBytes {
			diskBytes = b
		}
	}
	if bytesCompleted > diskBytes {
		diskBytes = bytesCompleted
	}
	if m.FileLength > 0 && bytesCompleted >= m.FileLength && m.FileLength > diskBytes {
		diskBytes = m.FileLength
	}
	if m.BytesCompleted != bytesCompleted || m.DiskBytes != diskBytes {
		m.BytesCompleted = bytesCompleted
		m.DiskBytes = diskBytes
		d.index[ih] = m
		d.indexDirty = true
		d.scheduleFlushLocked()
	}
	d.mu.Unlock()
}

// SetPinned toggles whether an item is pinned/saved (exempt from LRU eviction).
func (d *DiskCacheStorage) SetPinned(infoHash string, pinned bool) error {
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return errors.New("invalid info hash")
	}
	d.mu.Lock()
	m, ok := d.index[ih]
	if !ok {
		d.mu.Unlock()
		return fmt.Errorf("cache item %q not found", ih)
	}
	m.Pinned = pinned
	d.index[ih] = m
	d.indexDirty = true
	d.scheduleFlushLocked()
	d.mu.Unlock()
	return nil
}

// SetSeedOverride persists explicit per-item seed forced/paused overrides immediately.
func (d *DiskCacheStorage) SetSeedOverride(infoHash string, forced, paused bool) error {
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return errors.New("invalid info hash")
	}
	d.mu.Lock()
	m, ok := d.index[ih]
	if !ok {
		d.mu.Unlock()
		return fmt.Errorf("cache item %q not found", ih)
	}
	m.SeedForced = forced
	m.SeedPaused = paused
	d.index[ih] = m
	d.indexDirty = true
	d.scheduleFlushLocked()
	d.mu.Unlock()
	return nil
}

// SetUploadedBytes records total uploaded bytes monotonically and schedules an index flush.
func (d *DiskCacheStorage) SetUploadedBytes(infoHash string, total int64) {
	if total <= 0 {
		return
	}
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return
	}
	d.mu.Lock()
	m, ok := d.index[ih]
	if ok && total > m.UploadedBytes {
		m.UploadedBytes = total
		d.index[ih] = m
		d.indexDirty = true
		d.scheduleFlushLocked()
	}
	d.mu.Unlock()
}

// SaveResume persists the playback resume timestamp for a cached item.
func (d *DiskCacheStorage) SaveResume(infoHash string, pos time.Duration) {
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return
	}
	sec := pos.Seconds()
	if sec < 0 {
		sec = 0
	}
	d.mu.Lock()
	m, ok := d.index[ih]
	if !ok {
		d.mu.Unlock()
		return
	}
	m.ResumeSeconds = sec
	m.LastWatchedAt = time.Now()
	d.index[ih] = m
	d.indexDirty = true
	d.scheduleFlushLocked()
	d.mu.Unlock()
}

// EnforceCap removes the oldest unpinned cached items (by LastWatchedAt)
// until total unpinned bytes (including excludeInfoHash if it is unpinned) fit
// within capBytes. Pinned items and excludeInfoHash are never deleted.
func (d *DiskCacheStorage) EnforceCap(excludeInfoHash string) {
	_ = d.EnforceCapWithSeeds(excludeInfoHash, nil)
}

// PlanCapEvictions computes which unpinned items need eviction to bring total
// unpinned usage within capBytes without deleting them yet. Callers can stop
// and flush active seed handles for the returned infohashes before calling Delete.
// Eviction order:
//  1. Never evict excludeInfoHash
//  2. Never evict pinned items
//  3. Evict oldest LastWatchedAt unpinned non-seeding items first
//  4. If still over cap, evict oldest LastWatchedAt unpinned seeding items
func (d *DiskCacheStorage) PlanCapEvictions(excludeInfoHash string, activeSeeds map[string]bool) []string {
	exclude := normalizeInfoHash(excludeInfoHash)

	d.mu.Lock()
	defer d.mu.Unlock()

	return d.planCapEvictionsLocked(exclude, activeSeeds)
}

// EnforceCapWithSeeds evicts unpinned items using the seed-aware LRU order
// described by PlanCapEvictions and returns the list of evicted infohashes.
func (d *DiskCacheStorage) EnforceCapWithSeeds(excludeInfoHash string, activeSeeds map[string]bool) []string {
	exclude := normalizeInfoHash(excludeInfoHash)

	d.mu.Lock()
	plan := d.planCapEvictionsLocked(exclude, activeSeeds)
	if len(plan) == 0 {
		d.mu.Unlock()
		return nil
	}

	var (
		evicted []string
		targets []string
	)
	for _, ih := range plan {
		if target, err := d.detachLocked(ih); err == nil {
			evicted = append(evicted, ih)
			targets = append(targets, target)
		}
	}
	d.mu.Unlock()

	for _, target := range targets {
		_ = os.RemoveAll(target)
	}
	_ = d.persistIndex()
	return evicted
}

func (d *DiskCacheStorage) planCapEvictionsLocked(exclude string, activeSeeds map[string]bool) []string {
	if d.capBytes <= 0 {
		return nil
	}

	// Refresh live disk bytes for any open torrent.
	for ih, dt := range d.open {
		if m, ok := d.index[ih]; ok {
			b := dt.diskBytes()
			if m.FileLength > 0 && m.BytesCompleted >= m.FileLength && m.FileLength > b {
				b = m.FileLength
			}
			if b != m.DiskBytes && b > 0 {
				m.DiskBytes = b
				d.index[ih] = m
				d.indexDirty = true
			}
		}
	}

	var totalUnpinned int64
	type candidate struct {
		ih        string
		watchedAt time.Time
		createdAt time.Time
		diskBytes int64
	}
	var nonSeeds, seeds []candidate

	for ih, m := range d.index {
		if m.Pinned {
			continue
		}
		totalUnpinned += m.DiskBytes
		if ih != exclude {
			c := candidate{
				ih:        ih,
				watchedAt: m.LastWatchedAt,
				createdAt: m.CreatedAt,
				diskBytes: m.DiskBytes,
			}
			if activeSeeds[ih] {
				seeds = append(seeds, c)
			} else {
				nonSeeds = append(nonSeeds, c)
			}
		}
	}

	if totalUnpinned <= d.capBytes || (len(nonSeeds) == 0 && len(seeds) == 0) {
		if d.indexDirty {
			d.scheduleFlushLocked()
		}
		return nil
	}

	sortCandidates := func(cs []candidate) {
		sort.Slice(cs, func(i, j int) bool {
			if !cs[i].watchedAt.Equal(cs[j].watchedAt) {
				return cs[i].watchedAt.Before(cs[j].watchedAt)
			}
			if !cs[i].createdAt.Equal(cs[j].createdAt) {
				return cs[i].createdAt.Before(cs[j].createdAt)
			}
			return cs[i].ih < cs[j].ih
		})
	}
	sortCandidates(nonSeeds)
	sortCandidates(seeds)

	var evict []string
	for _, group := range [][]candidate{nonSeeds, seeds} {
		for _, c := range group {
			if totalUnpinned <= d.capBytes {
				break
			}
			evict = append(evict, c.ih)
			totalUnpinned -= c.diskBytes
		}
	}
	if d.indexDirty {
		d.scheduleFlushLocked()
	}
	return evict
}

// Delete closes any open handle for infoHash, removes its directory on disk,
// and removes it from index.json.
func (d *DiskCacheStorage) Delete(infoHash string) error {
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return errors.New("invalid info hash")
	}
	d.mu.Lock()
	target, err := d.detachLocked(ih)
	d.mu.Unlock()

	if target != "" {
		if rmErr := os.RemoveAll(target); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			rmErr = fmt.Errorf("remove cache item %s: %w", ih, rmErr)
			if err == nil {
				err = rmErr
			}
		}
	}
	if flushErr := d.persistIndex(); err == nil {
		err = flushErr
	}
	return err
}

// ClearUnpinned removes all unpinned items except excludeInfoHash.
func (d *DiskCacheStorage) ClearUnpinned(excludeInfoHash string) error {
	exclude := normalizeInfoHash(excludeInfoHash)
	d.mu.Lock()
	var toDelete []string
	for ih, m := range d.index {
		if !m.Pinned && ih != exclude {
			toDelete = append(toDelete, ih)
		}
	}
	var (
		errs    []error
		targets []string
	)
	for _, ih := range toDelete {
		target, err := d.detachLocked(ih)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		targets = append(targets, target)
	}
	d.mu.Unlock()

	for _, target := range targets {
		if err := os.RemoveAll(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if err := d.persistIndex(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// detachLocked removes infoHash from in-memory state and returns its directory
// path so the caller can remove it from disk after releasing d.mu.
func (d *DiskCacheStorage) detachLocked(ih string) (string, error) {
	if !isSafeInfoHash(ih) {
		return "", fmt.Errorf("unsafe info hash %q", ih)
	}
	if dt, ok := d.open[ih]; ok {
		delete(d.open, ih)
		dt.closeNoFlush()
	}
	delete(d.index, ih)
	d.indexDirty = true
	return filepath.Join(d.dir, ih), nil
}

// SaveInfoBytes persists the raw bencoded torrent info dictionary to info.bin
// so subsequent resumes resolve metadata immediately without network peers.
func (d *DiskCacheStorage) SaveInfoBytes(infoHash string, infoBytes []byte) {
	ih := normalizeInfoHash(infoHash)
	if !isSafeInfoHash(ih) || len(infoBytes) == 0 {
		return
	}
	tDir := filepath.Join(d.dir, ih)
	if err := os.MkdirAll(tDir, 0o755); err != nil {
		return
	}
	_ = atomicWriteFile(filepath.Join(tDir, infoBytesFileName), infoBytes, 0o600)
}

// LoadInfoBytes reads a previously persisted info.bin for infoHash, if present.
func (d *DiskCacheStorage) LoadInfoBytes(infoHash string) []byte {
	ih := normalizeInfoHash(infoHash)
	if !isSafeInfoHash(ih) {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(d.dir, ih, infoBytesFileName))
	if err != nil || len(b) == 0 {
		return nil
	}
	return b
}

// PruneEmpty removes an unpinned entry if no media bytes were ever downloaded
// (e.g. a dead server that timed out during automatic failover).
func (d *DiskCacheStorage) PruneEmpty(infoHash string) {
	ih := normalizeInfoHash(infoHash)
	if !isSafeInfoHash(ih) {
		return
	}
	d.mu.Lock()
	m, ok := d.index[ih]
	if !ok || m.Pinned || m.DiskBytes > 0 || m.BytesCompleted > 0 || m.FileLength > 0 {
		d.mu.Unlock()
		return
	}
	target, _ := d.detachLocked(ih)
	d.mu.Unlock()

	if target != "" {
		_ = os.RemoveAll(target)
	}
	_ = d.persistIndex()
}

// Flush persists all dirty piece bitmaps and index.json atomically without
// holding d.mu across disk I/O or marshaling.
func (d *DiskCacheStorage) Flush() error {
	d.flushMu.Lock()
	defer d.flushMu.Unlock()

	type bitmapSnapshot struct {
		dt   *diskTorrent
		ih   string
		path string
		data []byte
	}

	d.mu.Lock()
	if d.flushTimer != nil {
		d.flushTimer.Stop()
		d.flushTimer = nil
	}
	var bitmaps []bitmapSnapshot
	for ih, dt := range d.open {
		if path, data, ok := dt.snapshotBitmap(); ok {
			bitmaps = append(bitmaps, bitmapSnapshot{
				dt:   dt,
				ih:   ih,
				path: path,
				data: data,
			})
		}
		if m, ok := d.index[ih]; ok {
			b := dt.diskBytes()
			if m.FileLength > 0 && m.BytesCompleted >= m.FileLength && m.FileLength > b {
				b = m.FileLength
			}
			if b > 0 && b != m.DiskBytes {
				m.DiskBytes = b
				d.index[ih] = m
				d.indexDirty = true
			}
		}
	}
	indexSnap := d.snapshotIndexLocked()
	d.mu.Unlock()

	var errs []error
	for _, snap := range bitmaps {
		if err := atomicWriteFile(snap.path, snap.data, 0o600); err != nil {
			snap.dt.markBitmapDirty()
			errs = append(errs, fmt.Errorf("write piece bitmap %s: %w", snap.ih, err))
		}
	}
	if indexSnap != nil {
		if err := d.writeIndexSnapshot(indexSnap); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Close flushes all pending bitmaps and index.json and closes open file handles.
func (d *DiskCacheStorage) Close() error {
	d.flushMu.Lock()
	defer d.flushMu.Unlock()

	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	if d.flushTimer != nil {
		d.flushTimer.Stop()
		d.flushTimer = nil
	}
	openList := make([]*diskTorrent, 0, len(d.open))
	for ih, dt := range d.open {
		openList = append(openList, dt)
		if m, ok := d.index[ih]; ok {
			b := dt.diskBytes()
			if m.FileLength > 0 && m.BytesCompleted >= m.FileLength && m.FileLength > b {
				b = m.FileLength
			}
			if b > 0 && b != m.DiskBytes {
				m.DiskBytes = b
				d.index[ih] = m
				d.indexDirty = true
			}
		}
	}
	clear(d.open)
	indexSnap := d.snapshotIndexLocked()
	d.mu.Unlock()

	var errs []error
	for _, dt := range openList {
		if err := dt.closeAndFlush(); err != nil {
			errs = append(errs, err)
		}
	}
	if indexSnap != nil {
		if err := d.writeIndexSnapshot(indexSnap); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// OpenTorrent opens or resumes sparse file storage and piece bitmap for infoHash.
func (d *DiskCacheStorage) OpenTorrent(_ context.Context, info *metainfo.Info, infoHash metainfo.Hash) (storage.TorrentImpl, error) {
	ih := normalizeInfoHash(infoHash.HexString())
	if !isSafeInfoHash(ih) {
		return storage.TorrentImpl{}, fmt.Errorf("invalid info hash %q", ih)
	}
	torrentDir := filepath.Join(d.dir, ih)
	dataDir := filepath.Join(torrentDir, cacheDataDirName)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return storage.TorrentImpl{}, fmt.Errorf("create torrent data dir: %w", err)
	}

	dt := &diskTorrent{
		store:      d,
		ih:         ih,
		torrentDir: torrentDir,
		dataDir:    dataDir,
		bitmapPath: filepath.Join(torrentDir, pieceBitmapFileName),
		files:      make(map[string]*os.File),
	}
	dt.loadBitmap()
	if info != nil {
		dt.initInfo(info)
	}

	d.mu.Lock()
	d.open[ih] = dt
	if _, ok := d.index[ih]; !ok {
		now := time.Now()
		d.index[ih] = CacheMeta{
			InfoHash:      ih,
			CreatedAt:     now,
			LastWatchedAt: now,
			DiskBytes:     dt.diskBytes(),
		}
		d.indexDirty = true
		d.scheduleFlushLocked()
	}
	d.mu.Unlock()

	return storage.TorrentImpl{
		Piece: func(p metainfo.Piece) storage.PieceImpl {
			if p.Info != nil {
				dt.initInfo(p.Info)
			}
			return &diskPiece{
				dt:     dt,
				index:  p.Index(),
				offset: p.Offset(),
				length: p.Length(),
			}
		},
		PieceWithHash: func(p metainfo.Piece, _ g.Option[[]byte]) storage.PieceImpl {
			if p.Info != nil {
				dt.initInfo(p.Info)
			}
			return &diskPiece{
				dt:     dt,
				index:  p.Index(),
				offset: p.Offset(),
				length: p.Length(),
			}
		},
		Close: func() error {
			d.mu.Lock()
			if cur := d.open[ih]; cur == dt {
				delete(d.open, ih)
			}
			if m, ok := d.index[ih]; ok {
				b := dt.diskBytes()
				if m.FileLength > 0 && m.BytesCompleted >= m.FileLength && m.FileLength > b {
					b = m.FileLength
				}
				if b > 0 && b != m.DiskBytes {
					m.DiskBytes = b
					d.index[ih] = m
					d.indexDirty = true
				}
			}
			d.mu.Unlock()

			d.flushMu.Lock()
			errClose := dt.closeAndFlush()
			d.mu.Lock()
			indexSnap := d.snapshotIndexLocked()
			d.mu.Unlock()
			var errIdx error
			if indexSnap != nil {
				errIdx = d.writeIndexSnapshot(indexSnap)
			}
			d.flushMu.Unlock()
			return errors.Join(errClose, errIdx)
		},
	}, nil
}

func (d *DiskCacheStorage) scheduleFlushLocked() {
	if d.closed || d.flushTimer != nil {
		return
	}
	d.flushTimer = time.AfterFunc(diskFlushDebounce, func() {
		_ = d.Flush()
	})
}

func (d *DiskCacheStorage) markDirty() {
	d.mu.Lock()
	d.scheduleFlushLocked()
	d.mu.Unlock()
}

func (d *DiskCacheStorage) loadAndReconcileLocked() {
	indexPath := filepath.Join(d.dir, cacheIndexFileName)
	data, err := os.ReadFile(indexPath)
	if err == nil && len(data) > 0 {
		var loaded map[string]CacheMeta
		if json.Unmarshal(data, &loaded) == nil {
			for k, m := range loaded {
				ih := normalizeInfoHash(k)
				if !isSafeInfoHash(ih) {
					continue
				}
				m.InfoHash = ih
				d.index[ih] = m
			}
		}
	}

	changed := false
	for ih, m := range d.index {
		tDir := filepath.Join(d.dir, ih)
		st, err := os.Stat(tDir)
		if err != nil || !st.IsDir() {
			delete(d.index, ih)
			changed = true
			continue
		}
		diskBytes := measureBitmapBytes(filepath.Join(tDir, pieceBitmapFileName))
		if m.FileRelPath != "" {
			if clean, err := sanitizeRelPath(m.FileRelPath); err == nil {
				m.FileRelPath = clean
				fPath := filepath.Join(tDir, cacheDataDirName, filepath.FromSlash(clean))
				if fst, err := os.Stat(fPath); err == nil && !fst.IsDir() {
					if m.Complete() && fst.Size() > diskBytes {
						diskBytes = fst.Size()
					} else if diskBytes == 0 && fst.Size() > 0 {
						if m.BytesCompleted > 0 && m.BytesCompleted < fst.Size() {
							diskBytes = m.BytesCompleted
						} else {
							diskBytes = fst.Size()
						}
					}
				}
			}
		}
		if m.FileLength > 0 && m.BytesCompleted >= m.FileLength && m.FileLength > diskBytes {
			diskBytes = m.FileLength
		}
		if !m.Pinned && diskBytes == 0 && m.BytesCompleted == 0 && m.FileLength == 0 {
			delete(d.index, ih)
			_ = os.RemoveAll(tDir)
			changed = true
			continue
		}
		if diskBytes > 0 && diskBytes != m.DiskBytes {
			m.DiskBytes = diskBytes
			changed = true
		}
		d.index[ih] = m
	}

	if changed {
		d.indexDirty = true
		_ = d.persistIndex()
	}
}

// snapshotIndexLocked clones the index into a detached map when dirty and
// clears the dirty flag. Caller must hold d.mu.
func (d *DiskCacheStorage) snapshotIndexLocked() map[string]CacheMeta {
	if !d.indexDirty {
		return nil
	}
	snap := make(map[string]CacheMeta, len(d.index))
	for ih, meta := range d.index {
		snap[ih] = meta
	}
	d.indexDirty = false
	return snap
}

// writeIndexSnapshot marshals and atomically writes a previously captured
// index snapshot. Caller must hold d.flushMu and must not hold d.mu.
func (d *DiskCacheStorage) writeIndexSnapshot(snap map[string]CacheMeta) error {
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		d.mu.Lock()
		d.indexDirty = true
		d.mu.Unlock()
		return fmt.Errorf("marshal cache index: %w", err)
	}
	if err := atomicWriteFile(filepath.Join(d.dir, cacheIndexFileName), data, 0o600); err != nil {
		d.mu.Lock()
		d.indexDirty = true
		d.mu.Unlock()
		return fmt.Errorf("write cache index: %w", err)
	}
	return nil
}

// persistIndex snapshots dirty index state under d.mu and writes it while
// holding only d.flushMu.
func (d *DiskCacheStorage) persistIndex() error {
	d.flushMu.Lock()
	defer d.flushMu.Unlock()

	d.mu.Lock()
	snap := d.snapshotIndexLocked()
	d.mu.Unlock()
	if snap == nil {
		return nil
	}
	return d.writeIndexSnapshot(snap)
}

type diskFileLayout struct {
	relPath string
	offset  int64
	length  int64
}

type diskTorrent struct {
	store      *DiskCacheStorage
	ih         string
	torrentDir string
	dataDir    string
	bitmapPath string

	mu          sync.Mutex
	infoSet     bool
	layout      []diskFileLayout
	files       map[string]*os.File
	pieceLength int64
	totalLength int64
	bitmap      []byte
	dirty       bool
	closed      bool
}

func (dt *diskTorrent) initInfo(info *metainfo.Info) {
	if info == nil {
		return
	}
	dt.mu.Lock()
	defer dt.mu.Unlock()
	if dt.infoSet {
		return
	}
	dt.infoSet = true
	if info.PieceLength > 0 {
		dt.pieceLength = info.PieceLength
	}
	total := info.TotalLength()
	if total > 0 {
		dt.totalLength = total
	}

	upverted := info.UpvertedFiles()
	layout := make([]diskFileLayout, 0, len(upverted))
	var running int64
	for _, fi := range upverted {
		rel, err := sanitizeRelPath(fi.DisplayPath(info))
		if err != nil {
			continue
		}
		off := fi.TorrentOffset
		if off == 0 && running > 0 {
			off = running
		}
		layout = append(layout, diskFileLayout{
			relPath: rel,
			offset:  off,
			length:  fi.Length,
		})
		running = off + fi.Length
	}
	dt.layout = layout

	if numPieces := info.NumPieces(); numPieces > 0 {
		need := (numPieces + 7) / 8
		if len(dt.bitmap) < need {
			grown := make([]byte, need)
			copy(grown, dt.bitmap)
			dt.bitmap = grown
		}
	}
}

func (dt *diskTorrent) loadBitmap() {
	data, err := os.ReadFile(dt.bitmapPath)
	if err != nil || len(data) < pieceBitmapHeaderLen {
		return
	}
	if string(data[:4]) != pieceBitmapMagic {
		return
	}
	dt.mu.Lock()
	dt.pieceLength = int64(binary.LittleEndian.Uint64(data[4:12]))
	dt.totalLength = int64(binary.LittleEndian.Uint64(data[12:20]))
	dt.bitmap = append([]byte(nil), data[pieceBitmapHeaderLen:]...)
	dt.mu.Unlock()
}

// snapshotBitmap captures the serialized piece bitmap if dirty and clears the
// dirty flag. The caller writes the returned bytes outside dt.mu.
func (dt *diskTorrent) snapshotBitmap() (string, []byte, bool) {
	dt.mu.Lock()
	if !dt.dirty {
		dt.mu.Unlock()
		return "", nil, false
	}
	buf := make([]byte, pieceBitmapHeaderLen+len(dt.bitmap))
	copy(buf[:4], pieceBitmapMagic)
	binary.LittleEndian.PutUint64(buf[4:12], uint64(max(int64(0), dt.pieceLength)))
	binary.LittleEndian.PutUint64(buf[12:20], uint64(max(int64(0), dt.totalLength)))
	copy(buf[pieceBitmapHeaderLen:], dt.bitmap)
	dt.dirty = false
	dt.mu.Unlock()
	return dt.bitmapPath, buf, true
}

func (dt *diskTorrent) markBitmapDirty() {
	dt.mu.Lock()
	dt.dirty = true
	dt.mu.Unlock()
}

func (dt *diskTorrent) flushBitmap() error {
	path, buf, ok := dt.snapshotBitmap()
	if !ok {
		return nil
	}
	if err := atomicWriteFile(path, buf, 0o600); err != nil {
		dt.markBitmapDirty()
		return fmt.Errorf("write piece bitmap %s: %w", dt.ih, err)
	}
	return nil
}

func (dt *diskTorrent) diskBytes() int64 {
	dt.mu.Lock()
	defer dt.mu.Unlock()
	return computeBitmapBytes(dt.pieceLength, dt.totalLength, dt.bitmap)
}

func (dt *diskTorrent) closeAndFlush() error {
	errFlush := dt.flushBitmap()
	dt.closeNoFlush()
	return errFlush
}

func (dt *diskTorrent) closeNoFlush() {
	dt.mu.Lock()
	dt.closed = true
	for k, f := range dt.files {
		_ = f.Close()
		delete(dt.files, k)
	}
	dt.mu.Unlock()
}

func (dt *diskTorrent) ensureBitLocked(idx int) {
	need := (idx / 8) + 1
	if len(dt.bitmap) < need {
		grown := make([]byte, need)
		copy(grown, dt.bitmap)
		dt.bitmap = grown
	}
}

func (dt *diskTorrent) openFileLocked(rel string, create bool) (*os.File, error) {
	if f, ok := dt.files[rel]; ok {
		return f, nil
	}
	abs := filepath.Join(dt.dataDir, filepath.FromSlash(rel))
	if create {
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			return nil, err
		}
		dt.files[rel] = f
		return f, nil
	}
	f, err := os.OpenFile(abs, os.O_RDWR, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, io.EOF
		}
		return nil, err
	}
	dt.files[rel] = f
	return f, nil
}

type fileSpan struct {
	relPath string
	fileOff int64
	length  int64
}

func (dt *diskTorrent) spansLocked(torrentOff, length int64) []fileSpan {
	if length <= 0 {
		return nil
	}
	if len(dt.layout) == 0 {
		// Fallback when info wasn't provided (e.g., direct Piece storage tests).
		return []fileSpan{{
			relPath: "torrent.bin",
			fileOff: torrentOff,
			length:  length,
		}}
	}
	end := torrentOff + length
	var out []fileSpan
	for _, lf := range dt.layout {
		if lf.length <= 0 {
			continue
		}
		fEnd := lf.offset + lf.length
		if fEnd <= torrentOff {
			continue
		}
		if lf.offset >= end {
			break
		}
		lo := max(torrentOff, lf.offset)
		hi := min(end, fEnd)
		if hi > lo {
			out = append(out, fileSpan{
				relPath: lf.relPath,
				fileOff: lo - lf.offset,
				length:  hi - lo,
			})
		}
	}
	return out
}

type diskPiece struct {
	dt     *diskTorrent
	index  int
	offset int64
	length int64
}

var _ storage.PieceImpl = (*diskPiece)(nil)

func (p *diskPiece) ReadAt(b []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative read offset: %d", off)
	}
	if len(b) == 0 {
		return 0, nil
	}
	if p.length > 0 && off >= p.length {
		return 0, io.EOF
	}
	want := int64(len(b))
	if p.length > 0 && off+want > p.length {
		want = p.length - off
	}

	dt := p.dt
	dt.mu.Lock()
	if dt.closed {
		dt.mu.Unlock()
		return 0, io.EOF
	}
	spans := dt.spansLocked(p.offset+off, want)
	if len(spans) == 0 {
		dt.mu.Unlock()
		return 0, io.EOF
	}

	totalRead := 0
	for _, sp := range spans {
		f, err := dt.openFileLocked(sp.relPath, false)
		if err != nil {
			dt.mu.Unlock()
			if totalRead > 0 {
				return totalRead, err
			}
			return 0, io.EOF
		}
		n, err := f.ReadAt(b[totalRead:totalRead+int(sp.length)], sp.fileOff)
		totalRead += n
		if err != nil {
			dt.mu.Unlock()
			return totalRead, err
		}
	}
	dt.mu.Unlock()

	if totalRead < len(b) {
		return totalRead, io.EOF
	}
	return totalRead, nil
}

func (p *diskPiece) WriteAt(b []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative write offset: %d", off)
	}
	if len(b) == 0 {
		return 0, nil
	}

	dt := p.dt
	dt.mu.Lock()
	if dt.closed {
		dt.mu.Unlock()
		return 0, errors.New("disk cache torrent is closed")
	}
	if p.length > 0 && dt.pieceLength == 0 {
		dt.pieceLength = p.length
	}
	spans := dt.spansLocked(p.offset+off, int64(len(b)))
	if len(spans) == 0 {
		dt.mu.Unlock()
		return 0, errors.New("piece write outside torrent file layout")
	}

	totalWritten := 0
	for _, sp := range spans {
		f, err := dt.openFileLocked(sp.relPath, true)
		if err != nil {
			dt.mu.Unlock()
			return totalWritten, err
		}
		n, err := f.WriteAt(b[totalWritten:totalWritten+int(sp.length)], sp.fileOff)
		totalWritten += n
		if err != nil {
			dt.mu.Unlock()
			return totalWritten, err
		}
	}
	dt.mu.Unlock()
	return totalWritten, nil
}

func (p *diskPiece) MarkComplete() error {
	dt := p.dt
	dt.mu.Lock()
	if dt.closed {
		dt.mu.Unlock()
		return nil
	}
	if p.length > 0 && dt.pieceLength == 0 {
		dt.pieceLength = p.length
	}
	dt.ensureBitLocked(p.index)
	bit := byte(1 << (uint(p.index) % 8))
	changed := (dt.bitmap[p.index/8] & bit) == 0
	dt.bitmap[p.index/8] |= bit
	if changed {
		dt.dirty = true
	}
	dt.mu.Unlock()

	if changed {
		dt.store.markDirty()
	}
	return nil
}

func (p *diskPiece) MarkNotComplete() error {
	dt := p.dt
	dt.mu.Lock()
	if dt.closed {
		dt.mu.Unlock()
		return nil
	}
	changed := false
	if p.index/8 < len(dt.bitmap) {
		bit := byte(1 << (uint(p.index) % 8))
		if (dt.bitmap[p.index/8] & bit) != 0 {
			dt.bitmap[p.index/8] &^= bit
			dt.dirty = true
			changed = true
		}
	}
	dt.mu.Unlock()

	if changed {
		dt.store.markDirty()
	}
	return nil
}

func (p *diskPiece) Completion() storage.Completion {
	dt := p.dt
	dt.mu.Lock()
	defer dt.mu.Unlock()
	if p.index < 0 || p.index/8 >= len(dt.bitmap) {
		return storage.Completion{Complete: false, Ok: true}
	}
	bit := byte(1 << (uint(p.index) % 8))
	return storage.Completion{
		Complete: (dt.bitmap[p.index/8] & bit) != 0,
		Ok:       true,
	}
}

func measureBitmapBytes(bitmapPath string) int64 {
	data, err := os.ReadFile(bitmapPath)
	if err != nil || len(data) < pieceBitmapHeaderLen {
		return 0
	}
	if string(data[:4]) != pieceBitmapMagic {
		return 0
	}
	pieceLen := int64(binary.LittleEndian.Uint64(data[4:12]))
	totalLen := int64(binary.LittleEndian.Uint64(data[12:20]))
	return computeBitmapBytes(pieceLen, totalLen, data[pieceBitmapHeaderLen:])
}

func computeBitmapBytes(pieceLen, totalLen int64, bitmap []byte) int64 {
	if pieceLen <= 0 || len(bitmap) == 0 {
		return 0
	}
	var total int64
	for byteIdx, b := range bitmap {
		if b == 0 {
			continue
		}
		for bit := range 8 {
			if (b & (1 << uint(bit))) == 0 {
				continue
			}
			idx := int64(byteIdx*8 + bit)
			off := idx * pieceLen
			if totalLen > 0 && off >= totalLen {
				break
			}
			plen := pieceLen
			if totalLen > 0 && off+plen > totalLen {
				plen = totalLen - off
			}
			total += plen
		}
	}
	return total
}

func normalizeInfoHash(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func isSafeInfoHash(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func sanitizeRelPath(raw string) (string, error) {
	s := strings.ReplaceAll(raw, "\\", "/")
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("empty path")
	}
	parts := strings.Split(s, "/")
	clean := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", fmt.Errorf("path traversal rejected: %q", raw)
		}
		clean = append(clean, p)
	}
	if len(clean) == 0 {
		return "", errors.New("empty cleaned path")
	}
	return path.Join(clean...), nil
}

func atomicWriteFile(targetPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
