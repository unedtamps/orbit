package streamer

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent/metainfo"
)

func downloadTestHash(b byte) string {
	var ih metainfo.Hash
	for i := range ih {
		ih[i] = b
	}
	return ih.HexString()
}

func downloadTestMagnet(ih, name string) string {
	return fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=%s", ih, name)
}

func newDownloadTestEngine(t *testing.T) *Engine {
	t.Helper()
	eng, err := New(Options{
		CacheDir:      t.TempDir(),
		CacheMaxBytes: 100 << 20,
	})
	if err != nil {
		t.Fatalf("New engine: %v", err)
	}
	t.Cleanup(func() {
		if err := eng.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return eng
}

func TestStartDownloadRequiresDiskCacheAndMagnet(t *testing.T) {
	ramEng, err := New(Options{RingBufferBytes: 4 << 20, CacheMaxBytes: 0})
	if err != nil {
		t.Fatalf("New RAM engine: %v", err)
	}
	defer ramEng.Close()

	ih := downloadTestHash(0x71)
	if _, err := ramEng.StartDownload(downloadTestMagnet(ih, "NoCache"), CacheMeta{Title: "NoCache", MediaID: 1}); err == nil {
		t.Fatal("expected error when disk cache is disabled")
	} else if !strings.Contains(err.Error(), "disk cache is disabled") {
		t.Fatalf("expected disk cache disabled error, got %v", err)
	}

	eng := newDownloadTestEngine(t)
	if _, err := eng.StartDownload("   ", CacheMeta{Title: "Empty"}); err == nil {
		t.Fatal("expected error for empty magnet URI")
	}

	// Closed engine must reject new downloads.
	if err := eng.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := eng.StartDownload(downloadTestMagnet(ih, "Closed"), CacheMeta{Title: "Closed"}); err == nil {
		t.Fatal("expected error when engine is closed")
	}
}

func TestStartDownloadForcesPinnedAndDeduplicates(t *testing.T) {
	eng := newDownloadTestEngine(t)

	ih := downloadTestHash(0x31)
	magnet := downloadTestMagnet(ih, "Test+Movie")

	gotIH, err := eng.StartDownload(magnet, CacheMeta{
		Title:      "Test Movie",
		MediaID:    7,
		PosterPath: "/poster.jpg",
		Quality:    "1080p",
	})
	if err != nil {
		t.Fatalf("StartDownload: %v", err)
	}
	if gotIH != ih {
		t.Fatalf("info hash = %q, want %q", gotIH, ih)
	}

	meta, ok := eng.diskCache.Get(ih)
	if !ok {
		t.Fatal("expected cache metadata entry for started download")
	}
	if !meta.Pinned {
		t.Fatal("expected download metadata to be forced Pinned=true")
	}
	if meta.Kind != "movie" {
		t.Fatalf("kind = %q, want movie", meta.Kind)
	}
	if meta.MediaID != 7 {
		t.Fatalf("mediaID = %d, want 7", meta.MediaID)
	}
	if meta.LastWatchedAt.IsZero() {
		t.Fatal("expected LastWatchedAt to be set")
	}

	// Starting the same active download again reuses the existing entry.
	got2, err := eng.StartDownload(magnet, CacheMeta{Title: "Test Movie", MediaID: 7})
	if err != nil {
		t.Fatalf("second StartDownload: %v", err)
	}
	if got2 != ih {
		t.Fatalf("second info hash = %q, want %q", got2, ih)
	}
	if n := len(eng.ActiveDownloads()); n != 1 {
		t.Fatalf("active downloads = %d, want 1", n)
	}

	// A completed cache item is pinned and returned without starting a download.
	doneIH := downloadTestHash(0x32)
	eng.diskCache.UpsertMeta(CacheMeta{
		InfoHash:       doneIH,
		Title:          "Already Done",
		FileLength:     4096,
		BytesCompleted: 4096,
		DiskBytes:      4096,
		Pinned:         false,
	})
	doneMagnet := downloadTestMagnet(doneIH, "Already+Done")
	gotDone, err := eng.StartDownload(doneMagnet, CacheMeta{Title: "Already Done"})
	if err != nil {
		t.Fatalf("StartDownload completed item: %v", err)
	}
	if gotDone != doneIH {
		t.Fatalf("completed info hash = %q, want %q", gotDone, doneIH)
	}
	doneMeta, ok := eng.diskCache.Get(doneIH)
	if !ok || !doneMeta.Pinned {
		t.Fatalf("expected completed cache item to be pinned, got ok=%v meta=%+v", ok, doneMeta)
	}
	if n := len(eng.ActiveDownloads()); n != 1 {
		t.Fatalf("completed item should not add active download, got %d", n)
	}

	// Re-starting the completed item is deduplicated and still not active.
	gotDone2, err := eng.StartDownload(doneMagnet, CacheMeta{Title: "Already Done"})
	if err != nil || gotDone2 != doneIH {
		t.Fatalf("second completed StartDownload = (%q, %v), want (%q, nil)", gotDone2, err, doneIH)
	}
	if n := len(eng.ActiveDownloads()); n != 1 {
		t.Fatalf("active downloads after completed dedup = %d, want 1", n)
	}
}

func TestDownloadForMediaActiveAndCached(t *testing.T) {
	eng := newDownloadTestEngine(t)

	if _, ok := eng.DownloadForMedia("movie", 0); ok {
		t.Fatal("expected false for mediaID <= 0")
	}

	// Active download.
	activeIH := downloadTestHash(0x41)
	if _, err := eng.StartDownload(downloadTestMagnet(activeIH, "Active+Movie"), CacheMeta{
		Title:      "Active Movie",
		MediaID:    42,
		PosterPath: "/active.jpg",
		Quality:    "720p",
	}); err != nil {
		t.Fatalf("StartDownload active: %v", err)
	}

	st, ok := eng.DownloadForMedia("movie", 42)
	if !ok {
		t.Fatal("expected DownloadForMedia to find active download")
	}
	if st.InfoHash != activeIH || st.Title != "Active Movie" || st.Kind != "movie" ||
		st.MediaID != 42 || st.PosterPath != "/active.jpg" || st.Quality != "720p" {
		t.Fatalf("unexpected active download status: %+v", st)
	}
	if st.State != "metadata" && st.State != "downloading" {
		t.Fatalf("active download state = %q", st.State)
	}
	if _, ok := eng.DownloadForMedia("episode", 42); ok {
		t.Fatal("expected kind mismatch to not match active movie download")
	}
	if _, ok := eng.DownloadForMedia("", 42); !ok {
		t.Fatal("expected empty kind to match active download")
	}

	// Completed pinned cache item.
	doneIH := downloadTestHash(0x42)
	eng.diskCache.UpsertMeta(CacheMeta{
		InfoHash:       doneIH,
		Title:          "Cached Movie",
		Kind:           "movie",
		MediaID:        99,
		PosterPath:     "/cached.jpg",
		Quality:        "2160p",
		FileLength:     2000,
		BytesCompleted: 2000,
		DiskBytes:      2000,
		Pinned:         true,
	})
	st, ok = eng.DownloadForMedia("movie", 99)
	if !ok {
		t.Fatal("expected DownloadForMedia to find completed pinned item")
	}
	if st.State != "completed" || st.Percent != 100 || st.DownloadedBytes != 2000 || st.FileLength != 2000 {
		t.Fatalf("unexpected completed status: %+v", st)
	}
	if st.Title != "Cached Movie" || st.InfoHash != doneIH {
		t.Fatalf("unexpected completed status identity: %+v", st)
	}

	// Unpinned cache items must not be reported.
	unpinnedIH := downloadTestHash(0x43)
	eng.diskCache.UpsertMeta(CacheMeta{
		InfoHash:       unpinnedIH,
		Title:          "Unpinned Movie",
		Kind:           "movie",
		MediaID:        100,
		FileLength:     2000,
		BytesCompleted: 2000,
		DiskBytes:      2000,
		Pinned:         false,
	})
	if _, ok := eng.DownloadForMedia("movie", 100); ok {
		t.Fatal("expected unpinned cache item to be ignored")
	}

	// Incomplete pinned cache item reports paused with real progress.
	pausedIH := downloadTestHash(0x44)
	eng.diskCache.UpsertMeta(CacheMeta{
		InfoHash:       pausedIH,
		Title:          "Paused Movie",
		Kind:           "movie",
		MediaID:        101,
		FileLength:     2000,
		BytesCompleted: 500,
		DiskBytes:      500,
		Pinned:         true,
	})
	st, ok = eng.DownloadForMedia("movie", 101)
	if !ok {
		t.Fatal("expected DownloadForMedia to find paused pinned item")
	}
	if st.State != "paused" || st.Percent != 25 || st.DownloadedBytes != 500 || st.FileLength != 2000 {
		t.Fatalf("unexpected paused status: %+v", st)
	}
}

func TestCancelDownloadRemovesActiveDownload(t *testing.T) {
	eng := newDownloadTestEngine(t)

	ih := downloadTestHash(0x51)
	if _, err := eng.StartDownload(downloadTestMagnet(ih, "Cancel+Me"), CacheMeta{
		Title:   "Cancel Me",
		MediaID: 55,
	}); err != nil {
		t.Fatalf("StartDownload: %v", err)
	}
	if n := len(eng.ActiveDownloads()); n != 1 {
		t.Fatalf("active downloads = %d, want 1", n)
	}

	if err := eng.CancelDownload(ih); err != nil {
		t.Fatalf("CancelDownload: %v", err)
	}
	if n := len(eng.ActiveDownloads()); n != 0 {
		t.Fatalf("active downloads after cancel = %d, want 0", n)
	}
	// Idempotent / unknown hash returns nil.
	if err := eng.CancelDownload(ih); err != nil {
		t.Fatalf("second CancelDownload: %v", err)
	}
	if err := eng.CancelDownload(downloadTestHash(0x52)); err != nil {
		t.Fatalf("CancelDownload unknown: %v", err)
	}
	if err := eng.CancelDownload(""); err != nil {
		t.Fatalf("CancelDownload empty: %v", err)
	}

	// Cancellation leaves the pinned metadata entry behind.
	meta, ok := eng.diskCache.Get(ih)
	if !ok || !meta.Pinned {
		t.Fatalf("expected cancelled download to stay pinned in cache, ok=%v meta=%+v", ok, meta)
	}
}

func TestStartDownloadQueuesBeyondMaxActive(t *testing.T) {
	eng := newDownloadTestEngine(t)

	hashes := []string{
		downloadTestHash(0x81),
		downloadTestHash(0x82),
		downloadTestHash(0x83),
	}
	for i, ih := range hashes {
		if _, err := eng.StartDownload(downloadTestMagnet(ih, fmt.Sprintf("Queued+%d", i)), CacheMeta{
			Title:   fmt.Sprintf("Queued %d", i),
			MediaID: 80 + i,
		}); err != nil {
			t.Fatalf("StartDownload %d: %v", i, err)
		}
	}

	statusByHash := func() map[string]DownloadStatus {
		out := make(map[string]DownloadStatus)
		for _, st := range eng.ActiveDownloads() {
			out[st.InfoHash] = st
		}
		return out
	}

	statuses := statusByHash()
	if got := statuses[hashes[0]].State; got != "metadata" && got != "downloading" {
		t.Fatalf("download 0 state = %q, want active", got)
	}
	if got := statuses[hashes[1]].State; got != "metadata" && got != "downloading" {
		t.Fatalf("download 1 state = %q, want active", got)
	}
	if got := statuses[hashes[2]].State; got != "queued" {
		t.Fatalf("download 2 state = %q, want queued", got)
	}

	// Queued download metadata is persisted pinned even before it starts.
	meta, ok := eng.diskCache.Get(hashes[2])
	if !ok || !meta.Pinned {
		t.Fatalf("expected queued download metadata pinned in cache, ok=%v meta=%+v", ok, meta)
	}

	// Cancelling an active download frees a slot and promotes the queued one.
	if err := eng.CancelDownload(hashes[0]); err != nil {
		t.Fatalf("CancelDownload active: %v", err)
	}
	promoted := statusByHash()[hashes[2]]
	if promoted.State != "metadata" && promoted.State != "downloading" {
		t.Fatalf("promoted download state = %q, want metadata/downloading", promoted.State)
	}
	if len(eng.ActiveDownloads()) != 2 {
		t.Fatalf("active downloads = %d, want 2", len(eng.ActiveDownloads()))
	}

	// Cancelling a queued download removes it without blocking.
	if _, err := eng.StartDownload(downloadTestMagnet(downloadTestHash(0x84), "Queued+3"), CacheMeta{
		Title:   "Queued 3",
		MediaID: 84,
	}); err != nil {
		t.Fatalf("StartDownload queued: %v", err)
	}
	if got := statusByHash()[downloadTestHash(0x84)].State; got != "queued" {
		t.Fatalf("download 3 state = %q, want queued", got)
	}
	done := make(chan error, 1)
	go func() { done <- eng.CancelDownload(downloadTestHash(0x84)) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("CancelDownload queued: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CancelDownload on queued download blocked")
	}
	if _, ok := statusByHash()[downloadTestHash(0x84)]; ok {
		t.Fatal("cancelled queued download still present")
	}
}

func TestDropDownloadTorrentIgnoresInactiveSeedEntry(t *testing.T) {
	eng := newDownloadTestEngine(t)

	ih := downloadTestHash(0x91)
	tor, err := eng.client.AddMagnet(downloadTestMagnet(ih, "Drop+Check"))
	if err != nil {
		t.Fatalf("AddMagnet: %v", err)
	}
	if got := normalizeInfoHash(tor.InfoHash().HexString()); got != ih {
		t.Fatalf("torrent info hash = %q, want %q", got, ih)
	}

	eng.mu.Lock()
	eng.seeds[ih] = &seedEntry{infoHash: ih, torrent: nil}
	eng.mu.Unlock()

	eng.dropDownloadTorrent(ih, tor)

	select {
	case <-tor.Closed():
	case <-time.After(2 * time.Second):
		t.Fatal("expected torrent to be dropped despite inactive seed entry")
	}
}

func TestCancelDownloadDoesNotDropActiveStream(t *testing.T) {
	eng := newDownloadTestEngine(t)

	ih := downloadTestHash(0x61)
	magnet := downloadTestMagnet(ih, "Shared+Stream")

	if _, err := eng.StartDownload(magnet, CacheMeta{Title: "Shared Stream", MediaID: 61}); err != nil {
		t.Fatalf("StartDownload: %v", err)
	}
	sess, err := eng.StartMagnetWithMeta(t.Context(), magnet, CacheMeta{Title: "Shared Stream"})
	if err != nil {
		t.Fatalf("StartMagnetWithMeta: %v", err)
	}

	if err := eng.CancelDownload(ih); err != nil {
		t.Fatalf("CancelDownload: %v", err)
	}
	if eng.Active() != sess {
		t.Fatal("cancelling background download must not stop active streaming session")
	}
}
