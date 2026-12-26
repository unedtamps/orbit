package streamer

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

func makeTestTorrentInfo(t *testing.T, name string, length int64) (string, []byte) {
	t.Helper()
	info := metainfo.Info{
		Name:        name,
		PieceLength: 16384,
		Length:      length,
		Pieces:      make([]byte, 20*((length+16383)/16384)),
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatalf("marshal info: %v", err)
	}
	sum := sha1.Sum(infoBytes)
	return hex.EncodeToString(sum[:]), infoBytes
}

func seedDiskItem(t *testing.T, e *Engine, name string, length int64, lastWatched time.Time, opts func(*CacheMeta)) string {
	t.Helper()
	ih, infoBytes := makeTestTorrentInfo(t, name, length)
	itemDir := filepath.Join(e.diskCache.Dir(), ih, cacheDataDirName)
	if err := os.MkdirAll(itemDir, 0o755); err != nil {
		t.Fatalf("mkdir item dir: %v", err)
	}
	e.diskCache.SaveInfoBytes(ih, infoBytes)
	meta := CacheMeta{
		InfoHash:       ih,
		Title:          name,
		FileName:       name,
		FileRelPath:    name,
		FileLength:     length,
		BytesCompleted: length,
		DiskBytes:      length,
		LastWatchedAt:  lastWatched,
	}
	if opts != nil {
		opts(&meta)
	}
	e.diskCache.UpsertMeta(meta)
	return ih
}

func TestCacheMetaSeedRatioAndUpsertPreservation(t *testing.T) {
	dc, err := NewDiskCacheStorage(t.TempDir(), 1000)
	if err != nil {
		t.Fatalf("NewDiskCacheStorage: %v", err)
	}
	defer dc.Close()

	ih := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	dc.UpsertMeta(CacheMeta{
		InfoHash:       ih,
		Title:          "Movie A",
		FileLength:     1000,
		BytesCompleted: 1000,
		DiskBytes:      1000,
	})
	if got := mustGetMeta(t, dc, ih).SeedRatio(); got != 0 {
		t.Fatalf("expected ratio 0, got %v", got)
	}

	if err := dc.SetSeedOverride(ih, true, false); err != nil {
		t.Fatalf("SetSeedOverride: %v", err)
	}
	dc.SetUploadedBytes(ih, 500)
	dc.SetUploadedBytes(ih, 200) // must not decrease

	m := mustGetMeta(t, dc, ih)
	if !m.SeedForced || m.SeedPaused || m.UploadedBytes != 500 {
		t.Fatalf("unexpected meta after override/upload: %+v", m)
	}
	if got := m.SeedRatio(); got != 0.5 {
		t.Fatalf("expected ratio 0.5, got %v", got)
	}

	// UpsertMeta must preserve existing SeedForced/SeedPaused and max UploadedBytes.
	dc.UpsertMeta(CacheMeta{
		InfoHash:      ih,
		Title:         "Movie A Updated",
		SeedForced:    false,
		SeedPaused:    true,
		UploadedBytes: 100,
	})
	m2 := mustGetMeta(t, dc, ih)
	if !m2.SeedForced || m2.SeedPaused || m2.UploadedBytes != 500 {
		t.Fatalf("UpsertMeta failed to preserve seed fields: %+v", m2)
	}
}

func mustGetMeta(t *testing.T, dc *DiskCacheStorage, ih string) CacheMeta {
	t.Helper()
	m, ok := dc.Get(ih)
	if !ok {
		t.Fatalf("expected meta for %s", ih)
	}
	return m
}

func TestPlanCapEvictionsOrder(t *testing.T) {
	dc, err := NewDiskCacheStorage(t.TempDir(), 250)
	if err != nil {
		t.Fatalf("NewDiskCacheStorage: %v", err)
	}
	defer dc.Close()

	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	ihExcluded := "1111111111111111111111111111111111111111"
	ihPinned := "2222222222222222222222222222222222222222"
	ihOldSeed := "3333333333333333333333333333333333333333"
	ihOldNonSeed := "4444444444444444444444444444444444444444"
	ihNewNonSeed := "5555555555555555555555555555555555555555"

	dc.UpsertMeta(CacheMeta{InfoHash: ihExcluded, FileLength: 100, DiskBytes: 100, LastWatchedAt: base.Add(1 * time.Minute)})
	dc.UpsertMeta(CacheMeta{InfoHash: ihPinned, FileLength: 500, DiskBytes: 500, Pinned: true, LastWatchedAt: base})
	dc.UpsertMeta(CacheMeta{InfoHash: ihOldSeed, FileLength: 100, DiskBytes: 100, LastWatchedAt: base.Add(2 * time.Minute)})
	dc.UpsertMeta(CacheMeta{InfoHash: ihOldNonSeed, FileLength: 100, DiskBytes: 100, LastWatchedAt: base.Add(3 * time.Minute)})
	dc.UpsertMeta(CacheMeta{InfoHash: ihNewNonSeed, FileLength: 100, DiskBytes: 100, LastWatchedAt: base.Add(4 * time.Minute)})

	activeSeeds := map[string]bool{ihOldSeed: true}

	// Total unpinned = 400, cap = 250 -> need to free 150.
	// Must NOT evict ihExcluded or ihPinned.
	// Must evict non-seeding unpinned (ihOldNonSeed, ihNewNonSeed) BEFORE ihOldSeed.
	plan := dc.PlanCapEvictions(ihExcluded, activeSeeds)
	want := []string{ihOldNonSeed, ihNewNonSeed}
	if !reflect.DeepEqual(plan, want) {
		t.Fatalf("PlanCapEvictions = %v, want %v", plan, want)
	}

	// PlanCapEvictions must NOT delete anything.
	if len(dc.List()) != 5 {
		t.Fatalf("expected PlanCapEvictions to leave all 5 items intact, got %d", len(dc.List()))
	}

	// Lower cap to 100 so even the seeding item must be evicted after non-seeds.
	dc.SetCapBytes(100)
	plan2 := dc.EnforceCapWithSeeds(ihExcluded, activeSeeds)
	want2 := []string{ihOldNonSeed, ihNewNonSeed, ihOldSeed}
	if !reflect.DeepEqual(plan2, want2) {
		t.Fatalf("EnforceCapWithSeeds = %v, want %v", plan2, want2)
	}
	if _, ok := dc.Get(ihExcluded); !ok {
		t.Fatalf("excluded item was evicted")
	}
	if _, ok := dc.Get(ihPinned); !ok {
		t.Fatalf("pinned item was evicted")
	}
}

func TestSeederToggleStatesQueueRatioAndLeechTransition(t *testing.T) {
	e, err := New(Options{
		CacheDir:      t.TempDir(),
		CacheMaxBytes: 100 << 20,
		Seed: SeedConfig{
			Enabled:        true,
			MaxUploadKBps:  512,
			MaxSeedRatio:   2.0,
			MaxActiveSeeds: 2,
		},
	})
	if err != nil {
		t.Fatalf("New engine: %v", err)
	}
	defer e.Close()

	base := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	ih1 := seedDiskItem(t, e, "movie1.mp4", 32768, base.Add(1*time.Minute), nil)
	ih2 := seedDiskItem(t, e, "movie2.mp4", 32768, base.Add(2*time.Minute), nil)
	ih3 := seedDiskItem(t, e, "movie3.mp4", 32768, base.Add(3*time.Minute), nil)
	ihRatio := seedDiskItem(t, e, "ratio.mp4", 32768, base.Add(4*time.Minute), func(m *CacheMeta) {
		m.UploadedBytes = 65536 // ratio 2.0 == MaxSeedRatio
	})

	e.reconcileSeeds()

	// Ratio-reached item must report ratio_reached and not consume an active slot.
	if st := e.SeedStatus(ihRatio); st.State != "ratio_reached" {
		t.Fatalf("expected ihRatio state=ratio_reached, got %+v", st)
	}

	// MaxActiveSeeds=2: most recent two (ih3, ih2) seed; oldest (ih1) is queued.
	if st := e.SeedStatus(ih3); st.State != "seeding" {
		t.Fatalf("expected ih3 state=seeding, got %+v", st)
	}
	if st := e.SeedStatus(ih2); st.State != "seeding" {
		t.Fatalf("expected ih2 state=seeding, got %+v", st)
	}
	if st := e.SeedStatus(ih1); st.State != "queued" {
		t.Fatalf("expected ih1 state=queued, got %+v", st)
	}

	// Summary reflects 2 active seeds.
	if sum := e.SeedSummary(); !sum.Enabled || sum.ActiveCount != 2 || sum.PausedForLeech {
		t.Fatalf("unexpected SeedSummary: %+v", sum)
	}

	// Toggle ih3 off -> paused_user, ih1 promotes from queued to seeding.
	newState, err := e.ToggleItemSeed(ih3)
	if err != nil || newState {
		t.Fatalf("ToggleItemSeed(ih3) = (%v, %v), want (false, nil)", newState, err)
	}
	if st := e.SeedStatus(ih3); st.State != "paused_user" {
		t.Fatalf("expected ih3 state=paused_user, got %+v", st)
	}
	if st := e.SeedStatus(ih1); st.State != "seeding" {
		t.Fatalf("expected ih1 promoted to seeding, got %+v", st)
	}

	// Starting an active magnet stream triggers paused_leech on active seeds.
	leechIH, _ := makeTestTorrentInfo(t, "leech.mp4", 65536)
	magnet := fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=leech.mp4", leechIH)
	if _, err := e.StartMagnetWithMeta(t.Context(), magnet, CacheMeta{Title: "Leech"}); err != nil {
		t.Fatalf("StartMagnetWithMeta: %v", err)
	}

	if sum := e.SeedSummary(); !sum.PausedForLeech || sum.ActiveCount != 0 {
		t.Fatalf("expected paused_for_leech=true and active_count=0 while leeching, got %+v", sum)
	}
	if st := e.SeedStatus(ih1); st.State != "paused_leech" {
		t.Fatalf("expected ih1 state=paused_leech, got %+v", st)
	}
	if st := e.SeedStatus(ih2); st.State != "paused_leech" {
		t.Fatalf("expected ih2 state=paused_leech, got %+v", st)
	}
	if st := e.SeedStatus(ih3); st.State != "paused_user" {
		t.Fatalf("expected ih3 to stay paused_user during leech, got %+v", st)
	}

	// Stopping the active leech session automatically resumes seeding.
	e.Stop()
	if sum := e.SeedSummary(); sum.PausedForLeech || sum.ActiveCount != 2 {
		t.Fatalf("expected auto-resume after Stop() (paused=false, active=2), got %+v", sum)
	}
	if st := e.SeedStatus(ih1); st.State != "seeding" {
		t.Fatalf("expected ih1 resumed to seeding, got %+v", st)
	}
	if st := e.SeedStatus(ih2); st.State != "seeding" {
		t.Fatalf("expected ih2 resumed to seeding, got %+v", st)
	}

	// Disabling master toggle stops normal seeds; ToggleItemSeed forces ih3 on.
	e.SetSeedConfig(SeedConfig{Enabled: false, MaxUploadKBps: 0, MaxSeedRatio: 0, MaxActiveSeeds: 3})
	if st := e.SeedStatus(ih1); st.State != "idle" {
		t.Fatalf("expected ih1 state=idle with master toggle off, got %+v", st)
	}
	forcedState, err := e.ToggleItemSeed(ih3)
	if err != nil || !forcedState {
		t.Fatalf("ToggleItemSeed(ih3 force) = (%v, %v), want (true, nil)", forcedState, err)
	}
	if st := e.SeedStatus(ih3); st.State != "seeding" {
		t.Fatalf("expected forced ih3 state=seeding even with master toggle off, got %+v", st)
	}
	// With MaxSeedRatio=0 (unlimited), previously ratio_reached item becomes eligible if enabled.
	e.SetSeedConfig(SeedConfig{Enabled: true, MaxUploadKBps: 0, MaxSeedRatio: 0, MaxActiveSeeds: 3})
	if st := e.SeedStatus(ihRatio); st.State != "seeding" {
		t.Fatalf("expected ihRatio state=seeding when ratio limit is 0, got %+v", st)
	}
}
