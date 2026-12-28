package streamer

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/unedtamps/orbit-desktop/internal/diag"
)

const (
	downloadPollInterval    = 1 * time.Second
	maxActiveDownloads      = 2
	downloadMetadataTimeout = 60 * time.Second
)

// DownloadStatus is a snapshot of a background permanent download.
type DownloadStatus struct {
	InfoHash        string  `json:"infoHash"`
	Title           string  `json:"title"`
	Kind            string  `json:"kind"`
	MediaID         int     `json:"mediaId"`
	PosterPath      string  `json:"posterPath"`
	Quality         string  `json:"quality"`
	State           string  `json:"state"` // "queued", "metadata", "downloading", "completed", "failed"
	DownloadedBytes int64   `json:"downloadedBytes"`
	FileLength      int64   `json:"fileLength"`
	DownloadRate    float64 `json:"downloadRate"`
	Percent         float64 `json:"percent"`
	Error           string  `json:"error,omitempty"`
}

// downloadEntry tracks a single background permanent download. Immutable
// identity fields are set before the entry is published; mutable progress
// fields are guarded by mu.
type downloadEntry struct {
	ih         string
	title      string
	kind       string
	mediaID    int
	posterPath string
	quality    string

	magnetURI string
	meta      CacheMeta
	queuedAt  time.Time

	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	doneOnce sync.Once

	mu              sync.Mutex
	state           string
	downloadedBytes int64
	fileLength      int64
	downloadRate    float64
	percent         float64
	err             string
}

func (d *downloadEntry) status() DownloadStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	return DownloadStatus{
		InfoHash:        d.ih,
		Title:           d.title,
		Kind:            d.kind,
		MediaID:         d.mediaID,
		PosterPath:      d.posterPath,
		Quality:         d.quality,
		State:           d.state,
		DownloadedBytes: d.downloadedBytes,
		FileLength:      d.fileLength,
		DownloadRate:    d.downloadRate,
		Percent:         d.percent,
		Error:           d.err,
	}
}

func (d *downloadEntry) closeDone() {
	d.doneOnce.Do(func() {
		if d.done != nil {
			close(d.done)
		}
	})
}

func (d *downloadEntry) setFailed(msg string) {
	d.mu.Lock()
	d.state = "failed"
	d.err = msg
	d.downloadRate = 0
	d.mu.Unlock()
}

func (d *downloadEntry) titleText() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.title
}

// StartDownload begins downloading a movie in the background and pins it in
// the disk cache so it is kept permanently (exempt from LRU eviction and
// ClearCache). If the infohash is already downloading, returns its infoHash.
// If it is already complete in the cache, ensures it is pinned and returns its
// infoHash without touching the active streaming session.
func (e *Engine) StartDownload(magnetURI string, meta CacheMeta) (string, error) {
	magnetURI = strings.TrimSpace(magnetURI)
	if magnetURI == "" {
		return "", errors.New("magnet URI is required")
	}

	e.mu.Lock()
	closed := e.closed
	dc := e.diskCache
	e.mu.Unlock()
	if closed {
		return "", errors.New("streamer engine is closed")
	}
	if dc == nil {
		return "", errors.New("disk cache is disabled")
	}

	spec, err := torrent.TorrentSpecFromMagnetUri(magnetURI)
	if err != nil {
		return "", fmt.Errorf("parse magnet: %w", err)
	}
	ih := normalizeInfoHash(spec.InfoHash.HexString())
	if ih == "" || !isSafeInfoHash(ih) {
		return "", errors.New("invalid magnet info hash")
	}

	meta.InfoHash = ih
	meta.MagnetURI = magnetURI
	meta.Pinned = true
	if meta.Kind == "" {
		meta.Kind = "movie"
	}
	meta.LastWatchedAt = time.Now()
	if meta.Title == "" && spec.DisplayName != "" {
		meta.Title = spec.DisplayName
	}

	// Deduplicate against an active in-memory download. A previously failed
	// download is discarded and replaced by the new attempt.
	for {
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return "", errors.New("streamer engine is closed")
		}
		cur := e.downloads[ih]
		if cur == nil {
			e.mu.Unlock()
			break
		}
		if cur.status().State != "failed" {
			e.mu.Unlock()
			return ih, nil
		}
		e.mu.Unlock()

		cur.cancel()
		<-cur.done

		e.mu.Lock()
		if e.downloads[ih] == cur {
			delete(e.downloads, ih)
		}
		e.mu.Unlock()
	}

	// Already complete on disk: pin it and do not re-download.
	if existing, ok := dc.Get(ih); ok && existing.Complete() {
		_ = dc.SetPinned(ih, true)
		return ih, nil
	}

	e.mu.Lock()
	canStart := !e.closed && e.activeDownloadCountLocked() < maxActiveDownloads
	e.mu.Unlock()

	var t *torrent.Torrent
	if canStart {
		t, err = e.client.AddMagnet(magnetURI)
		if err != nil {
			return "", fmt.Errorf("add magnet: %w", err)
		}
		if magnetTrackerCount(magnetURI) < 3 {
			t.AddTrackers(publicTrackers)
		}
		if infoBytes := dc.LoadInfoBytes(ih); len(infoBytes) > 0 {
			_ = t.SetInfoBytes(infoBytes)
		}
	}

	dc.UpsertMeta(meta)

	ctx, cancel := context.WithCancel(context.Background())
	entry := &downloadEntry{
		ih:         ih,
		title:      meta.Title,
		kind:       meta.Kind,
		mediaID:    meta.MediaID,
		posterPath: meta.PosterPath,
		quality:    meta.Quality,
		magnetURI:  magnetURI,
		meta:       meta,
		ctx:        ctx,
		cancel:     cancel,
		done:       make(chan struct{}),
		state:      "metadata",
	}

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		cancel()
		if t != nil {
			e.dropDownloadTorrent(ih, t)
		}
		return "", errors.New("streamer engine is closed")
	}
	if cur := e.downloads[ih]; cur != nil && cur.status().State != "failed" {
		e.mu.Unlock()
		cancel()
		if t != nil {
			e.dropDownloadTorrent(ih, t)
		}
		return ih, nil
	}
	if e.downloads == nil {
		e.downloads = make(map[string]*downloadEntry)
	}
	if t == nil || e.activeDownloadCountLocked() >= maxActiveDownloads {
		entry.mu.Lock()
		entry.state = "queued"
		entry.queuedAt = time.Now()
		entry.mu.Unlock()
		e.downloads[ih] = entry
		e.mu.Unlock()
		if t != nil {
			e.dropDownloadTorrent(ih, t)
		}
		diag.Info("download", "queued", "hash", ih)
		return ih, nil
	}
	e.downloads[ih] = entry
	e.dlWG.Add(1)
	e.mu.Unlock()

	go e.runDownload(entry, t, meta)
	return ih, nil
}

// activeDownloadCountLocked counts downloads currently holding an active slot.
// Caller must hold e.mu.
func (e *Engine) activeDownloadCountLocked() int {
	n := 0
	for _, dl := range e.downloads {
		switch dl.status().State {
		case "metadata", "downloading":
			n++
		}
	}
	return n
}

// promoteQueuedDownloads starts the oldest queued downloads while active
// slots are available. Safe to call from any goroutine and when no queued
// downloads exist.
func (e *Engine) promoteQueuedDownloads() {
	for {
		e.mu.Lock()
		if e.closed || e.activeDownloadCountLocked() >= maxActiveDownloads {
			e.mu.Unlock()
			return
		}
		var next *downloadEntry
		for _, dl := range e.downloads {
			if dl.status().State != "queued" {
				continue
			}
			if next == nil || dl.queuedAt.Before(next.queuedAt) {
				next = dl
			}
		}
		if next == nil {
			e.mu.Unlock()
			return
		}
		t, err := e.client.AddMagnet(next.magnetURI)
		if err != nil {
			e.mu.Unlock()
			next.setFailed(fmt.Sprintf("add magnet: %v", err))
			diag.Warn("download", "queued add magnet failed", "hash", next.ih, "err", err)
			continue
		}
		if magnetTrackerCount(next.magnetURI) < 3 {
			t.AddTrackers(publicTrackers)
		}
		if dc := e.diskCache; dc != nil {
			if infoBytes := dc.LoadInfoBytes(next.ih); len(infoBytes) > 0 {
				_ = t.SetInfoBytes(infoBytes)
			}
		}
		next.mu.Lock()
		next.state = "metadata"
		next.mu.Unlock()
		e.dlWG.Add(1)
		meta := next.meta
		e.mu.Unlock()
		diag.Info("download", "promoted from queue", "hash", next.ih)
		go e.runDownload(next, t, meta)
	}
}

// CancelDownload stops a background download if present and removes it from
// the active list immediately without waiting for the worker to exit. The
// worker drops its torrent handle asynchronously on exit; Close still waits
// for all workers via dlWG. The item stays pinned and partially downloaded on
// disk so it can be resumed later. Returns nil when no matching download exists.
func (e *Engine) CancelDownload(infoHash string) error {
	ih := normalizeInfoHash(infoHash)
	if ih == "" {
		return nil
	}

	e.mu.Lock()
	entry := e.downloads[ih]
	if entry == nil {
		e.mu.Unlock()
		return nil
	}
	queued := entry.status().State == "queued"
	delete(e.downloads, ih)
	e.mu.Unlock()

	entry.cancel()
	if queued {
		entry.closeDone()
	}
	diag.Info("download", "cancelled", "hash", ih)
	e.promoteQueuedDownloads()
	return nil
}

// ActiveDownloads returns a snapshot of all tracked background downloads
// (metadata, downloading, and failed), sorted by title then infohash.
func (e *Engine) ActiveDownloads() []DownloadStatus {
	e.mu.Lock()
	out := make([]DownloadStatus, 0, len(e.downloads))
	for _, dl := range e.downloads {
		out = append(out, dl.status())
	}
	e.mu.Unlock()

	sort.SliceStable(out, func(i, j int) bool {
		ti := strings.ToLower(out[i].Title)
		tj := strings.ToLower(out[j].Title)
		if ti != tj {
			return ti < tj
		}
		return out[i].InfoHash < out[j].InfoHash
	})
	return out
}

// DownloadForMedia locates a background or cached permanent download for the
// given media item. Active in-memory downloads take precedence over cache
// entries, and active states are preferred over failed ones.
func (e *Engine) DownloadForMedia(kind string, mediaID int) (DownloadStatus, bool) {
	if mediaID <= 0 {
		return DownloadStatus{}, false
	}
	kind = strings.ToLower(strings.TrimSpace(kind))

	e.mu.Lock()
	var (
		best      DownloadStatus
		bestFound bool
	)
	for _, dl := range e.downloads {
		if dl.mediaID != mediaID {
			continue
		}
		dlKind := dl.kind
		if dlKind == "" {
			dlKind = "movie"
		}
		if kind != "" && dlKind != kind {
			continue
		}
		st := dl.status()
		if !bestFound || (best.State == "failed" && st.State != "failed") {
			best = st
			bestFound = true
		}
	}
	e.mu.Unlock()
	if bestFound {
		return best, true
	}

	dc := e.diskCache
	if dc == nil {
		return DownloadStatus{}, false
	}

	it, found := dc.FindPinnedByMedia(kind, mediaID)
	if !found {
		return DownloadStatus{}, false
	}
	itKind := cacheItemKind(it)
	st := DownloadStatus{
		InfoHash:   normalizeInfoHash(it.InfoHash),
		Title:      it.Title,
		Kind:       itKind,
		MediaID:    it.MediaID,
		PosterPath: it.PosterPath,
		Quality:    it.Quality,
	}
	if it.Complete() {
		st.State = "completed"
		st.DownloadedBytes = it.FileLength
		st.FileLength = it.FileLength
		st.Percent = 100
		return st, true
	}
	st.State = "paused"
	st.DownloadedBytes = it.BytesCompleted
	st.FileLength = it.FileLength
	st.Percent = it.Percent()
	return st, true
}

func cacheItemKind(it CacheMeta) string {
	if k := strings.ToLower(strings.TrimSpace(it.Kind)); k != "" {
		return k
	}
	if it.Season == 0 && it.Episode == 0 {
		return "movie"
	}
	return "episode"
}

func (e *Engine) removeDownloadEntry(entry *downloadEntry) {
	e.mu.Lock()
	if cur := e.downloads[entry.ih]; cur == entry {
		delete(e.downloads, entry.ih)
	}
	e.mu.Unlock()
}

// dropDownloadTorrent releases anacrolix's torrent handle only when the
// infohash is not the active stream, not tracked as a seeding handle, and not
// owned by another live download entry.
func (e *Engine) dropDownloadTorrent(ih string, t *torrent.Torrent) {
	if t == nil {
		return
	}
	if e.activeInfoHash() == ih {
		return
	}
	e.mu.Lock()
	se, ok := e.seeds[ih]
	seeding := ok && se != nil && se.torrent != nil
	cur := e.downloads[ih]
	activeDownload := false
	if cur != nil {
		st := cur.status().State
		activeDownload = st != "failed" && st != "queued"
	}
	e.mu.Unlock()
	if seeding || activeDownload {
		return
	}
	t.Drop()
}

func (e *Engine) runDownload(entry *downloadEntry, t *torrent.Torrent, meta CacheMeta) {
	defer func() {
		e.dlWG.Done()
		entry.closeDone()
		e.promoteQueuedDownloads()
	}()

	ih := entry.ih
	dc := e.diskCache
	if dc == nil {
		entry.setFailed("disk cache is disabled")
		e.removeDownloadEntry(entry)
		return
	}

	metaTimer := time.NewTimer(downloadMetadataTimeout)
	defer metaTimer.Stop()
	select {
	case <-entry.ctx.Done():
		e.finishCancelledDownload(entry, t)
		return
	case <-t.GotInfo():
	case <-metaTimer.C:
		entry.setFailed("no peers found")
		e.dropDownloadTorrent(ih, t)
		diag.Warn("download", "metadata timeout", "hash", ih, "timeout", downloadMetadataTimeout)
		e.promoteQueuedDownloads()
		return
	}

	if entry.ctx.Err() != nil {
		e.finishCancelledDownload(entry, t)
		return
	}

	tFiles := t.Files()
	infos := buildFileInfos(tFiles)
	bestIdx := selectBestFile(infos)
	if bestIdx < 0 || bestIdx >= len(tFiles) {
		entry.setFailed("no downloadable video file in torrent")
		e.dropDownloadTorrent(ih, t)
		diag.Warn("download", "no video file", "hash", ih)
		return
	}

	if infoBytes := t.Metainfo().InfoBytes; len(infoBytes) > 0 {
		dc.SaveInfoBytes(ih, infoBytes)
	}

	f := tFiles[bestIdx]
	fi := infos[bestIdx]
	fileLength := fi.Length

	if meta.Title == "" {
		if info := t.Info(); info != nil && info.Name != "" {
			meta.Title = info.Name
		} else {
			meta.Title = fi.Name
		}
	}
	meta.InfoHash = ih
	meta.FileName = fi.Name
	meta.FileRelPath = fi.Path
	meta.FileIndex = bestIdx
	meta.FileLength = fileLength
	meta.Pinned = true
	dc.UpsertMeta(meta)

	entry.mu.Lock()
	if meta.Title != "" {
		entry.title = meta.Title
	}
	entry.state = "downloading"
	entry.fileLength = fileLength
	entry.mu.Unlock()

	f.Download()
	diag.Info("download", "started", "hash", ih, "title", meta.Title, "file", fi.Name, "size", fileLength)

	var (
		lastTime  time.Time
		lastBytes int64
		rate      float64
	)
	ticker := time.NewTicker(downloadPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-entry.ctx.Done():
			e.finishCancelledDownload(entry, t)
			return
		case now := <-ticker.C:
			completed := f.BytesCompleted()
			length := f.Length()
			if length <= 0 {
				length = fileLength
			}
			if lastTime.IsZero() {
				lastTime = now
				lastBytes = completed
			} else if dt := now.Sub(lastTime).Seconds(); dt > 0 {
				delta := completed - lastBytes
				if delta < 0 {
					delta = 0
				}
				if delta > 0 {
					inst := float64(delta) / dt
					if rate == 0 {
						rate = inst
					} else {
						rate = rateSmoothingAlpha*inst + (1-rateSmoothingAlpha)*rate
					}
				} else {
					rate = (1 - rateSmoothingAlpha) * rate
					if rate < 1 {
						rate = 0
					}
				}
				lastTime = now
				lastBytes = completed
			}

			pct := 0.0
			if length > 0 {
				pct = float64(completed) * 100.0 / float64(length)
				if pct > 100 {
					pct = 100
				}
			}

			entry.mu.Lock()
			entry.state = "downloading"
			entry.downloadedBytes = completed
			entry.fileLength = length
			entry.downloadRate = rate
			entry.percent = pct
			entry.mu.Unlock()

			dc.UpdateProgress(ih, completed)

			if length > 0 && completed >= length {
				dc.UpsertMeta(CacheMeta{
					InfoHash:       ih,
					FileLength:     length,
					FileIndex:      bestIdx,
					BytesCompleted: completed,
					DiskBytes:      completed,
					Pinned:         true,
				})
				entry.mu.Lock()
				entry.state = "completed"
				entry.downloadedBytes = length
				entry.fileLength = length
				entry.downloadRate = 0
				entry.percent = 100
				entry.mu.Unlock()

				if err := dc.Flush(); err != nil {
					diag.Warn("download", "flush failed", "hash", ih, "err", err)
				}
				e.removeDownloadEntry(entry)
				e.dropDownloadTorrent(ih, t)
				e.reconcileSeedsAsync()
				diag.Info("download", "completed", "hash", ih, "title", entry.titleText(), "size", length)
				return
			}
		}
	}
}

func (e *Engine) finishCancelledDownload(entry *downloadEntry, t *torrent.Torrent) {
	e.removeDownloadEntry(entry)
	e.dropDownloadTorrent(entry.ih, t)
}
