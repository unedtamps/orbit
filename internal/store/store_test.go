package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/unedtamps/orbit/pkg/jacket"
)

func TestStoreSaveGetAndReplace(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "nested", "orbit.db")

	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open() error: %v", err)
	}
	defer s.Close()

	key := LookupKey{MediaType: MediaTypeMovie, TMDBID: 27205}

	// Cache miss before saving.
	got, err := s.Get(ctx, key, 24*time.Hour)
	if err != nil {
		t.Fatalf("Get() miss error: %v", err)
	}
	if got.Found {
		t.Fatalf("expected cache miss, got Found=true")
	}

	pub := time.Date(2024, 3, 15, 12, 30, 0, 0, time.UTC)
	items := []jacket.Result{
		{
			InfoHash:    "aaaa1111bbbb2222cccc3333dddd4444eeee5555",
			Title:       "Inception.2010.720p.BluRay",
			Quality:     "720p",
			Tracker:     "YTS",
			TrackerID:   "yts",
			Link:        "magnet:?xt=urn:btih:aaaa1111bbbb2222cccc3333dddd4444eeee5555",
			MagnetURI:   "magnet:?xt=urn:btih:aaaa1111bbbb2222cccc3333dddd4444eeee5555",
			Size:        1200000000,
			Files:       1,
			Seeders:     50,
			Peers:       60,
			Grabs:       100,
			IMDBID:      "tt1375666",
			PublishDate: pub,
		},
		{
			InfoHash:    "1111222233334444555566667777888899990000",
			Title:       "Inception.2010.2160p.UHD.BluRay",
			Quality:     "4K",
			Tracker:     "The Pirate Bay",
			TrackerID:   "thepiratebay",
			Link:        "/dl/thepiratebay?path=abc",
			MagnetURI:   "magnet:?xt=urn:btih:1111222233334444555566667777888899990000",
			Size:        15000000000,
			Files:       2,
			Seeders:     250,
			Peers:       300,
			Grabs:       900,
			IMDBID:      "tt1375666",
			PublishDate: pub,
		},
	}

	if err := s.Save(ctx, key, Metadata{Title: "Inception", IMDbID: "tt1375666"}, items); err != nil {
		t.Fatalf("Save() error: %v", err)
	}

	// Re-open DB from disk to verify persistence.
	if err := s.Close(); err != nil {
		t.Fatalf("Close() error: %v", err)
	}
	s, err = Open(dbPath)
	if err != nil {
		t.Fatalf("re-Open() error: %v", err)
	}
	defer s.Close()

	got, err = s.Get(ctx, key, 24*time.Hour)
	if err != nil {
		t.Fatalf("Get() hit error: %v", err)
	}
	if !got.Found {
		t.Fatal("expected cache hit, got Found=false")
	}
	if len(got.Results) != 2 {
		t.Fatalf("len(Results) = %d, want 2", len(got.Results))
	}
	// Ordered by seeders DESC.
	first := got.Results[0]
	if first.Title != "Inception.2010.2160p.UHD.BluRay" || first.Quality != "4K" || first.Seeders != 250 || first.Size != 15000000000 || !first.PublishDate.Equal(pub) {
		t.Errorf("unexpected first result: %+v", first)
	}

	// Re-saving replaces previous rows cleanly.
	updated := []jacket.Result{
		{
			InfoHash: "9999888877776666555544443333222211110000",
			Title:    "Inception.2010.1080p.REMUX",
			Quality:  "1080p",
			Seeders:  500,
			Peers:    520,
		},
	}
	if err := s.Save(ctx, key, Metadata{Title: "Inception", IMDbID: "tt1375666"}, updated); err != nil {
		t.Fatalf("second Save() error: %v", err)
	}
	got, err = s.Get(ctx, key, 24*time.Hour)
	if err != nil {
		t.Fatalf("Get() after replace error: %v", err)
	}
	if len(got.Results) != 1 || got.Results[0].Title != "Inception.2010.1080p.REMUX" {
		t.Fatalf("expected replaced results, got %+v", got.Results)
	}
}

func TestStoreIsolationAndTTLExpiry(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:) error: %v", err)
	}
	defer s.Close()

	ep1 := LookupKey{MediaType: MediaTypeTV, TMDBID: 95396, Season: 1, Episode: 1}
	ep2 := LookupKey{MediaType: MediaTypeTV, TMDBID: 95396, Season: 1, Episode: 2}

	if err := s.Save(ctx, ep1, Metadata{Title: "Severance"}, []jacket.Result{
		{Title: "Severance.S01E01.1080p", Quality: "1080p", InfoHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Seeders: 100},
	}); err != nil {
		t.Fatalf("Save(ep1) error: %v", err)
	}
	if err := s.Save(ctx, ep2, Metadata{Title: "Severance"}, []jacket.Result{
		{Title: "Severance.S01E02.1080p", Quality: "1080p", InfoHash: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Seeders: 80},
	}); err != nil {
		t.Fatalf("Save(ep2) error: %v", err)
	}

	gotEp2, err := s.Get(ctx, ep2, 24*time.Hour)
	if err != nil || !gotEp2.Found || len(gotEp2.Results) != 1 || gotEp2.Results[0].Title != "Severance.S01E02.1080p" {
		t.Fatalf("episode isolation failed: got=%+v err=%v", gotEp2, err)
	}

	// Backdate ep1 fetched_at by 48 hours to test TTL expiry.
	oldTime := time.Now().UTC().Add(-48 * time.Hour)
	if _, err := s.db.ExecContext(ctx,
		`UPDATE magnet_cache SET fetched_at = ? WHERE media_type = ? AND tmdb_id = ? AND season = ? AND episode = ?`,
		oldTime, string(ep1.MediaType), ep1.TMDBID, ep1.Season, ep1.Episode,
	); err != nil {
		t.Fatalf("backdate failed: %v", err)
	}

	// With 24h TTL -> expired (Found=false).
	expired, err := s.Get(ctx, ep1, 24*time.Hour)
	if err != nil {
		t.Fatalf("Get(expired) error: %v", err)
	}
	if expired.Found {
		t.Fatal("expected expired entry to return Found=false")
	}

	// With maxAge=0 -> returns stale rows for fallback.
	stale, err := s.Get(ctx, ep1, 0)
	if err != nil {
		t.Fatalf("Get(stale) error: %v", err)
	}
	if !stale.Found || len(stale.Results) != 1 {
		t.Fatalf("expected stale fallback to return 1 row, got %+v", stale)
	}
}

func TestStoreQueryAliases(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:) error: %v", err)
	}
	defer s.Close()

	if _, ok, err := s.ResolveQueryAlias(ctx, MediaTypeMovie, "fellowship of the ring"); err != nil || ok {
		t.Fatalf("expected miss before save, got ok=%v err=%v", ok, err)
	}

	if err := s.SaveQueryAlias(ctx, MediaTypeMovie, "  Lord of the Rings: Fellowship  ", 120); err != nil {
		t.Fatalf("SaveQueryAlias() error: %v", err)
	}

	// Lookup with different casing/spacing resolves to the same normalized alias.
	tmdbID, ok, err := s.ResolveQueryAlias(ctx, MediaTypeMovie, "lord   of the rings: fellowship")
	if err != nil {
		t.Fatalf("ResolveQueryAlias() error: %v", err)
	}
	if !ok || tmdbID != 120 {
		t.Fatalf("ResolveQueryAlias() = (%d, %v), want (120, true)", tmdbID, ok)
	}

	// Isolated by MediaType.
	if _, ok, err := s.ResolveQueryAlias(ctx, MediaTypeTV, "lord of the rings: fellowship"); err != nil || ok {
		t.Fatalf("expected TV alias miss, got ok=%v err=%v", ok, err)
	}
}
