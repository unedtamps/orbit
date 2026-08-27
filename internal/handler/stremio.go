package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/unedtamps/orbit/internal/fetcher"
	"github.com/unedtamps/orbit/internal/tmdb"
	jackett "github.com/webtor-io/go-jackett"
)

type StremioHandler struct {
	fetcher *fetcher.Fetcher
	tmdb    *tmdb.Client
	hostURL string
}

func NewStremioHandler(f *fetcher.Fetcher, tm *tmdb.Client, hostURL string) *StremioHandler {
	return &StremioHandler{fetcher: f, tmdb: tm, hostURL: hostURL}
}

type StremioManifest struct {
	ID            string                 `json:"id"`
	Version       string                 `json:"version"`
	Name          string                 `json:"name"`
	Description   string                 `json:"description"`
	Resources     []string               `json:"resources"`
	Types         []string               `json:"types"`
	IdPrefixes    []string               `json:"idPrefixes"`
	Catalogs      []stremioCatalog       `json:"catalogs"`
	BehaviorHints *stremioBehaviorHints `json:"behaviorHints,omitempty"`
}

type stremioManifest = StremioManifest

type stremioCatalog struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

type stremioBehaviorHints struct {
	Configurable          bool `json:"configurable"`
	ConfigurationRequired bool `json:"configurationRequired"`
}

type StremioStream struct {
	Name          string              `json:"name"`
	Title         string              `json:"title"`
	InfoHash      string              `json:"infoHash,omitempty"`
	FileIdx       *int                `json:"fileIdx,omitempty"`
	Sources       []string            `json:"sources,omitempty"`
	URL           string              `json:"url,omitempty"`
	BehaviorHints *stremioStreamHints `json:"behaviorHints,omitempty"`
}

type stremioStreamHints struct {
	BingeGroup string `json:"bingeGroup,omitempty"`
}

type StremioStreamsResponse struct {
	Streams []StremioStream `json:"streams"`
}

type stremioStreamsResponse = StremioStreamsResponse

// Manifest godoc
// @Summary Stremio addon manifest
// @Description Stremio addon manifest for Orbit - install via http://host:port/stremio/manifest.json
// @Tags stremio
// @Produce json
// @Success 200 {object} StremioManifest
// @Router /stremio/manifest.json [get]
func (h *StremioHandler) Manifest(w http.ResponseWriter, r *http.Request) {
	manifest := stremioManifest{
		ID:          "org.orbit.stremio",
		Version:     "1.0.0",
		Name:        "Orbit",
		Description: "Orbit torrent search via Jackett with filtering",
		Resources:   []string{"stream"},
		Types:       []string{"movie", "series"},
		IdPrefixes:  []string{"tt"},
		Catalogs:    []stremioCatalog{},
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(manifest)
}

// StreamMovie godoc
// @Summary Stremio movie streams (magnet)
// @Description Get Stremio streams for movie by IMDb ID. Resolves via TMDB find, searches Jackett with Orbit filtering, returns infoHash (magnet) or url (torrent file) streams. Use to test full magnet: check streams[].infoHash vs streams[].url
// @Tags stremio
// @Produce json
// @Param id path string true "IMDb ID (e.g. tt0137523 for Fight Club)"
// @Success 200 {object} StremioStreamsResponse
// @Failure 400 {object} map[string]string
// @Failure 502 {object} map[string]string
// @Router /stremio/stream/movie/{id} [get]
func (h *StremioHandler) StreamMovie(w http.ResponseWriter, r *http.Request) {
	idParam := chi.URLParam(r, "id")
	imdbID := strings.TrimSuffix(idParam, ".json")
	if imdbID == "" {
		imdbID = r.URL.Query().Get("id")
	}
	if imdbID == "" {
		writeJSONError(w, "id parameter is required (tt...)", http.StatusBadRequest)
		return
	}
	if !strings.HasPrefix(imdbID, "tt") {
		writeJSONError(w, "invalid imdb id, must start with tt", http.StatusBadRequest)
		return
	}

	findRes, err := h.tmdb.FindByIMDB(imdbID)
	if err != nil {
		log.Printf("Stremio FindByIMDB error for %s: %v", imdbID, err)
		writeJSONError(w, "failed to resolve imdb id via TMDB", http.StatusBadGateway)
		return
	}

	var title, year string
	if len(findRes.MovieResults) > 0 {
		title = findRes.MovieResults[0].Title
		if title == "" {
			title = findRes.MovieResults[0].Name
		}
		year = extractYear(findRes.MovieResults[0].ReleaseDate)
		if year == "" {
			year = extractYear(findRes.MovieResults[0].FirstAirDate)
		}
	} else if len(findRes.TVResults) > 0 {
		title = findRes.TVResults[0].Name
		if title == "" {
			title = findRes.TVResults[0].Title
		}
		year = extractYear(findRes.TVResults[0].FirstAirDate)
		if year == "" {
			year = extractYear(findRes.TVResults[0].ReleaseDate)
		}
	} else {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(stremioStreamsResponse{Streams: []StremioStream{}})
		return
	}

	if title == "" {
		writeJSONError(w, "could not resolve title for imdb id", http.StatusNotFound)
		return
	}

	results, err := searchMovieMagnets(r.Context(), h.fetcher, title, year)
	if err != nil {
		log.Printf("Stremio movie search error for %q (%s): %v", title, year, err)
		writeJSONError(w, "failed to search torrents", http.StatusInternalServerError)
		return
	}

	streams := h.resultsToStremioStreams(r.Context(), results, r)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(stremioStreamsResponse{Streams: streams})
}

// StreamSeries godoc
// @Summary Stremio series streams (magnet)
// @Description Get Stremio streams for series by IMDb ID:season:episode. Returns filtered streams, check full magnet via infoHash presence.
// @Tags stremio
// @Produce json
// @Param id path string true "IMDb ID with season:episode (e.g. tt9813792:1:1 for From S01E01)"
// @Success 200 {object} StremioStreamsResponse
// @Failure 400 {object} map[string]string
// @Router /stremio/stream/series/{id} [get]
func (h *StremioHandler) StreamSeries(w http.ResponseWriter, r *http.Request) {
	idParam := chi.URLParam(r, "id")
	rawID := strings.TrimSuffix(idParam, ".json")
	if rawID == "" {
		rawID = r.URL.Query().Get("id")
	}
	if rawID == "" {
		writeJSONError(w, "id parameter is required (tt...:season:episode)", http.StatusBadRequest)
		return
	}

	imdbID, season, episode, err := parseStremioSeriesID(rawID)
	if err != nil {
		writeJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	findRes, err := h.tmdb.FindByIMDB(imdbID)
	if err != nil {
		log.Printf("Stremio FindByIMDB error for %s: %v", imdbID, err)
		writeJSONError(w, "failed to resolve imdb id via TMDB", http.StatusBadGateway)
		return
	}

	var showName string
	var episodeTitle string
	if len(findRes.TVResults) > 0 {
		showName = findRes.TVResults[0].Name
		if showName == "" {
			showName = findRes.TVResults[0].Title
		}
		tvID := findRes.TVResults[0].ID
		if tvID != 0 {
			seasonNum := parseSeasonEpisodeNum(season)
			if seasonDetails, err := h.tmdb.GetSeasonDetails(tvID, seasonNum); err == nil {
				epNum := parseSeasonEpisodeNum(episode)
				for _, ep := range seasonDetails.Episodes {
					if ep.EpisodeNumber == epNum {
						episodeTitle = ep.Name
						break
					}
				}
			}
		}
	} else if len(findRes.MovieResults) > 0 {
		showName = findRes.MovieResults[0].Title
		if showName == "" {
			showName = findRes.MovieResults[0].Name
		}
	} else {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(stremioStreamsResponse{Streams: []StremioStream{}})
		return
	}

	if showName == "" {
		writeJSONError(w, "could not resolve show name for imdb id", http.StatusNotFound)
		return
	}

	results, err := searchEpisodeMagnets(r.Context(), h.fetcher, showName, season, episode, episodeTitle)
	if err != nil {
		log.Printf("Stremio series search error for %q %s:%s: %v", showName, season, episode, err)
		writeJSONError(w, "failed to search torrents", http.StatusInternalServerError)
		return
	}

	streams := h.resultsToStremioStreams(r.Context(), results, r)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(stremioStreamsResponse{Streams: streams})
}

// MagnetMoviesJSON godoc
// @Summary Dev magnet movies (Stremio format)
// @Description Dev endpoint with title/year directly, same filter as Stremio, returns {streams:[]} to test full magnet. Example: /api/magnet/movies?title=Fight%20Club&year=1999
// @Tags magnet
// @Produce json
// @Param title query string true "Movie title"
// @Param year query string false "Release year (YYYY)"
// @Success 200 {object} StremioStreamsResponse
// @Router /api/magnet/movies [get]
func (h *StremioHandler) MagnetMoviesJSON(w http.ResponseWriter, r *http.Request) {
	title := r.URL.Query().Get("title")
	year := r.URL.Query().Get("year")
	if title == "" {
		writeJSONError(w, "title parameter is required", http.StatusBadRequest)
		return
	}
	results, err := searchMovieMagnets(r.Context(), h.fetcher, title, year)
	if err != nil {
		log.Printf("Magnet movies JSON error for %q %s: %v", title, year, err)
		writeJSONError(w, "failed to search torrents", http.StatusInternalServerError)
		return
	}
	streams := h.resultsToStremioStreams(r.Context(), results, r)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(stremioStreamsResponse{Streams: streams})
}

// MagnetTVJSON godoc
// @Summary Dev magnet TV (Stremio format)
// @Description Dev endpoint with show name/season/episode directly, same filter, returns {streams:[]} to test full magnet vs url.
// @Tags magnet
// @Produce json
// @Param name query string true "Show name"
// @Param season query string true "Season (01)"
// @Param episode query string true "Episode (01)"
// @Param title query string false "Episode title"
// @Success 200 {object} StremioStreamsResponse
// @Router /api/magnet/tv [get]
func (h *StremioHandler) MagnetTVJSON(w http.ResponseWriter, r *http.Request) {
	showName := r.URL.Query().Get("name")
	season := r.URL.Query().Get("season")
	episode := r.URL.Query().Get("episode")
	episodeTitle := r.URL.Query().Get("title")
	if showName == "" || season == "" || episode == "" {
		writeJSONError(w, "name, season, and episode parameters are required", http.StatusBadRequest)
		return
	}
	results, err := searchEpisodeMagnets(r.Context(), h.fetcher, showName, season, episode, episodeTitle)
	if err != nil {
		log.Printf("Magnet TV JSON error for %q %s:%s: %v", showName, season, episode, err)
		writeJSONError(w, "failed to search torrents", http.StatusInternalServerError)
		return
	}
	streams := h.resultsToStremioStreams(r.Context(), results, r)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(stremioStreamsResponse{Streams: streams})
}

func parseStremioSeriesID(raw string) (imdbID, season, episode string, err error) {
	parts := strings.Split(raw, ":")
	if len(parts) != 3 {
		return "", "", "", fmt.Errorf("invalid series id format, expected tt...:season:episode")
	}
	imdbID = parts[0]
	season = parts[1]
	episode = parts[2]
	if !strings.HasPrefix(imdbID, "tt") {
		return "", "", "", fmt.Errorf("invalid imdb id, must start with tt")
	}
	if len(season) == 1 {
		season = "0" + season
	}
	if len(episode) == 1 {
		episode = "0" + episode
	}
	return imdbID, season, episode, nil
}

func parseSeasonEpisodeNum(s string) int {
	n := 0
	for _, ch := range s {
		if ch >= '0' && ch <= '9' {
			n = n*10 + int(ch-'0')
		}
	}
	return n
}

func extractYear(dateStr string) string {
	if len(dateStr) >= 4 {
		return dateStr[:4]
	}
	return ""
}

var magnetInfoHashRe = regexp.MustCompile(`(?i)xt=urn:btih:([0-9a-f]{40}|[0-9a-z]{32})`)

func extractInfoHash(magnet string) string {
	if magnet == "" {
		return ""
	}
	m := magnetInfoHashRe.FindStringSubmatch(magnet)
	if len(m) >= 2 {
		return strings.ToLower(m[1])
	}
	return ""
}

func extractTrackers(magnet string) []string {
	if magnet == "" {
		return nil
	}
	u, err := url.Parse(magnet)
	if err == nil {
		if trs := u.Query()["tr"]; len(trs) > 0 {
			seen := make(map[string]struct{})
			var out []string
			for _, t := range trs {
				if _, ok := seen[t]; !ok {
					seen[t] = struct{}{}
					out = append(out, t)
				}
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	parts := strings.Split(magnet, "&")
	var trs []string
	for _, p := range parts {
		if strings.HasPrefix(p, "tr=") {
			v, _ := url.QueryUnescape(strings.TrimPrefix(p, "tr="))
			if v != "" {
				trs = append(trs, v)
			}
		}
	}
	seen := make(map[string]struct{})
	var out []string
	for _, t := range trs {
		if _, ok := seen[t]; !ok {
			seen[t] = struct{}{}
			out = append(out, t)
		}
	}
	return out
}

func detectQuality(title string) string {
	lower := strings.ToLower(title)
	has4k := strings.Contains(lower, "2160p") || strings.Contains(lower, "4k") || strings.Contains(lower, "uhd")
	hasHDR := strings.Contains(lower, "hdr")
	if has4k {
		if hasHDR {
			return "4K HDR"
		}
		return "4K"
	}
	if strings.Contains(lower, "1080p") {
		return "1080p"
	}
	if strings.Contains(lower, "720p") {
		return "720p"
	}
	if strings.Contains(lower, "480p") {
		return "480p"
	}
	return "SD"
}

func formatSizeStremio(bytes uint64) string {
	if bytes == 0 {
		return "0 B"
	}
	sizes := []string{"B", "KB", "MB", "GB", "TB"}
	fbytes := float64(bytes)
	var i int
	for i = 0; i < len(sizes)-1 && fbytes >= 1024; i++ {
		fbytes /= 1024
	}
	return fmt.Sprintf("%.2f %s", fbytes, sizes[i])
}

func buildAbsoluteProxyURL(hostURL, reqHost, proxyPath string) string {
	if strings.HasPrefix(proxyPath, "http://") || strings.HasPrefix(proxyPath, "https://") {
		return proxyPath
	}
	base := strings.TrimSuffix(hostURL, "/")
	if base == "" || base == "http://localhost:9999" {
		if reqHost != "" {
			scheme := "http://"
			if strings.HasPrefix(hostURL, "https://") {
				scheme = "https://"
			}
			base = scheme + reqHost
		}
	}
	if !strings.HasPrefix(proxyPath, "/") {
		proxyPath = "/" + proxyPath
	}
	return base + proxyPath
}

func decodeProxyMagnet(path string) string {
	candidates := []string{path}
	padded := path
	switch len(path) % 4 {
	case 2:
		padded += "=="
	case 3:
		padded += "="
	}
	if padded != path {
		candidates = append(candidates, padded)
	}
	for _, cand := range candidates {
		for _, dec := range []func(string) ([]byte, error){
			func(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) },
			func(s string) ([]byte, error) { return base64.RawStdEncoding.DecodeString(s) },
			func(s string) ([]byte, error) { return base64.URLEncoding.DecodeString(s) },
			func(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) },
		} {
			if b, err := dec(cand); err == nil {
				decoded := string(b)
				if strings.HasPrefix(strings.ToLower(decoded), "magnet:?") {
					return decoded
				}
			}
		}
	}
	return ""
}

func extractMagnetFromProxyLink(proxyLink string) string {
	parsed, err := url.Parse(proxyLink)
	if err != nil {
		return ""
	}
	path := parsed.Query().Get("path")
	if path == "" {
		return ""
	}
	if decoded := decodeProxyMagnet(path); decoded != "" {
		return decoded
	}
	if strings.HasPrefix(strings.ToLower(path), "magnet:?") {
		return path
	}
	return ""
}

func (h *StremioHandler) resolveProxyLink(ctx context.Context, proxyLink string) string {
	if cached, ok := getCachedMagnet(proxyLink); ok {
		return cached
	}
	parsed, err := url.Parse(proxyLink)
	if err != nil {
		return ""
	}
	path := parsed.Query().Get("path")
	file := parsed.Query().Get("file")
	if path == "" {
		return ""
	}
	tracker := ""
	pathParts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(pathParts) >= 2 && pathParts[0] == "dl" {
		tracker = pathParts[1]
	} else {
		return ""
	}

	jackettURL := fmt.Sprintf("%s/dl/%s/?jackett_apikey=%s&path=%s", h.fetcher.APIURL(), tracker, h.fetcher.APIKey(), path)
	if file != "" {
		jackettURL += "&file=" + url.QueryEscape(file)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, jackettURL, nil)
	if err != nil {
		return ""
	}
	var magnetURL string
	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if loc := req.URL.String(); strings.HasPrefix(strings.ToLower(loc), "magnet:?") {
				magnetURL = loc
			}
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil && magnetURL == "" {
		// CheckRedirect with ErrUseLastResponse may return error with magnetURL captured via via
		// Try to get Location header instead
		return ""
	}
	if resp != nil {
		defer resp.Body.Close()
		if loc := resp.Header.Get("Location"); loc != "" && strings.HasPrefix(strings.ToLower(loc), "magnet:?") {
			setCachedMagnet(proxyLink, loc)
			return loc
		}
		if magnetURL != "" {
			setCachedMagnet(proxyLink, magnetURL)
			return magnetURL
		}
	}
	return ""
}

func resultToStremioStream(ctx context.Context, h *StremioHandler, res jackett.Result, req *http.Request) *StremioStream {
	var magnetToUse string
	var infoHash string
	var trackers []string

	if res.MagnetURI != "" {
		magnetToUse = res.MagnetURI
		infoHash = res.InfoHash
		if infoHash == "" {
			infoHash = extractInfoHash(magnetToUse)
		}
		if infoHash != "" {
			trackers = extractTrackers(magnetToUse)
		}
	}

	if infoHash == "" && res.Link != "" {
		if strings.HasPrefix(strings.ToLower(res.Link), "magnet:?") {
			magnetToUse = res.Link
			infoHash = extractInfoHash(magnetToUse)
			if infoHash == "" {
				infoHash = res.InfoHash
			}
			if infoHash != "" {
				trackers = extractTrackers(magnetToUse)
			}
		}
	}

	if infoHash == "" && strings.HasPrefix(res.Link, "/dl/") {
		if proxyMagnet := extractMagnetFromProxyLink(res.Link); proxyMagnet != "" {
			setCachedMagnet(res.Link, proxyMagnet)
			infoHash = extractInfoHash(proxyMagnet)
			if infoHash == "" {
				infoHash = res.InfoHash
			}
			if infoHash != "" {
				trackers = extractTrackers(proxyMagnet)
				magnetToUse = proxyMagnet
			}
		}
		if infoHash == "" {
			if magnet := h.resolveProxyLink(ctx, res.Link); magnet != "" {
				infoHash = extractInfoHash(magnet)
				if infoHash == "" {
					infoHash = res.InfoHash
				}
				if infoHash != "" {
					trackers = extractTrackers(magnet)
					magnetToUse = magnet
				}
			} else if res.InfoHash != "" {
				infoHash = res.InfoHash
			} else {
				// Could not resolve proxy magnet and no InfoHash — likely magnet torrent that needs DHT
				// Don't return url that will 302 to magnet and break Stremio http client
				// Drop this result (return nil below) instead of broken url
				return nil
			}
		}
	} else if infoHash == "" && res.InfoHash != "" && strings.HasPrefix(res.Link, "/dl/") {
		infoHash = res.InfoHash
	}

	quality := detectQuality(res.Title)
	sizeStr := formatSizeStremio(res.Size)
	provider := res.Tracker
	if provider == "" {
		provider = "Unknown"
	}
	titleStr := fmt.Sprintf("%s\n👤 %d | 💾 %s | %s", res.Title, res.Seeders, sizeStr, provider)
	nameStr := fmt.Sprintf("Orbit\n%s", quality)
	bingeGroup := fmt.Sprintf("orbit-%s", strings.ToLower(quality))

	// fileIdx: only set for single-file torrents, for multi-file let Stremio choose (avoid playback error on wrong file)
	var fileIdx *int
	if res.Files == 1 {
		idx := 0
		fileIdx = &idx
	}

	if infoHash != "" {
		sources := trackers
		if len(sources) == 0 {
			sources = []string{"tracker:udp://tracker.opentrackr.org:1337/announce"}
		}
		return &StremioStream{
			Name:          nameStr,
			Title:         titleStr,
			InfoHash:      strings.ToLower(infoHash),
			FileIdx:       fileIdx,
			Sources:       sources,
			BehaviorHints: &stremioStreamHints{BingeGroup: bingeGroup},
		}
	}

	if res.Link != "" && strings.HasPrefix(res.Link, "/dl/") {
		absURL := buildAbsoluteProxyURL(h.hostURL, reqHost(req), res.Link)
		return &StremioStream{
			Name:          nameStr,
			Title:         titleStr,
			URL:           absURL,
			BehaviorHints: &stremioStreamHints{BingeGroup: bingeGroup},
		}
	}

	if res.Link != "" && (strings.HasPrefix(res.Link, "http://") || strings.HasPrefix(res.Link, "https://")) {
		return &StremioStream{
			Name:          nameStr,
			Title:         titleStr,
			URL:           res.Link,
			BehaviorHints: &stremioStreamHints{BingeGroup: bingeGroup},
		}
	}

	return nil
}

func reqHost(r *http.Request) string {
	if r != nil {
		return r.Host
	}
	return ""
}

func (h *StremioHandler) resultsToStremioStreams(ctx context.Context, results []jackett.Result, r *http.Request) []StremioStream {
	type indexedStream struct {
		idx    int
		stream *StremioStream
	}
	// Stremio only: cap seed >=5 to reduce Jackett load, keep top 20 seeders order then group via bingeGroup
	var filtered []jackett.Result
	for _, res := range results {
		if res.Seeders >= 5 {
			filtered = append(filtered, res)
		}
	}
	results = filtered
	limit := 40
	if len(results) < limit {
		limit = len(results)
	}
	candidates := results[:limit]

	ch := make(chan indexedStream, len(candidates))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 10)

	httpReq := r
	for i, res := range candidates {
		wg.Add(1)
		go func(idx int, jr jackett.Result) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			ctx2, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			stream := resultToStremioStream(ctx2, h, jr, httpReq)
			ch <- indexedStream{idx: idx, stream: stream}
		}(i, res)
	}

	go func() {
		wg.Wait()
		close(ch)
	}()

	tmp := make([]*StremioStream, len(candidates))
	for is := range ch {
		tmp[is.idx] = is.stream
	}

	var streams []StremioStream
	for _, s := range tmp {
		if s != nil {
			streams = append(streams, *s)
		}
		if len(streams) >= 20 {
			break
		}
	}
	if streams == nil {
		streams = []StremioStream{}
	}
	return streams
}
