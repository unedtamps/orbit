package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestConfigDefaultsLoadSave(t *testing.T) {
	t.Setenv("ORBIT_API_URL", "http://orbit.local:9999/")
	cfg := DefaultConfig()
	if cfg.BaseURL != "http://orbit.local:9999" {
		t.Fatalf("expected trimmed env BaseURL, got %q", cfg.BaseURL)
	}
	if cfg.RingBufferMB != 48 {
		t.Fatalf("expected RingBufferMB=48, got %d", cfg.RingBufferMB)
	}
	if cfg.CacheMaxGB != 2 {
		t.Fatalf("expected CacheMaxGB=2, got %d", cfg.CacheMaxGB)
	}
	if cfg.CacheDir == "" {
		t.Fatalf("expected non-empty CacheDir")
	}
	if cfg.PreferRemux {
		t.Fatalf("expected PreferRemux=false")
	}
	if cfg.PrefetchNextEpisode {
		t.Fatalf("expected PrefetchNextEpisode=false")
	}
	if cfg.SeedEnabled {
		t.Fatalf("expected SeedEnabled=false")
	}
	if cfg.MaxUploadKBps != 1024 {
		t.Fatalf("expected MaxUploadKBps=1024, got %d", cfg.MaxUploadKBps)
	}
	if cfg.MaxSeedRatio != 2.0 {
		t.Fatalf("expected MaxSeedRatio=2.0, got %v", cfg.MaxSeedRatio)
	}
	if cfg.MaxActiveSeeds != 3 {
		t.Fatalf("expected MaxActiveSeeds=3, got %d", cfg.MaxActiveSeeds)
	}

	t.Setenv("ORBIT_API_URL", "")
	cfg = DefaultConfig()
	if cfg.BaseURL != "http://localhost:9999" {
		t.Fatalf("expected default BaseURL, got %q", cfg.BaseURL)
	}

	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("HOME", tmpDir)

	// Legacy config without cache_max_gb should default to 2 GB and fill CacheDir.
	cfgPath, err := configFilePath()
	if err != nil {
		t.Fatalf("configFilePath failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatalf("mkdir config dir failed: %v", err)
	}
	legacy := []byte(`{"base_url":"http://legacy.local:9999","ring_buffer_mb":64,"prefer_remux":true}`)
	if err := os.WriteFile(cfgPath, legacy, 0o644); err != nil {
		t.Fatalf("write legacy config failed: %v", err)
	}
	loadedLegacy := LoadConfig()
	if loadedLegacy.CacheMaxGB != 2 {
		t.Fatalf("expected legacy config CacheMaxGB=2, got %d", loadedLegacy.CacheMaxGB)
	}
	if loadedLegacy.CacheDir == "" {
		t.Fatalf("expected legacy config CacheDir to be populated")
	}
	if loadedLegacy.BaseURL != "http://legacy.local:9999" || loadedLegacy.RingBufferMB != 64 || !loadedLegacy.PreferRemux || loadedLegacy.PrefetchNextEpisode {
		t.Fatalf("unexpected legacy config: %+v", loadedLegacy)
	}
	if loadedLegacy.SeedEnabled || loadedLegacy.MaxUploadKBps != 1024 || loadedLegacy.MaxSeedRatio != 2.0 || loadedLegacy.MaxActiveSeeds != 3 {
		t.Fatalf("expected legacy seed defaults, got %+v", loadedLegacy)
	}

	// Negative / invalid seed values in file fall back to defaults.
	invalidSeed := []byte(`{"base_url":"http://neg.local","max_upload_kbps":-10,"max_seed_ratio":-1.5,"max_active_seeds":0}`)
	if err := os.WriteFile(cfgPath, invalidSeed, 0o644); err != nil {
		t.Fatalf("write invalid seed config failed: %v", err)
	}
	loadedInvalidSeed := LoadConfig()
	if loadedInvalidSeed.MaxUploadKBps != 1024 || loadedInvalidSeed.MaxSeedRatio != 2.0 || loadedInvalidSeed.MaxActiveSeeds != 3 {
		t.Fatalf("expected invalid seed limits to reset to defaults, got %+v", loadedInvalidSeed)
	}

	// Explicit 0 (unlimited) for MaxUploadKBps and MaxSeedRatio persists across save and reload.
	savedUnlimited := Config{
		BaseURL:        "http://seed.local:9999",
		RingBufferMB:   64,
		CacheMaxGB:     4,
		SeedEnabled:    true,
		MaxUploadKBps:  0,
		MaxSeedRatio:   0,
		MaxActiveSeeds: 5,
	}
	if err := SaveConfig(savedUnlimited); err != nil {
		t.Fatalf("SaveConfig(unlimited seed) failed: %v", err)
	}
	loadedUnlimited := LoadConfig()
	if !loadedUnlimited.SeedEnabled || loadedUnlimited.MaxUploadKBps != 0 || loadedUnlimited.MaxSeedRatio != 0 || loadedUnlimited.MaxActiveSeeds != 5 {
		t.Fatalf("expected unlimited seed config to persist, got %+v", loadedUnlimited)
	}

	// Custom non-zero seed values round-trip.
	savedCustomSeed := Config{
		BaseURL:        "http://seed.local:9999",
		RingBufferMB:   64,
		CacheMaxGB:     4,
		SeedEnabled:    true,
		MaxUploadKBps:  512,
		MaxSeedRatio:   1.5,
		MaxActiveSeeds: 2,
	}
	if err := SaveConfig(savedCustomSeed); err != nil {
		t.Fatalf("SaveConfig(custom seed) failed: %v", err)
	}
	loadedCustomSeed := LoadConfig()
	if !loadedCustomSeed.SeedEnabled || loadedCustomSeed.MaxUploadKBps != 512 || loadedCustomSeed.MaxSeedRatio != 1.5 || loadedCustomSeed.MaxActiveSeeds != 2 {
		t.Fatalf("expected custom seed config to round-trip, got %+v", loadedCustomSeed)
	}

	// Verify saveConfigToPath clamps negative upload/ratio to 0 and non-positive MaxActiveSeeds to 3.
	clampPath := filepath.Join(tmpDir, "clamped-seed.json")
	if err := saveConfigToPath(clampPath, Config{MaxUploadKBps: -50, MaxSeedRatio: -0.5, MaxActiveSeeds: -2}); err != nil {
		t.Fatalf("saveConfigToPath(clamp seed) failed: %v", err)
	}
	clampRaw, err := os.ReadFile(clampPath)
	if err != nil {
		t.Fatalf("read clampPath failed: %v", err)
	}
	var clampedCfg Config
	if err := json.Unmarshal(clampRaw, &clampedCfg); err != nil {
		t.Fatalf("unmarshal clampPath failed: %v", err)
	}
	if clampedCfg.MaxUploadKBps != 0 || clampedCfg.MaxSeedRatio != 0 || clampedCfg.MaxActiveSeeds != 3 {
		t.Fatalf("expected clamped seed config (0, 0, 3), got %+v", clampedCfg)
	}

	// Negative cache_max_gb in file falls back to default (2).
	if err := os.WriteFile(cfgPath, []byte(`{"base_url":"http://neg.local","cache_max_gb":-5}`), 0o644); err != nil {
		t.Fatalf("write negative cache config failed: %v", err)
	}
	if got := LoadConfig().CacheMaxGB; got != 2 {
		t.Fatalf("expected negative cache_max_gb to fall back to 2, got %d", got)
	}

	// Explicit CacheMaxGB: 0 (RAM-only mode) must be preserved on save and reload.
	savedZero := Config{BaseURL: "http://example.com:8080/", RingBufferMB: 96, CacheMaxGB: 0, PreferRemux: true}
	if err := SaveConfig(savedZero); err != nil {
		t.Fatalf("SaveConfig(0) failed: %v", err)
	}
	loadedZero := LoadConfig()
	if loadedZero.BaseURL != "http://example.com:8080" || loadedZero.RingBufferMB != 96 || loadedZero.CacheMaxGB != 0 || !loadedZero.PreferRemux {
		t.Fatalf("unexpected loaded zero-cache config: %+v", loadedZero)
	}
	if loadedZero.CacheDir != DefaultCacheDir() {
		t.Fatalf("expected default CacheDir %q, got %q", DefaultCacheDir(), loadedZero.CacheDir)
	}

	// Explicit CacheMaxGB: 10 must be preserved on save and reload.
	customCacheDir := filepath.Join(tmpDir, "custom-cache")
	savedTen := Config{BaseURL: "http://example.com:8080/", RingBufferMB: 96, CacheMaxGB: 10, CacheDir: customCacheDir, PreferRemux: false}
	if err := SaveConfig(savedTen); err != nil {
		t.Fatalf("SaveConfig(10) failed: %v", err)
	}
	loadedTen := LoadConfig()
	if loadedTen.CacheMaxGB != 10 || loadedTen.CacheDir != customCacheDir {
		t.Fatalf("unexpected loaded 10GB config: %+v", loadedTen)
	}

	// Explicit PrefetchNextEpisode: true persists across saveConfigToPath/LoadConfig.
	savedPrefetch := Config{BaseURL: "http://prefetch.local:9999", RingBufferMB: 64, CacheMaxGB: 4, PrefetchNextEpisode: true}
	if err := saveConfigToPath(cfgPath, savedPrefetch); err != nil {
		t.Fatalf("saveConfigToPath(prefetch=true) failed: %v", err)
	}
	loadedPrefetch := LoadConfig()
	if !loadedPrefetch.PrefetchNextEpisode {
		t.Fatalf("expected PrefetchNextEpisode=true after reload, got %+v", loadedPrefetch)
	}

	// Verify atomic save helper clamps negative CacheMaxGB to 0 and fills CacheDir.
	customPath := filepath.Join(tmpDir, "nested", "config.json")
	if err := saveConfigToPath(customPath, Config{BaseURL: "", RingBufferMB: 0, CacheMaxGB: -3, PreferRemux: false}); err != nil {
		t.Fatalf("saveConfigToPath failed: %v", err)
	}
	raw, err := os.ReadFile(customPath)
	if err != nil {
		t.Fatalf("read customPath failed: %v", err)
	}
	var decoded Config
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal customPath failed: %v", err)
	}
	if decoded.CacheMaxGB != 0 || decoded.CacheDir != DefaultCacheDir() {
		t.Fatalf("expected clamped CacheMaxGB=0 and default CacheDir, got %+v", decoded)
	}
}

func TestHardwareDecodeConfig(t *testing.T) {
	if DefaultConfig().HardwareDecode {
		t.Fatalf("expected HardwareDecode default false")
	}

	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "config.json")
	if err := saveConfigToPath(path, Config{BaseURL: "http://hw.local:9999", HardwareDecode: true}); err != nil {
		t.Fatalf("saveConfigToPath(HardwareDecode=true) failed: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config failed: %v", err)
	}
	var decoded Config
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal config failed: %v", err)
	}
	if !decoded.HardwareDecode {
		t.Fatalf("expected HardwareDecode=true in saved JSON, got %s", raw)
	}

	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("HOME", tmpDir)
	cfgPath, err := configFilePath()
	if err != nil {
		t.Fatalf("configFilePath failed: %v", err)
	}
	if err := saveConfigToPath(cfgPath, Config{BaseURL: "http://hw.local:9999", HardwareDecode: true}); err != nil {
		t.Fatalf("saveConfigToPath to cfgPath failed: %v", err)
	}
	if got := LoadConfig(); !got.HardwareDecode {
		t.Fatalf("expected HardwareDecode=true after LoadConfig, got %+v", got)
	}
	if err := saveConfigToPath(cfgPath, Config{BaseURL: "http://hw.local:9999", HardwareDecode: false}); err != nil {
		t.Fatalf("saveConfigToPath false failed: %v", err)
	}
	if got := LoadConfig(); got.HardwareDecode {
		t.Fatalf("expected HardwareDecode=false after LoadConfig, got %+v", got)
	}
}

func TestConfigureVideoDecoderEnv(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only applies on Linux")
	}

	prevRank, hadRank := os.LookupEnv("GST_PLUGIN_FEATURE_RANK")
	prevOrbitHw, hadOrbitHw := os.LookupEnv("ORBIT_HW_DECODE")
	prevManaged := orbitManagedGSTRank
	t.Cleanup(func() {
		orbitManagedGSTRank = prevManaged
		if hadRank {
			_ = os.Setenv("GST_PLUGIN_FEATURE_RANK", prevRank)
		} else {
			_ = os.Unsetenv("GST_PLUGIN_FEATURE_RANK")
		}
		if hadOrbitHw {
			_ = os.Setenv("ORBIT_HW_DECODE", prevOrbitHw)
		} else {
			_ = os.Unsetenv("ORBIT_HW_DECODE")
		}
	})

	_ = os.Unsetenv("GST_PLUGIN_FEATURE_RANK")
	_ = os.Unsetenv("ORBIT_HW_DECODE")
	orbitManagedGSTRank = false

	// Disable HW decode: Orbit sets the plugin rank and marks it managed.
	ConfigureVideoDecoderEnv(false)
	if got := os.Getenv("GST_PLUGIN_FEATURE_RANK"); !strings.Contains(got, "nvh264dec:NONE") || !strings.Contains(got, "cudaconvert:NONE") {
		t.Fatalf("expected disabled GPU plugin rank, got %q", got)
	}
	if !orbitManagedGSTRank {
		t.Fatalf("expected orbitManagedGSTRank=true after disabling")
	}

	// Re-enable HW decode: Orbit unsets its own value.
	ConfigureVideoDecoderEnv(true)
	if got, ok := os.LookupEnv("GST_PLUGIN_FEATURE_RANK"); ok {
		t.Fatalf("expected GST_PLUGIN_FEATURE_RANK unset after enabling, got %q", got)
	}
	if orbitManagedGSTRank {
		t.Fatalf("expected orbitManagedGSTRank=false after enabling")
	}

	// A user-set rank is never overwritten.
	if err := os.Setenv("GST_PLUGIN_FEATURE_RANK", "myplg:PRIMARY"); err != nil {
		t.Fatalf("setenv failed: %v", err)
	}
	orbitManagedGSTRank = false
	ConfigureVideoDecoderEnv(false)
	if got := os.Getenv("GST_PLUGIN_FEATURE_RANK"); got != "myplg:PRIMARY" {
		t.Fatalf("expected user GST_PLUGIN_FEATURE_RANK untouched, got %q", got)
	}
	if orbitManagedGSTRank {
		t.Fatalf("expected orbitManagedGSTRank=false when respecting user env")
	}
	_ = os.Unsetenv("GST_PLUGIN_FEATURE_RANK")

	// ORBIT_HW_DECODE=1 forces hardware decoding on.
	if err := os.Setenv("ORBIT_HW_DECODE", "1"); err != nil {
		t.Fatalf("setenv ORBIT_HW_DECODE failed: %v", err)
	}
	ConfigureVideoDecoderEnv(false)
	if got, ok := os.LookupEnv("GST_PLUGIN_FEATURE_RANK"); ok {
		t.Fatalf("expected no rank env with ORBIT_HW_DECODE=1, got %q", got)
	}

	// ORBIT_HW_DECODE=1 also unsets a rank Orbit previously managed.
	_ = os.Unsetenv("ORBIT_HW_DECODE")
	ConfigureVideoDecoderEnv(false)
	if !orbitManagedGSTRank {
		t.Fatalf("expected orbitManagedGSTRank=true")
	}
	if err := os.Setenv("ORBIT_HW_DECODE", "true"); err != nil {
		t.Fatalf("setenv ORBIT_HW_DECODE failed: %v", err)
	}
	ConfigureVideoDecoderEnv(false)
	if got, ok := os.LookupEnv("GST_PLUGIN_FEATURE_RANK"); ok {
		t.Fatalf("expected managed rank unset with ORBIT_HW_DECODE=true, got %q", got)
	}
	if orbitManagedGSTRank {
		t.Fatalf("expected orbitManagedGSTRank=false")
	}
}

func TestImageURLHelpers(t *testing.T) {
	if got := PosterURL("", ""); got != "" {
		t.Fatalf("expected empty poster URL, got %q", got)
	}
	if got := PosterURL("/abc.jpg", ""); got != TMDBImageBase+"/w342/abc.jpg" {
		t.Fatalf("unexpected poster URL: %q", got)
	}
	if got := PosterURL("/abc.jpg", "w500"); got != TMDBImageBase+"/w500/abc.jpg" {
		t.Fatalf("unexpected sized poster URL: %q", got)
	}
	if got := BackdropURL("/bg.jpg", ""); got != TMDBImageBase+"/w1280/bg.jpg" {
		t.Fatalf("unexpected backdrop URL: %q", got)
	}
	if got := ProfileURL("/p.jpg", ""); got != TMDBImageBase+"/w185/p.jpg" {
		t.Fatalf("unexpected profile URL: %q", got)
	}
	if got := ProfileURL("", "h632"); got != "" {
		t.Fatalf("expected empty profile URL, got %q", got)
	}
}

func TestDTOMethods(t *testing.T) {
	srMovie := SearchResult{Title: "Inception", ReleaseDate: "2010-07-16"}
	if srMovie.DisplayTitle() != "Inception" || srMovie.DisplayYear() != "2010" {
		t.Fatalf("unexpected movie display: %q %q", srMovie.DisplayTitle(), srMovie.DisplayYear())
	}

	srTV := SearchResult{Name: "Severance", FirstAirDate: "2022-02-18"}
	if srTV.DisplayTitle() != "Severance" || srTV.DisplayYear() != "2022" {
		t.Fatalf("unexpected tv display: %q %q", srTV.DisplayTitle(), srTV.DisplayYear())
	}

	movie := MovieDetails{
		Credits: &Credits{
			Crew: []CrewMember{
				{ID: 1, Name: "Hans Zimmer", Job: "Original Music Composer"},
				{ID: 525, Name: "Christopher Nolan", Job: "Director"},
			},
		},
	}
	dir := movie.Director()
	if dir == nil || dir.Name != "Christopher Nolan" {
		t.Fatalf("expected Christopher Nolan, got %+v", dir)
	}

	pc := PersonCredit{Name: "Twin Peaks", FirstAirDate: "1990-04-08"}
	if pc.DisplayTitle() != "Twin Peaks" || pc.DisplayYear() != "1990" {
		t.Fatalf("unexpected person credit display: %q %q", pc.DisplayTitle(), pc.DisplayYear())
	}

	m := MagnetResult{Size: 0}
	if m.FormatSize() != "" || m.HasDirectMagnet() {
		t.Fatalf("unexpected zero magnet: size=%q direct=%v", m.FormatSize(), m.HasDirectMagnet())
	}
	m = MagnetResult{Size: 2 * 1024 * 1024 * 1024, MagnetURI: "magnet:?xt=urn:btih:abc"}
	if m.FormatSize() != "2.00 GB" || !m.HasDirectMagnet() {
		t.Fatalf("unexpected magnet: size=%q direct=%v", m.FormatSize(), m.HasDirectMagnet())
	}
	m = MagnetResult{Size: 450 * 1024 * 1024, Link: "MAGNET:?xt=urn:btih:def"}
	if m.FormatSize() != "450.0 MB" || !m.HasDirectMagnet() {
		t.Fatalf("unexpected link magnet: size=%q direct=%v", m.FormatSize(), m.HasDirectMagnet())
	}
}

func TestClientBaseURLThreadSafety(t *testing.T) {
	c := NewClient("http://localhost:9999///")
	if got := c.BaseURL(); got != "http://localhost:9999" {
		t.Fatalf("expected trimmed baseURL, got %q", got)
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			c.SetBaseURL("http://127.0.0.1:8080/")
		}()
		go func() {
			defer wg.Done()
			_ = c.BaseURL()
		}()
	}
	wg.Wait()

	if got := c.BaseURL(); got != "http://127.0.0.1:8080" {
		t.Fatalf("expected updated baseURL, got %q", got)
	}
}

func TestClientEndpoints(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/catalog/home", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(HomeCatalogResponse{
			Spotlight: []SpotlightItem{{ID: 27205, MediaType: "movie", Title: "Inception", TrailerKey: "YoHD9XEInc0"}},
			Shelves:   []ShelfPayload{{Slug: "now-playing", Title: "Now Playing", MediaType: "movie", Page: 1, TotalPages: 3, Items: []SearchResult{{ID: 1, Title: "Dune"}}}},
			Directors: []DirectorCard{{ID: 525, Name: "Christopher Nolan", FilmCount: 12}},
		})
	})
	mux.HandleFunc("/api/catalog/shelf/action-hot", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "2" {
			http.Error(w, "bad page", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(ShelfPayload{Slug: "action-hot", Page: 2, TotalPages: 5, Items: []SearchResult{{ID: 78, Title: "Blade Runner"}}})
	})
	mux.HandleFunc("/api/search", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") != "dune" || r.URL.Query().Get("type") != "movie" || r.URL.Query().Get("page") != "1" {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(MultiSearchResponse{Page: 1, TotalPages: 1, TotalResults: 1, Results: []SearchResult{{ID: 438631, MediaType: "movie", Title: "Dune"}}})
	})
	mux.HandleFunc("/api/movie/27205", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(MovieDetails{ID: 27205, Title: "Inception", Runtime: 148, IMDbID: "tt1375666", Credits: &Credits{Crew: []CrewMember{{ID: 525, Name: "Christopher Nolan", Job: "Director"}}}})
	})
	mux.HandleFunc("/api/tv/95396", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(TVDetails{ID: 95396, Name: "Severance", NumberOfSeasons: 2, Seasons: []SeasonSummary{{SeasonNumber: 1, EpisodeCount: 9}}})
	})
	mux.HandleFunc("/api/tv/95396/season/1", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(SeasonDetails{ID: 1, SeasonNumber: 1, Episodes: []Episode{{ID: 101, SeasonNumber: 1, EpisodeNumber: 1, Name: "Good News About Hell"}}})
	})
	mux.HandleFunc("/api/person/525", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(PersonResponse{Person: &PersonDetails{ID: 525, Name: "Christopher Nolan"}, Directing: []PersonCredit{{ID: 27205, MediaType: "movie", Title: "Inception"}}})
	})
	mux.HandleFunc("/api/director/525", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(DirectorResponse{Person: &PersonDetails{ID: 525, Name: "Christopher Nolan"}, Films: []SearchResult{{ID: 27205, Title: "Inception"}}})
	})
	mux.HandleFunc("/api/movie/27205/magnets", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("refresh") != "1" {
			http.Error(w, "expected refresh=1", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode([]MagnetResult{{Title: "Inception 2160p", Quality: "2160p", Seeders: 120, Size: 5000000000, Link: "/dl/1337x?path=abc"}})
	})
	mux.HandleFunc("/api/tv/95396/season/1/episode/1/magnets", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]MagnetResult{{Title: "Severance S01E01 1080p", Seeders: 50}})
	})
	mux.HandleFunc("/api/tv/95396/season/1/magnets", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]MagnetResult{{Title: "Severance S01 Complete", PackType: "season", Seeders: 200}})
	})
	mux.HandleFunc("/api/resolve-link", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("url"); got != "/dl/1337x?path=abc" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unexpected url " + got})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"url": "magnet:?xt=urn:btih:resolved123"})
	})
	mux.HandleFunc("/api/subtitles/movie/27205", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(SubtitleSearchResponse{
			Enabled:   true,
			Subtitles: []SubtitleItem{{ID: "sub1", Language: "en", Display: "English", VTTURL: "/api/subtitles/vtt?u=abc&id=sub1", IsHI: false}},
		})
	})
	mux.HandleFunc("/api/subtitles/tv/95396/season/1/episode/1", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(SubtitleSearchResponse{
			Enabled:   true,
			Subtitles: []SubtitleItem{{ID: "sub2", Language: "id", Display: "Indonesian", VTTURL: "/api/subtitles/vtt?u=def&id=sub2", IsHI: true}},
		})
	})
	mux.HandleFunc("/api/subtitles/vtt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
		_, _ = w.Write([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nHello\n"))
	})
	mux.HandleFunc("/api/movie/999999", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "TMDB API returned an error."})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := NewClient(srv.URL)
	ctx := context.Background()

	home, err := c.GetHomeCatalog(ctx)
	if err != nil || len(home.Spotlight) != 1 || home.Spotlight[0].TrailerKey != "YoHD9XEInc0" {
		t.Fatalf("GetHomeCatalog failed: err=%v resp=%+v", err, home)
	}

	shelf, err := c.GetShelf(ctx, "action-hot", 2)
	if err != nil || shelf.Page != 2 || len(shelf.Items) != 1 {
		t.Fatalf("GetShelf failed: err=%v resp=%+v", err, shelf)
	}

	search, err := c.Search(ctx, "dune", "movie", 1)
	if err != nil || search.TotalResults != 1 || search.Results[0].ID != 438631 {
		t.Fatalf("Search failed: err=%v resp=%+v", err, search)
	}

	movie, err := c.GetMovie(ctx, 27205)
	if err != nil || movie.Director() == nil || movie.Director().Name != "Christopher Nolan" {
		t.Fatalf("GetMovie failed: err=%v resp=%+v", err, movie)
	}

	tv, err := c.GetTV(ctx, 95396)
	if err != nil || tv.NumberOfSeasons != 2 {
		t.Fatalf("GetTV failed: err=%v resp=%+v", err, tv)
	}

	season, err := c.GetSeason(ctx, 95396, 1)
	if err != nil || len(season.Episodes) != 1 || season.Episodes[0].Name != "Good News About Hell" {
		t.Fatalf("GetSeason failed: err=%v resp=%+v", err, season)
	}

	person, err := c.GetPerson(ctx, 525)
	if err != nil || person.Person.Name != "Christopher Nolan" || len(person.Directing) != 1 {
		t.Fatalf("GetPerson failed: err=%v resp=%+v", err, person)
	}

	director, err := c.GetDirector(ctx, 525)
	if err != nil || len(director.Films) != 1 {
		t.Fatalf("GetDirector failed: err=%v resp=%+v", err, director)
	}

	movieMags, err := c.GetMovieMagnets(ctx, 27205, true)
	if err != nil || len(movieMags) != 1 || movieMags[0].Quality != "2160p" {
		t.Fatalf("GetMovieMagnets failed: err=%v resp=%+v", err, movieMags)
	}

	epMags, err := c.GetEpisodeMagnets(ctx, 95396, 1, 1, false)
	if err != nil || len(epMags) != 1 {
		t.Fatalf("GetEpisodeMagnets failed: err=%v resp=%+v", err, epMags)
	}

	seasonMags, err := c.GetSeasonMagnets(ctx, 95396, 1, false)
	if err != nil || len(seasonMags) != 1 || seasonMags[0].PackType != "season" {
		t.Fatalf("GetSeasonMagnets failed: err=%v resp=%+v", err, seasonMags)
	}

	// Direct magnet passthrough.
	direct, err := c.ResolveMagnet(ctx, "magnet:?xt=urn:btih:direct")
	if err != nil || direct != "magnet:?xt=urn:btih:direct" {
		t.Fatalf("ResolveMagnet direct failed: err=%v got=%q", err, direct)
	}

	// /dl/ proxy resolution.
	resolved, err := c.ResolveMagnet(ctx, "/dl/1337x?path=abc")
	if err != nil || resolved != "magnet:?xt=urn:btih:resolved123" {
		t.Fatalf("ResolveMagnet /dl/ failed: err=%v got=%q", err, resolved)
	}

	// Unsupported link error.
	if _, err := c.ResolveMagnet(ctx, "ftp://invalid"); err == nil {
		t.Fatalf("expected error for unsupported link format")
	}

	movieSubs, err := c.GetMovieSubtitles(ctx, 27205)
	if err != nil || !movieSubs.Enabled || len(movieSubs.Subtitles) != 1 {
		t.Fatalf("GetMovieSubtitles failed: err=%v resp=%+v", err, movieSubs)
	}

	epSubs, err := c.GetEpisodeSubtitles(ctx, 95396, 1, 1)
	if err != nil || len(epSubs.Subtitles) != 1 || !epSubs.Subtitles[0].IsHI {
		t.Fatalf("GetEpisodeSubtitles failed: err=%v resp=%+v", err, epSubs)
	}

	vttRel, err := c.FetchVTT(ctx, movieSubs.Subtitles[0].VTTURL)
	if err != nil || !strings.HasPrefix(vttRel, "WEBVTT") {
		t.Fatalf("FetchVTT relative failed: err=%v got=%q", err, vttRel)
	}

	vttAbs, err := c.FetchVTT(ctx, srv.URL+epSubs.Subtitles[0].VTTURL)
	if err != nil || !strings.HasPrefix(vttAbs, "WEBVTT") {
		t.Fatalf("FetchVTT absolute failed: err=%v got=%q", err, vttAbs)
	}

	if _, err := c.GetMovie(ctx, 999999); err == nil || !strings.Contains(err.Error(), "TMDB API returned an error.") {
		t.Fatalf("expected clean API error, got %v", err)
	}
}

func TestGetSeasonPackMagnets(t *testing.T) {
	var seenRefresh []string
	var returnNull bool

	mux := http.NewServeMux()
	mux.HandleFunc("/api/tv/95396/season/2/pack", func(w http.ResponseWriter, r *http.Request) {
		seenRefresh = append(seenRefresh, r.URL.Query().Get("refresh"))
		if returnNull {
			_, _ = w.Write([]byte("null"))
			return
		}
		_ = json.NewEncoder(w).Encode([]MagnetResult{
			{Title: "Severance S02 Complete 1080p", PackType: "season", Seeders: 180},
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := NewClient(srv.URL)
	ctx := context.Background()

	packs, err := c.GetSeasonPackMagnets(ctx, 95396, 2, false)
	if err != nil {
		t.Fatalf("GetSeasonPackMagnets(refresh=false) failed: %v", err)
	}
	if len(packs) != 1 || packs[0].PackType != "season" || packs[0].Seeders != 180 {
		t.Fatalf("unexpected packs: %+v", packs)
	}

	packs, err = c.GetSeasonPackMagnets(ctx, 95396, 2, true)
	if err != nil {
		t.Fatalf("GetSeasonPackMagnets(refresh=true) failed: %v", err)
	}
	if len(packs) != 1 {
		t.Fatalf("expected 1 pack on refresh, got %+v", packs)
	}

	returnNull = true
	emptyPacks, err := c.GetSeasonPackMagnets(ctx, 95396, 2, false)
	if err != nil {
		t.Fatalf("GetSeasonPackMagnets(null) failed: %v", err)
	}
	if emptyPacks == nil || len(emptyPacks) != 0 {
		t.Fatalf("expected non-nil empty slice for null JSON, got %#v", emptyPacks)
	}

	want := []string{"", "1", ""}
	if len(seenRefresh) != len(want) {
		t.Fatalf("expected %d requests, got %d (%v)", len(want), len(seenRefresh), seenRefresh)
	}
	for i := range want {
		if seenRefresh[i] != want[i] {
			t.Fatalf("request %d refresh param = %q, want %q", i, seenRefresh[i], want[i])
		}
	}
}

func TestWatchedStore(t *testing.T) {
	if got := EpisodeWatchedKey(95396, 1, 2); got != "tv:95396:s1e2" {
		t.Fatalf("unexpected key: %q", got)
	}

	// Nil receiver safety.
	var nilStore *WatchedStore
	if nilStore.IsEpisodeWatched(1, 1, 1) {
		t.Fatalf("expected nil store IsEpisodeWatched=false")
	}
	if err := nilStore.MarkEpisodeWatched(1, 1, 1); err != nil {
		t.Fatalf("expected nil store MarkEpisodeWatched=nil, got %v", err)
	}
	if err := nilStore.UnmarkEpisodeWatched(1, 1, 1); err != nil {
		t.Fatalf("expected nil store UnmarkEpisodeWatched=nil, got %v", err)
	}
	if keys := nilStore.AllKeys(); len(keys) != 0 {
		t.Fatalf("expected empty keys from nil store, got %v", keys)
	}

	path := filepath.Join(t.TempDir(), "nested", "watched.json")
	store := LoadWatchedFromPath(path)
	if store.IsEpisodeWatched(95396, 1, 1) {
		t.Fatalf("expected new store episode to be unwatched")
	}

	// Mark two episodes and verify idempotency (second mark writes no file).
	if err := store.MarkEpisodeWatched(95396, 1, 1); err != nil {
		t.Fatalf("MarkEpisodeWatched(1,1) failed: %v", err)
	}
	info1, err := os.Stat(path)
	if err != nil {
		t.Fatalf("expected watched file to exist: %v", err)
	}
	if err := store.MarkEpisodeWatched(95396, 1, 1); err != nil {
		t.Fatalf("idempotent MarkEpisodeWatched(1,1) failed: %v", err)
	}
	info2, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after idempotent mark failed: %v", err)
	}
	if !info1.ModTime().Equal(info2.ModTime()) || info1.Size() != info2.Size() {
		t.Fatalf("expected idempotent MarkEpisodeWatched not to rewrite file")
	}

	if err := store.MarkEpisodeWatched(95396, 1, 2); err != nil {
		t.Fatalf("MarkEpisodeWatched(1,2) failed: %v", err)
	}
	if !store.IsEpisodeWatched(95396, 1, 1) || !store.IsEpisodeWatched(95396, 1, 2) {
		t.Fatalf("expected marked episodes to report watched")
	}

	// AllKeys returns a defensive copy.
	keys := store.AllKeys()
	if len(keys) != 2 || !keys["tv:95396:s1e1"] || !keys["tv:95396:s1e2"] {
		t.Fatalf("unexpected AllKeys: %v", keys)
	}
	keys["tv:95396:s1e9"] = true
	if store.IsEpisodeWatched(95396, 1, 9) {
		t.Fatalf("mutating AllKeys map affected store state")
	}

	// Persistence across reload.
	reloaded := LoadWatchedFromPath(path)
	if !reloaded.IsEpisodeWatched(95396, 1, 1) || !reloaded.IsEpisodeWatched(95396, 1, 2) {
		t.Fatalf("expected reloaded store to retain watched episodes")
	}

	// Unmark and verify persistence across reload.
	if err := reloaded.UnmarkEpisodeWatched(95396, 1, 1); err != nil {
		t.Fatalf("UnmarkEpisodeWatched(1,1) failed: %v", err)
	}
	if err := reloaded.UnmarkEpisodeWatched(95396, 1, 1); err != nil {
		t.Fatalf("idempotent UnmarkEpisodeWatched(1,1) failed: %v", err)
	}
	reloaded2 := LoadWatchedFromPath(path)
	if reloaded2.IsEpisodeWatched(95396, 1, 1) {
		t.Fatalf("expected episode 1,1 to stay unmarked after reload")
	}
	if !reloaded2.IsEpisodeWatched(95396, 1, 2) {
		t.Fatalf("expected episode 1,2 to stay marked after reload")
	}
	if got := reloaded2.AllKeys(); len(got) != 1 || !got["tv:95396:s1e2"] {
		t.Fatalf("unexpected reloaded2 AllKeys: %v", got)
	}
}

func TestGetDirectors(t *testing.T) {
	var returnNull bool

	mux := http.NewServeMux()
	mux.HandleFunc("/api/directors", func(w http.ResponseWriter, r *http.Request) {
		if returnNull {
			_, _ = w.Write([]byte("null"))
			return
		}
		_ = json.NewEncoder(w).Encode([]DirectorCard{
			{
				ID:           525,
				Name:         "Christopher Nolan",
				KnownFor:     "Inception",
				ProfilePath:  "/nolan.jpg",
				BackdropPath: "/inception.jpg",
				FilmCount:    12,
				Era:          "2000s–Present",
			},
			{
				ID:        138,
				Name:      "Quentin Tarantino",
				FilmCount: 10,
			},
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := NewClient(srv.URL)
	ctx := context.Background()

	directors, err := c.GetDirectors(ctx)
	if err != nil {
		t.Fatalf("GetDirectors failed: %v", err)
	}
	if len(directors) != 2 {
		t.Fatalf("expected 2 directors, got %d: %+v", len(directors), directors)
	}
	if directors[0].ID != 525 || directors[0].Name != "Christopher Nolan" || directors[0].Era != "2000s–Present" || directors[0].FilmCount != 12 {
		t.Fatalf("unexpected first director: %+v", directors[0])
	}
	if directors[1].ID != 138 || directors[1].Era != "" {
		t.Fatalf("unexpected second director: %+v", directors[1])
	}

	returnNull = true
	empty, err := c.GetDirectors(ctx)
	if err != nil {
		t.Fatalf("GetDirectors(null) failed: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty slice for null JSON, got %#v", empty)
	}
}
