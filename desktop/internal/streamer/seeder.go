package streamer

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/unedtamps/orbit-desktop/internal/diag"
	"golang.org/x/time/rate"
)

const (
	defaultMaxActiveSeeds = 3
	seedMonitorInterval   = 2 * time.Second
	seedMinBurstBytes     = int64(64 << 10)
	seedMaxBurstBytes     = int64(2 << 20)
	seedUnlimitedBurst    = 256 << 10
)

// SeedConfig configures qBittorrent-style background seeding behavior.
type SeedConfig struct {
	Enabled        bool
	MaxUploadKBps  int     // 0 = unlimited
	MaxSeedRatio   float64 // 0 = unlimited
	MaxActiveSeeds int     // <=0 defaults to 3
}

// SeedItemStatus describes the seeding state and metrics for a single cached item.
type SeedItemStatus struct {
	InfoHash      string  `json:"info_hash"`
	State         string  `json:"state"` // "seeding", "paused_leech", "paused_user", "queued", "ratio_reached", "idle"
	UploadRate    float64 `json:"upload_rate"`
	UploadedBytes int64   `json:"uploaded_bytes"`
	Ratio         float64 `json:"ratio"`
	NumPeers      int     `json:"num_peers"`
}

// SeedSummary aggregates global seeding status across the engine.
type SeedSummary struct {
	Enabled        bool    `json:"enabled"`
	ActiveCount    int     `json:"active_count"`
	PausedForLeech bool    `json:"paused_for_leech"`
	UploadRate     float64 `json:"upload_rate"`
	TotalUploaded  int64   `json:"total_uploaded"`
}

type seedEntry struct {
	infoHash         string
	torrent          *torrent.Torrent
	activeOwned      bool
	state            string // "seeding", "paused_leech", "queued", "ratio_reached", "paused_user", "idle"
	baseUploaded     int64
	lastTorrentBytes int64
	lastSampleTime   time.Time
	uploadRate       float64
	numPeers         int
}

func normalizeSeedConfig(cfg SeedConfig) SeedConfig {
	if cfg.MaxUploadKBps < 0 {
		cfg.MaxUploadKBps = 0
	}
	if cfg.MaxSeedRatio < 0 {
		cfg.MaxSeedRatio = 0
	}
	if cfg.MaxActiveSeeds <= 0 {
		cfg.MaxActiveSeeds = defaultMaxActiveSeeds
	}
	return cfg
}

func limiterParams(maxUploadKBps int) (rate.Limit, int) {
	if maxUploadKBps <= 0 {
		return rate.Inf, seedUnlimitedBurst
	}
	bytesPerSec := int64(maxUploadKBps) * 1024
	burst := bytesPerSec / 4
	if burst < seedMinBurstBytes {
		burst = seedMinBurstBytes
	}
	if burst > seedMaxBurstBytes {
		burst = seedMaxBurstBytes
	}
	return rate.Limit(bytesPerSec), int(burst)
}

func isRatioReached(meta CacheMeta, cfg SeedConfig) bool {
	return cfg.MaxSeedRatio > 0 && meta.SeedRatio() >= cfg.MaxSeedRatio
}

func isEligibleForSeed(meta CacheMeta, cfg SeedConfig) bool {
	return meta.Complete() && !meta.SeedPaused && (cfg.Enabled || meta.SeedForced) && !isRatioReached(meta, cfg)
}

func sortSeedCandidates(eligible []CacheMeta) {
	sort.Slice(eligible, func(i, j int) bool {
		a, b := eligible[i], eligible[j]
		aPrio := a.Pinned || a.SeedForced
		bPrio := b.Pinned || b.SeedForced
		if aPrio != bPrio {
			return aPrio
		}
		if a.SeedForced != b.SeedForced {
			return a.SeedForced
		}
		if !a.LastWatchedAt.Equal(b.LastWatchedAt) {
			return a.LastWatchedAt.After(b.LastWatchedAt)
		}
		return a.InfoHash < b.InfoHash
	})
}

func entryTotalUploaded(entry *seedEntry) int64 {
	if entry == nil {
		return 0
	}
	total := entry.baseUploaded
	if entry.torrent != nil {
		st := entry.torrent.Stats()
		if n := st.BytesWrittenData.Int64(); n > 0 {
			total += n
		}
	}
	return total
}

// SeedConfig returns the current normalized seeding configuration.
func (e *Engine) SeedConfig() SeedConfig {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.seedCfg
}

// SetSeedConfig updates seeding limits dynamically and reconciles active seeds.
func (e *Engine) SetSeedConfig(cfg SeedConfig) {
	cfg = normalizeSeedConfig(cfg)
	limit, burst := limiterParams(cfg.MaxUploadKBps)

	e.mu.Lock()
	e.seedCfg = cfg
	limiter := e.uploadLimiter
	closed := e.closed
	e.mu.Unlock()

	if limiter != nil {
		limiter.SetLimit(limit)
		limiter.SetBurst(burst)
	}
	if !closed && e.diskCache != nil {
		e.reconcileSeeds()
	}
}

// SeedSummary returns a thread-safe snapshot of global seeding metrics.
func (e *Engine) SeedSummary() SeedSummary {
	type seedSample struct {
		ih   string
		base int64
		t    *torrent.Torrent
	}

	e.mu.Lock()
	summary := SeedSummary{
		Enabled:        e.seedCfg.Enabled,
		PausedForLeech: e.pausedForLeech,
		UploadRate:     e.totalUploadRate,
	}
	dc := e.diskCache
	samples := make([]seedSample, 0, len(e.seeds))
	for ih, entry := range e.seeds {
		if entry.state == "seeding" {
			summary.ActiveCount++
		}
		samples = append(samples, seedSample{
			ih:   ih,
			base: entry.baseUploaded,
			t:    entry.torrent,
		})
	}
	e.mu.Unlock()

	liveUploaded := make(map[string]int64, len(samples))
	for _, s := range samples {
		total := s.base
		if s.t != nil {
			st := s.t.Stats()
			if n := st.BytesWrittenData.Int64(); n > 0 {
				total += n
			}
		}
		liveUploaded[s.ih] = total
	}
	if dc != nil {
		summary.TotalUploaded = dc.TotalUploadedBytes(liveUploaded)
	}
	return summary
}

// SeedStatus returns the seeding state and metrics for a single cached item.
func (e *Engine) SeedStatus(infoHash string) SeedItemStatus {
	ih := normalizeInfoHash(infoHash)
	status := SeedItemStatus{
		InfoHash: ih,
		State:    "idle",
	}
	if ih == "" || e.diskCache == nil {
		return status
	}
	meta, ok := e.diskCache.Get(ih)
	if !ok {
		return status
	}
	status.UploadedBytes = meta.UploadedBytes
	status.Ratio = meta.SeedRatio()

	e.mu.Lock()
	cfg := e.seedCfg
	pausedForLeech := e.pausedForLeech
	entry := e.seeds[ih]
	var (
		hasEntry    bool
		entryState  string
		entryRate   float64
		entryPeers  int
		entryBase   int64
		entryT      *torrent.Torrent
		entryUpload int64
	)
	if entry != nil {
		hasEntry = true
		entryState = entry.state
		entryRate = entry.uploadRate
		entryPeers = entry.numPeers
		entryBase = entry.baseUploaded
		entryT = entry.torrent
	}
	e.mu.Unlock()

	if entryT != nil {
		st := entryT.Stats()
		if n := st.BytesWrittenData.Int64(); n > 0 {
			entryUpload = entryBase + n
		} else {
			entryUpload = entryBase
		}
	} else if hasEntry {
		entryUpload = entryBase
	}

	if entryUpload > status.UploadedBytes {
		status.UploadedBytes = entryUpload
		if meta.FileLength > 0 {
			status.Ratio = float64(status.UploadedBytes) / float64(meta.FileLength)
		}
	}

	if !meta.Complete() {
		status.State = "idle"
		return status
	}
	if meta.SeedPaused {
		status.State = "paused_user"
		return status
	}
	if !(cfg.Enabled || meta.SeedForced) {
		status.State = "idle"
		return status
	}
	if isRatioReached(meta, cfg) || (cfg.MaxSeedRatio > 0 && status.Ratio >= cfg.MaxSeedRatio) {
		status.State = "ratio_reached"
		return status
	}
	if hasEntry {
		status.State = entryState
		status.UploadRate = entryRate
		status.NumPeers = entryPeers
		return status
	}
	if pausedForLeech {
		status.State = "paused_leech"
	}
	return status
}

// ToggleItemSeed toggles explicit per-item seeding override and returns the new
// desired seeding state (true = force-seeding enabled, false = user paused).
func (e *Engine) ToggleItemSeed(infoHash string) (bool, error) {
	if e.diskCache == nil {
		return false, errors.New("disk cache is disabled")
	}
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return false, errors.New("invalid info hash")
	}
	meta, ok := e.diskCache.Get(ih)
	if !ok {
		return false, fmt.Errorf("cache item %q not found", ih)
	}

	e.mu.Lock()
	cfg := e.seedCfg
	e.mu.Unlock()

	currentlyWanted := !meta.SeedPaused && (cfg.Enabled || meta.SeedForced)
	var (
		forced   bool
		paused   bool
		newState bool
	)
	if currentlyWanted {
		forced = false
		paused = true
		newState = false
	} else {
		forced = true
		paused = false
		newState = true
	}

	if err := e.diskCache.SetSeedOverride(ih, forced, paused); err != nil {
		return false, err
	}
	e.reconcileSeeds()
	return newState, nil
}

func (e *Engine) isLeeching() bool {
	e.mu.Lock()
	s := e.active
	e.mu.Unlock()
	if s == nil {
		return false
	}
	return s.isLeeching()
}

func (e *Engine) startSeedMonitor() {
	if e.diskCache == nil || e.seedDone == nil {
		return
	}
	e.seedWG.Add(1)
	go e.seedLoop()
}

func (e *Engine) seedLoop() {
	defer e.seedWG.Done()
	ticker := time.NewTicker(seedMonitorInterval)
	defer ticker.Stop()

	for {
		select {
		case <-e.seedDone:
			return
		case <-ticker.C:
			e.seedTick()
		}
	}
}

func (e *Engine) seedTick() {
	if e.diskCache == nil {
		return
	}
	now := time.Now()
	leeching := e.isLeeching()

	type sample struct {
		ih        string
		entry     *seedEntry
		t         *torrent.Torrent
		base      int64
		prevBytes int64
		prevTime  time.Time
	}

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	cfg := e.seedCfg
	prevPaused := e.pausedForLeech
	samples := make([]sample, 0, len(e.seeds))
	for ih, entry := range e.seeds {
		if entry.state == "seeding" && entry.torrent != nil {
			samples = append(samples, sample{
				ih:        ih,
				entry:     entry,
				t:         entry.torrent,
				base:      entry.baseUploaded,
				prevBytes: entry.lastTorrentBytes,
				prevTime:  entry.lastSampleTime,
			})
		}
	}
	e.mu.Unlock()

	type update struct {
		ih       string
		entry    *seedEntry
		curBytes int64
		rate     float64
		numPeers int
	}

	updates := make([]update, 0, len(samples))
	needReconcile := leeching != prevPaused

	for _, s := range samples {
		st := s.t.Stats()
		cur := st.BytesWrittenData.Int64()
		if cur < 0 {
			cur = 0
		}
		total := s.base + cur
		e.diskCache.SetUploadedBytes(s.ih, total)

		var uploadRate float64
		delta := cur - s.prevBytes
		if delta > 0 && !s.prevTime.IsZero() {
			if dt := now.Sub(s.prevTime).Seconds(); dt > 0 {
				uploadRate = float64(delta) / dt
			}
		}

		updates = append(updates, update{
			ih:       s.ih,
			entry:    s.entry,
			curBytes: cur,
			rate:     uploadRate,
			numPeers: st.TotalPeers,
		})

		if cfg.MaxSeedRatio > 0 {
			if meta, ok := e.diskCache.Get(s.ih); ok && meta.FileLength > 0 {
				ratio := float64(total) / float64(meta.FileLength)
				if ratio >= cfg.MaxSeedRatio {
					needReconcile = true
				}
			}
		}
	}

	e.mu.Lock()
	var totalRate float64
	for _, u := range updates {
		if cur, ok := e.seeds[u.ih]; ok && cur == u.entry {
			cur.lastTorrentBytes = u.curBytes
			cur.lastSampleTime = now
			cur.uploadRate = u.rate
			cur.numPeers = u.numPeers
		}
	}
	for _, entry := range e.seeds {
		if entry.state == "seeding" {
			totalRate += entry.uploadRate
		}
	}
	e.totalUploadRate = totalRate
	e.mu.Unlock()

	if needReconcile {
		e.reconcileSeeds()
	}
}

func (e *Engine) reconcileSeedsAsync() {
	if e.diskCache == nil {
		return
	}
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.seedWG.Add(1)
	e.mu.Unlock()

	go func() {
		defer e.seedWG.Done()
		e.reconcileSeeds()
	}()
}

func (e *Engine) hasStartupSeedWork() bool {
	if e.diskCache == nil {
		return false
	}
	e.mu.Lock()
	enabled := e.seedCfg.Enabled
	e.mu.Unlock()
	if enabled {
		return true
	}
	for _, meta := range e.diskCache.List() {
		if meta.Complete() && !meta.SeedPaused && meta.SeedForced {
			return true
		}
	}
	return false
}

func (e *Engine) reconcileSeeds() {
	if e.diskCache == nil {
		return
	}
	e.seedReconcileMu.Lock()
	defer e.seedReconcileMu.Unlock()

	leeching := e.isLeeching()

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	cfg := e.seedCfg
	var (
		activeIH      string
		activeTorrent *torrent.Torrent
	)
	if e.active != nil && e.active.localPath == "" && e.active.torrent != nil {
		activeIH = normalizeInfoHash(e.active.infoHash)
		activeTorrent = e.active.torrent
	}
	existing := make(map[string]*seedEntry, len(e.seeds))
	for ih, entry := range e.seeds {
		existing[ih] = entry
	}
	e.mu.Unlock()

	items := e.diskCache.List()
	eligible := make([]CacheMeta, 0, len(items))
	eligibleByIH := make(map[string]CacheMeta, len(items))
	for _, meta := range items {
		ih := normalizeInfoHash(meta.InfoHash)
		if ih == "" {
			continue
		}
		meta.InfoHash = ih
		if isEligibleForSeed(meta, cfg) {
			eligible = append(eligible, meta)
			eligibleByIH[ih] = meta
		}
	}
	sortSeedCandidates(eligible)

	desiredState := make(map[string]string, len(eligible))
	activeCount := 0
	for _, meta := range eligible {
		if leeching {
			desiredState[meta.InfoHash] = "paused_leech"
		} else if activeCount < cfg.MaxActiveSeeds {
			desiredState[meta.InfoHash] = "seeding"
			activeCount++
		} else {
			desiredState[meta.InfoHash] = "queued"
		}
	}

	// Collect handles to stop/drop outside e.mu.
	type handleAction struct {
		ih          string
		t           *torrent.Torrent
		activeOwned bool
		total       int64
		drop        bool
	}
	var toStop []handleAction
	var toStart []CacheMeta
	nextEntries := make(map[string]*seedEntry, len(eligible))
	now := time.Now()

	for ih, entry := range existing {
		want, ok := desiredState[ih]
		if !ok {
			if entry.torrent != nil {
				toStop = append(toStop, handleAction{
					ih:          ih,
					t:           entry.torrent,
					activeOwned: entry.activeOwned,
					total:       entryTotalUploaded(entry),
					drop:        !entry.activeOwned,
				})
			}
			continue
		}
		if want != "seeding" {
			if entry.torrent != nil {
				toStop = append(toStop, handleAction{
					ih:          ih,
					t:           entry.torrent,
					activeOwned: entry.activeOwned,
					total:       entryTotalUploaded(entry),
					drop:        !entry.activeOwned,
				})
			}
			nextEntries[ih] = &seedEntry{
				infoHash:     ih,
				activeOwned:  entry.activeOwned,
				state:        want,
				baseUploaded: max(entryTotalUploaded(entry), eligibleByIH[ih].UploadedBytes),
			}
			continue
		}
		// Want seeding.
		if entry.torrent != nil {
			nextEntries[ih] = &seedEntry{
				infoHash:         ih,
				torrent:          entry.torrent,
				activeOwned:      entry.activeOwned,
				state:            "seeding",
				baseUploaded:     entry.baseUploaded,
				lastTorrentBytes: entry.lastTorrentBytes,
				lastSampleTime:   entry.lastSampleTime,
				uploadRate:       entry.uploadRate,
				numPeers:         entry.numPeers,
			}
		} else {
			toStart = append(toStart, eligibleByIH[ih])
		}
	}

	for _, meta := range eligible {
		ih := meta.InfoHash
		if _, alreadyHandled := nextEntries[ih]; alreadyHandled {
			continue
		}
		if _, inExisting := existing[ih]; inExisting {
			continue
		}
		want := desiredState[ih]
		if want == "seeding" {
			toStart = append(toStart, meta)
		} else {
			nextEntries[ih] = &seedEntry{
				infoHash:     ih,
				activeOwned:  activeIH != "" && ih == activeIH,
				state:        want,
				baseUploaded: meta.UploadedBytes,
			}
		}
	}

	// Execute stops/drops outside e.mu.
	for _, act := range toStop {
		if act.total > 0 {
			e.diskCache.SetUploadedBytes(act.ih, act.total)
		}
		if act.t != nil {
			act.t.DisallowDataUpload()
			if act.drop {
				act.t.Drop()
			}
		}
	}

	// If active session is finished (not leeching) but not eligible to seed,
	// ensure it does not upload altruistically.
	if !leeching && activeTorrent != nil && activeIH != "" {
		if desiredState[activeIH] != "seeding" {
			activeTorrent.DisallowDataUpload()
		}
	}

	// Ensure kept seeding handles allow upload.
	for _, entry := range nextEntries {
		if entry.state == "seeding" && entry.torrent != nil {
			entry.torrent.AllowDataUpload()
		}
	}

	// Start new seed torrents outside e.mu.
	var newlyStarted []*seedEntry
	for _, meta := range toStart {
		ih := meta.InfoHash
		if activeIH != "" && ih == activeIH && activeTorrent != nil {
			activeTorrent.AllowDataUpload()
			st := activeTorrent.Stats()
			cur := st.BytesWrittenData.Int64()
			if cur < 0 {
				cur = 0
			}
			entry := &seedEntry{
				infoHash:         ih,
				torrent:          activeTorrent,
				activeOwned:      true,
				state:            "seeding",
				baseUploaded:     meta.UploadedBytes,
				lastTorrentBytes: cur,
				lastSampleTime:   now,
				numPeers:         st.TotalPeers,
			}
			nextEntries[ih] = entry
			continue
		}
		t, err := e.startSeedTorrent(meta)
		if err != nil {
			continue
		}
		st := t.Stats()
		cur := st.BytesWrittenData.Int64()
		if cur < 0 {
			cur = 0
		}
		entry := &seedEntry{
			infoHash:         ih,
			torrent:          t,
			state:            "seeding",
			baseUploaded:     meta.UploadedBytes,
			lastTorrentBytes: cur,
			lastSampleTime:   now,
			numPeers:         st.TotalPeers,
		}
		nextEntries[ih] = entry
		newlyStarted = append(newlyStarted, entry)
	}

	// Commit updated map under e.mu.
	var dropLate []*torrent.Torrent
	e.mu.Lock()
	if e.closed {
		for _, entry := range newlyStarted {
			if !entry.activeOwned && entry.torrent != nil {
				dropLate = append(dropLate, entry.torrent)
			}
		}
		e.mu.Unlock()
		for _, t := range dropLate {
			t.DisallowDataUpload()
			t.Drop()
		}
		return
	}
	var totalRate float64
	for _, entry := range nextEntries {
		if entry.state == "seeding" {
			totalRate += entry.uploadRate
		}
	}
	e.seeds = nextEntries
	e.pausedForLeech = leeching
	e.totalUploadRate = totalRate
	e.mu.Unlock()
}

func (e *Engine) startSeedTorrent(meta CacheMeta) (*torrent.Torrent, error) {
	ih := normalizeInfoHash(meta.InfoHash)
	if !isSafeInfoHash(ih) || len(ih) != 40 {
		return nil, fmt.Errorf("invalid v1 info hash %q", ih)
	}
	hash := metainfo.NewHashFromHex(ih)
	infoBytes := e.diskCache.LoadInfoBytes(ih)
	magnetURI := strings.TrimSpace(meta.MagnetURI)

	var spec *torrent.TorrentSpec
	if len(infoBytes) > 0 {
		spec = &torrent.TorrentSpec{
			AddTorrentOpts: torrent.AddTorrentOpts{
				InfoHash:                 hash,
				InfoBytes:                infoBytes,
				DisableInitialPieceCheck: true,
				DisallowDataDownload:     true,
			},
		}
		if magnetURI != "" {
			if parsed, err := torrent.TorrentSpecFromMagnetUri(magnetURI); err == nil {
				spec.Trackers = parsed.Trackers
				spec.DisplayName = parsed.DisplayName
				spec.DhtNodes = parsed.DhtNodes
				spec.Sources = parsed.Sources
			}
		}
	} else if magnetURI != "" {
		parsed, err := torrent.TorrentSpecFromMagnetUri(magnetURI)
		if err != nil {
			return nil, fmt.Errorf("parse magnet for seed %s: %w", ih, err)
		}
		parsed.DisableInitialPieceCheck = true
		parsed.DisallowDataDownload = true
		spec = parsed
	} else {
		return nil, fmt.Errorf("no info bytes or magnet URI for seed %s", ih)
	}

	if len(spec.Trackers) < 3 {
		spec.Trackers = append(spec.Trackers, publicTrackers...)
	}

	t, _, err := e.client.AddTorrentSpec(spec)
	if err != nil {
		diag.Warn("seeder", "start failed", "hash", ih, "err", err)
		return nil, fmt.Errorf("add seed torrent %s: %w", ih, err)
	}
	t.AllowDataUpload()
	diag.Info("seeder", "started", "hash", ih, "title", meta.Title)
	return t, nil
}

func (e *Engine) stopSeedForEviction(infoHash string) {
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return
	}
	e.mu.Lock()
	entry := e.seeds[ih]
	if entry != nil {
		delete(e.seeds, ih)
		var totalRate float64
		for _, other := range e.seeds {
			if other.state == "seeding" {
				totalRate += other.uploadRate
			}
		}
		e.totalUploadRate = totalRate
	}
	e.mu.Unlock()

	if entry == nil {
		return
	}
	if e.diskCache != nil {
		if total := entryTotalUploaded(entry); total > 0 {
			e.diskCache.SetUploadedBytes(ih, total)
		}
	}
	if entry.torrent != nil && !entry.activeOwned {
		entry.torrent.DisallowDataUpload()
		entry.torrent.Drop()
	}
	diag.Info("seeder", "stopped for eviction", "hash", ih)
}

func (e *Engine) detachActiveSeed(infoHash string) {
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return
	}
	e.mu.Lock()
	entry := e.seeds[ih]
	if entry != nil && entry.activeOwned {
		delete(e.seeds, ih)
	} else {
		entry = nil
	}
	e.mu.Unlock()

	if entry != nil && e.diskCache != nil {
		if total := entryTotalUploaded(entry); total > 0 {
			e.diskCache.SetUploadedBytes(ih, total)
		}
	}
}

func (e *Engine) flushAndStopAllSeeds() {
	e.mu.Lock()
	entries := make([]*seedEntry, 0, len(e.seeds))
	for ih, entry := range e.seeds {
		entries = append(entries, entry)
		delete(e.seeds, ih)
	}
	e.totalUploadRate = 0
	e.mu.Unlock()

	for _, entry := range entries {
		if e.diskCache != nil {
			if total := entryTotalUploaded(entry); total > 0 {
				e.diskCache.SetUploadedBytes(entry.infoHash, total)
			}
		}
		if entry.torrent != nil && !entry.activeOwned {
			entry.torrent.DisallowDataUpload()
			entry.torrent.Drop()
		}
	}
}

func (e *Engine) activeSeedSet() map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.seeds) == 0 {
		return nil
	}
	out := make(map[string]bool, len(e.seeds))
	for ih, entry := range e.seeds {
		if entry.state == "seeding" {
			out[ih] = true
		}
	}
	return out
}

func (e *Engine) enforceCacheCap(excludeIH string) {
	if e.diskCache == nil {
		return
	}
	evict := e.diskCache.PlanCapEvictions(excludeIH, e.activeSeedSet())
	for _, ih := range evict {
		e.stopSeedForEviction(ih)
		_ = e.diskCache.Delete(ih)
	}
}
