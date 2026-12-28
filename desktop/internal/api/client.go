package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/unedtamps/orbit-desktop/internal/diag"
)

const (
	defaultBaseURL        = "http://localhost:9999"
	defaultRingBufferMB   = 48
	defaultCacheMaxGB     = 2
	defaultSeedEnabled    = false
	defaultMaxUploadKBps  = 1024
	defaultMaxSeedRatio   = 2.0
	defaultMaxActiveSeeds = 3
	maxErrorBodyBytes     = 64 * 1024
	maxVTTBodyBytes       = 10 * 1024 * 1024
)

// DefaultCacheDir returns the default directory for Orbit Desktop's disk media cache.
func DefaultCacheDir() string {
	dir, err := os.UserCacheDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return filepath.Join(os.TempDir(), "orbit-desktop", "media")
	}
	return filepath.Join(dir, "orbit-desktop", "media")
}

// DefaultConfig returns the default desktop configuration, honoring ORBIT_API_URL when set.
func DefaultConfig() Config {
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("ORBIT_API_URL")), "/")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	return Config{
		BaseURL:             baseURL,
		RingBufferMB:        defaultRingBufferMB,
		CacheMaxGB:          defaultCacheMaxGB,
		CacheDir:            DefaultCacheDir(),
		PreferRemux:         false,
		PrefetchNextEpisode: false,
		SeedEnabled:         defaultSeedEnabled,
		MaxUploadKBps:       defaultMaxUploadKBps,
		MaxSeedRatio:        defaultMaxSeedRatio,
		MaxActiveSeeds:      defaultMaxActiveSeeds,
		HardwareDecode:      false,
	}
}

func configFilePath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "orbit-desktop", "config.json"), nil
}

// LoadConfig reads persisted configuration from os.UserConfigDir()/orbit-desktop/config.json
// and merges sensible defaults for any missing or invalid fields.
func LoadConfig() Config {
	cfg := DefaultConfig()
	path, err := configFilePath()
	if err != nil {
		return cfg
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg
	}
	var loaded struct {
		BaseURL             string   `json:"base_url"`
		RingBufferMB        int      `json:"ring_buffer_mb"`
		CacheMaxGB          *int     `json:"cache_max_gb"`
		CacheDir            string   `json:"cache_dir"`
		PreferRemux         bool     `json:"prefer_remux"`
		PrefetchNextEpisode bool     `json:"prefetch_next_episode"`
		SeedEnabled         bool     `json:"seed_enabled"`
		MaxUploadKBps       *int     `json:"max_upload_kbps"`
		MaxSeedRatio        *float64 `json:"max_seed_ratio"`
		MaxActiveSeeds      *int     `json:"max_active_seeds"`
		HardwareDecode      bool     `json:"hardware_decode"`
	}
	if err := json.Unmarshal(data, &loaded); err != nil {
		return cfg
	}
	if base := strings.TrimRight(strings.TrimSpace(loaded.BaseURL), "/"); base != "" {
		cfg.BaseURL = base
	}
	if loaded.RingBufferMB > 0 {
		cfg.RingBufferMB = loaded.RingBufferMB
	}
	if loaded.CacheMaxGB != nil {
		if *loaded.CacheMaxGB < 0 {
			cfg.CacheMaxGB = defaultCacheMaxGB
		} else {
			cfg.CacheMaxGB = *loaded.CacheMaxGB
		}
	}
	if dir := strings.TrimSpace(loaded.CacheDir); dir != "" {
		cfg.CacheDir = dir
	} else {
		cfg.CacheDir = DefaultCacheDir()
	}
	cfg.PreferRemux = loaded.PreferRemux
	cfg.PrefetchNextEpisode = loaded.PrefetchNextEpisode
	cfg.SeedEnabled = loaded.SeedEnabled
	cfg.HardwareDecode = loaded.HardwareDecode
	if loaded.MaxUploadKBps != nil {
		if *loaded.MaxUploadKBps < 0 {
			cfg.MaxUploadKBps = defaultMaxUploadKBps
		} else {
			cfg.MaxUploadKBps = *loaded.MaxUploadKBps
		}
	}
	if loaded.MaxSeedRatio != nil {
		if *loaded.MaxSeedRatio < 0 {
			cfg.MaxSeedRatio = defaultMaxSeedRatio
		} else {
			cfg.MaxSeedRatio = *loaded.MaxSeedRatio
		}
	}
	if loaded.MaxActiveSeeds != nil {
		if *loaded.MaxActiveSeeds <= 0 {
			cfg.MaxActiveSeeds = defaultMaxActiveSeeds
		} else {
			cfg.MaxActiveSeeds = *loaded.MaxActiveSeeds
		}
	}
	return cfg
}

// SaveConfig creates the config directory if needed and writes cfg atomically.
func SaveConfig(cfg Config) error {
	path, err := configFilePath()
	if err != nil {
		return fmt.Errorf("resolve config directory: %w", err)
	}
	return saveConfigToPath(path, cfg)
}

func saveConfigToPath(path string, cfg Config) error {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultBaseURL
	}
	if cfg.RingBufferMB <= 0 {
		cfg.RingBufferMB = defaultRingBufferMB
	}
	if cfg.CacheMaxGB < 0 {
		cfg.CacheMaxGB = 0
	}
	if cfg.MaxUploadKBps < 0 {
		cfg.MaxUploadKBps = 0
	}
	if cfg.MaxSeedRatio < 0 {
		cfg.MaxSeedRatio = 0
	}
	if cfg.MaxActiveSeeds <= 0 {
		cfg.MaxActiveSeeds = defaultMaxActiveSeeds
	}
	cfg.CacheDir = strings.TrimSpace(cfg.CacheDir)
	if cfg.CacheDir == "" {
		cfg.CacheDir = DefaultCacheDir()
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, "config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config file: %w", err)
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
		return fmt.Errorf("write temp config file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp config file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config file: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return fmt.Errorf("chmod temp config file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace config file: %w", err)
	}
	cleanup = false
	return nil
}

// Client talks to an Orbit backend HTTP API.
type Client struct {
	mu      sync.RWMutex
	baseURL string
	http    *http.Client
}

// NewClient constructs a Client targeting baseURL with IPv4-preferred keepalive transport.
func NewClient(baseURL string) *Client {
	normalized := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if normalized == "" {
		normalized = DefaultConfig().BaseURL
	}

	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		// Prefer IPv4 to avoid stalled IPv6 routes, matching Orbit's TMDB client.
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if conn, err := dialer.DialContext(ctx, "tcp4", addr); err == nil {
				return conn, nil
			}
			return dialer.DialContext(ctx, network, addr)
		},
		ForceAttemptHTTP2:     false,
		TLSNextProto:          make(map[string]func(string, *tls.Conn) http.RoundTripper),
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 55 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	return &Client{
		baseURL: normalized,
		http: &http.Client{
			Transport: transport,
			Timeout:   75 * time.Second,
		},
	}
}

// BaseURL returns the current Orbit API base URL.
func (c *Client) BaseURL() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.baseURL
}

// SetBaseURL updates the Orbit API base URL, trimming trailing slashes.
func (c *Client) SetBaseURL(raw string) {
	c.mu.Lock()
	c.baseURL = strings.TrimRight(strings.TrimSpace(raw), "/")
	c.mu.Unlock()
}

func (c *Client) endpoint(path string) string {
	return c.BaseURL() + path
}

func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint(path), nil)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		diag.Warn("api", "request failed", "path", path, "ms", time.Since(start).Milliseconds(), "err", err)
		return fmt.Errorf("request %s failed: %w", path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		httpErr := readHTTPError(resp)
		diag.Warn("api", "http error", "path", path, "status", resp.StatusCode, "ms", time.Since(start).Milliseconds())
		return httpErr
	}

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		diag.Warn("api", "decode failed", "path", path, "err", err)
		return fmt.Errorf("decode response from %s: %w", path, err)
	}
	if ms := time.Since(start).Milliseconds(); ms >= 2000 {
		diag.Warn("api", "slow response", "path", path, "status", resp.StatusCode, "ms", ms)
	} else if diag.Enabled() {
		diag.Info("api", "ok", "path", path, "status", resp.StatusCode, "ms", ms)
	}
	return nil
}

func readHTTPError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	trimmed := strings.TrimSpace(string(body))
	var apiErr struct {
		Error string `json:"error"`
	}
	if len(body) > 0 && json.Unmarshal(body, &apiErr) == nil && strings.TrimSpace(apiErr.Error) != "" {
		return fmt.Errorf("api error (status %d): %s", resp.StatusCode, strings.TrimSpace(apiErr.Error))
	}
	if trimmed != "" {
		return fmt.Errorf("api error (status %d): %s", resp.StatusCode, trimmed)
	}
	return fmt.Errorf("api error (status %d)", resp.StatusCode)
}

// GetHomeCatalog fetches spotlight items, curated shelves, and featured directors.
func (c *Client) GetHomeCatalog(ctx context.Context) (*HomeCatalogResponse, error) {
	var resp HomeCatalogResponse
	if err := c.getJSON(ctx, "/api/catalog/home", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetShelf fetches a paginated curated catalog shelf by slug.
func (c *Client) GetShelf(ctx context.Context, slug string, page int) (*ShelfPayload, error) {
	if page < 1 {
		page = 1
	}
	path := fmt.Sprintf("/api/catalog/shelf/%s?page=%d", url.PathEscape(slug), page)
	var resp ShelfPayload
	if err := c.getJSON(ctx, path, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Search queries /api/search for movies, TV shows, people, or all media types.
func (c *Client) Search(ctx context.Context, query, mediaType string, page int) (*MultiSearchResponse, error) {
	q := url.Values{}
	q.Set("q", query)
	if mediaType != "" {
		q.Set("type", mediaType)
	}
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}
	var resp MultiSearchResponse
	if err := c.getJSON(ctx, "/api/search?"+q.Encode(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetMovie fetches movie details by TMDB ID.
func (c *Client) GetMovie(ctx context.Context, id int) (*MovieDetails, error) {
	var resp MovieDetails
	if err := c.getJSON(ctx, fmt.Sprintf("/api/movie/%d", id), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetTV fetches TV series details by TMDB ID.
func (c *Client) GetTV(ctx context.Context, id int) (*TVDetails, error) {
	var resp TVDetails
	if err := c.getJSON(ctx, fmt.Sprintf("/api/tv/%d", id), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetSeason fetches TV season details and episodes by TMDB TV ID and season number.
func (c *Client) GetSeason(ctx context.Context, tvID, season int) (*SeasonDetails, error) {
	var resp SeasonDetails
	if err := c.getJSON(ctx, fmt.Sprintf("/api/tv/%d/season/%d", tvID, season), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetPerson fetches person biography and grouped filmography by TMDB person ID.
func (c *Client) GetPerson(ctx context.Context, id int) (*PersonResponse, error) {
	var resp PersonResponse
	if err := c.getJSON(ctx, fmt.Sprintf("/api/person/%d", id), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetDirectors fetches the directory of featured directors from GET /api/directors.
func (c *Client) GetDirectors(ctx context.Context) ([]DirectorCard, error) {
	return c.GetDirectorsPage(ctx, "", 1)
}

// GetDirectorsPage fetches a page of directors (page 1 = curated classics &
// contemporary auteurs; page >= 2 = dynamically discovered acclaimed directors
// from TMDB) via GET /api/directors.
func (c *Client) GetDirectorsPage(ctx context.Context, era string, page int) ([]DirectorCard, error) {
	q := url.Values{}
	if era = strings.TrimSpace(era); era != "" && era != "all" {
		q.Set("era", era)
	}
	if page > 1 {
		q.Set("page", strconv.Itoa(page))
	}
	path := "/api/directors"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var results []DirectorCard
	if err := c.getJSON(ctx, path, &results); err != nil {
		return nil, err
	}
	if results == nil {
		results = []DirectorCard{}
	}
	return results, nil
}

// GetDirector fetches director profile and directed movies by TMDB person ID.
func (c *Client) GetDirector(ctx context.Context, id int) (*DirectorResponse, error) {
	var resp DirectorResponse
	if err := c.getJSON(ctx, fmt.Sprintf("/api/director/%d", id), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetMovieMagnets fetches magnet results for a movie by TMDB ID.
func (c *Client) GetMovieMagnets(ctx context.Context, id int, refresh bool) ([]MagnetResult, error) {
	path := fmt.Sprintf("/api/movie/%d/magnets", id)
	if refresh {
		path += "?refresh=1"
	}
	var results []MagnetResult
	if err := c.getJSON(ctx, path, &results); err != nil {
		return nil, err
	}
	if results == nil {
		results = []MagnetResult{}
	}
	return results, nil
}

// GetEpisodeMagnets fetches magnet results for a single TV episode by TMDB ID.
func (c *Client) GetEpisodeMagnets(ctx context.Context, tvID, season, episode int, refresh bool) ([]MagnetResult, error) {
	path := fmt.Sprintf("/api/tv/%d/season/%d/episode/%d/magnets", tvID, season, episode)
	if refresh {
		path += "?refresh=1"
	}
	var results []MagnetResult
	if err := c.getJSON(ctx, path, &results); err != nil {
		return nil, err
	}
	if results == nil {
		results = []MagnetResult{}
	}
	return results, nil
}

// GetSeasonMagnets fetches season pack magnet results by TMDB TV ID and season number.
func (c *Client) GetSeasonMagnets(ctx context.Context, tvID, season int, refresh bool) ([]MagnetResult, error) {
	path := fmt.Sprintf("/api/tv/%d/season/%d/magnets", tvID, season)
	if refresh {
		path += "?refresh=1"
	}
	var results []MagnetResult
	if err := c.getJSON(ctx, path, &results); err != nil {
		return nil, err
	}
	if results == nil {
		results = []MagnetResult{}
	}
	return results, nil
}

// GetSeasonPackMagnets fetches single-season batch pack magnet results
// from GET /api/tv/{id}/season/{season}/pack.
func (c *Client) GetSeasonPackMagnets(ctx context.Context, tvID, season int, refresh bool) ([]MagnetResult, error) {
	path := fmt.Sprintf("/api/tv/%d/season/%d/pack", tvID, season)
	if refresh {
		path += "?refresh=1"
	}
	var results []MagnetResult
	if err := c.getJSON(ctx, path, &results); err != nil {
		return nil, err
	}
	if results == nil {
		results = []MagnetResult{}
	}
	return results, nil
}

// ResolveMagnet returns a direct magnet URI immediately or resolves an Orbit /dl/... proxy link
// via GET /api/resolve-link?url=...
func (c *Client) ResolveMagnet(ctx context.Context, linkOrMagnet string) (string, error) {
	trimmed := strings.TrimSpace(linkOrMagnet)
	if trimmed == "" {
		return "", errors.New("empty magnet or link")
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "magnet:?") {
		return trimmed, nil
	}
	if !strings.HasPrefix(trimmed, "/dl/") {
		return "", fmt.Errorf("unsupported link format: %q", trimmed)
	}

	path := "/api/resolve-link?url=" + url.QueryEscape(trimmed)
	var resp struct {
		URL   string `json:"url"`
		Error string `json:"error"`
	}
	if err := c.getJSON(ctx, path, &resp); err != nil {
		return "", err
	}
	if strings.TrimSpace(resp.Error) != "" {
		return "", fmt.Errorf("resolve link error: %s", strings.TrimSpace(resp.Error))
	}
	if strings.TrimSpace(resp.URL) == "" {
		return "", errors.New("resolve link returned empty url")
	}
	return strings.TrimSpace(resp.URL), nil
}

// GetMovieSubtitles fetches available subtitle tracks for a movie by TMDB ID.
func (c *Client) GetMovieSubtitles(ctx context.Context, id int) (*SubtitleSearchResponse, error) {
	var resp SubtitleSearchResponse
	if err := c.getJSON(ctx, fmt.Sprintf("/api/subtitles/movie/%d", id), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetEpisodeSubtitles fetches available subtitle tracks for a TV episode by TMDB ID.
func (c *Client) GetEpisodeSubtitles(ctx context.Context, tvID, season, episode int) (*SubtitleSearchResponse, error) {
	path := fmt.Sprintf("/api/subtitles/tv/%d/season/%d/episode/%d", tvID, season, episode)
	var resp SubtitleSearchResponse
	if err := c.getJSON(ctx, path, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// FetchVTT downloads a WebVTT subtitle track from either a relative Orbit path (e.g. /api/subtitles/vtt?...)
// or an absolute HTTP(S) URL.
func (c *Client) FetchVTT(ctx context.Context, vttURL string) (string, error) {
	trimmed := strings.TrimSpace(vttURL)
	if trimmed == "" {
		return "", errors.New("empty vtt url")
	}

	var target string
	switch {
	case strings.HasPrefix(trimmed, "/"):
		target = c.endpoint(trimmed)
	case strings.HasPrefix(trimmed, "http://"), strings.HasPrefix(trimmed, "https://"):
		target = trimmed
	default:
		return "", fmt.Errorf("unsupported vtt url: %q", trimmed)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", fmt.Errorf("create vtt request: %w", err)
	}
	req.Header.Set("Accept", "text/vtt, text/plain;q=0.9, */*;q=0.8")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch vtt failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", readHTTPError(resp)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxVTTBodyBytes))
	if err != nil {
		return "", fmt.Errorf("read vtt body: %w", err)
	}
	return string(data), nil
}
