package handler

import (
	"encoding/base64"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/unedtamps/orbit/internal/store"
	"github.com/unedtamps/orbit/internal/subtitles"
)

const subtitleSearchCacheTTL = 7 * 24 * time.Hour

// SubtitleItem represents a single available subtitle track with its Orbit WebVTT proxy URL.
type SubtitleItem struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Language string `json:"language"`
	Display  string `json:"display"`
	FileName string `json:"file_name,omitempty"`
	IsHI     bool   `json:"is_hi"`
	VTTURL   string `json:"vtt_url"`
}

// SubtitleSearchResponse is returned by movie and TV episode subtitle search endpoints.
type SubtitleSearchResponse struct {
	Enabled   bool           `json:"enabled"`
	Subtitles []SubtitleItem `json:"subtitles"`
}

// SubtitleHandler serves subtitle search results and proxied WebVTT tracks via Wyzie Subs,
// backed by SQLite so search listings and downloaded VTT files survive restarts and protect daily API quota.
type SubtitleHandler struct {
	client *subtitles.Client
	store  *store.Store
}

// NewSubtitleHandler creates a SubtitleHandler backed by Wyzie Subs and SQLite.
func NewSubtitleHandler(client *subtitles.Client, s *store.Store) *SubtitleHandler {
	return &SubtitleHandler{
		client: client,
		store:  s,
	}
}

// GetMovieSubtitles godoc
//
//	@Summary		Get Movie Subtitles by TMDB ID
//	@Description	Fetch available subtitle tracks for a movie via Wyzie Subs, ranked with English and Indonesian first. Results are cached in SQLite for 7 days to preserve API quota.
//	@Tags			subtitles
//	@Produce		json
//	@Param			id			path	int		true	"TMDB Movie ID (e.g. 27205 for Inception)"
//	@Param			language	query	string	false	"Optional comma-separated ISO-639-1 language filter (e.g. en,id)"
//	@Param			refresh		query	string	false	"Set to 1 to bypass SQLite cache and fetch fresh tracks"
//	@Success		200			{object}	SubtitleSearchResponse
//	@Failure		400			{object}	map[string]string
//	@Failure		502			{object}	map[string]string
//	@Router			/api/subtitles/movie/{id} [get]
func (h *SubtitleHandler) GetMovieSubtitles(w http.ResponseWriter, r *http.Request) {
	tmdbID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil || tmdbID <= 0 {
		writeJSONError(w, "invalid movie id", http.StatusBadRequest)
		return
	}
	h.serveSearch(w, r, subtitles.Query{
		TMDBID:    tmdbID,
		Languages: r.URL.Query().Get("language"),
	})
}

// GetEpisodeSubtitles godoc
//
//	@Summary		Get TV Episode Subtitles by TMDB ID
//	@Description	Fetch available subtitle tracks for a specific TV episode via Wyzie Subs, cached in SQLite for 7 days.
//	@Tags			subtitles
//	@Produce		json
//	@Param			id			path	int		true	"TMDB TV Show ID (e.g. 95396 for Severance)"
//	@Param			season		path	int		true	"Season number (e.g. 1)"
//	@Param			episode		path	int		true	"Episode number (e.g. 1)"
//	@Param			language	query	string	false	"Optional comma-separated ISO-639-1 language filter (e.g. en,id)"
//	@Param			refresh		query	string	false	"Set to 1 to bypass SQLite cache and fetch fresh tracks"
//	@Success		200			{object}	SubtitleSearchResponse
//	@Failure		400			{object}	map[string]string
//	@Failure		502			{object}	map[string]string
//	@Router			/api/subtitles/tv/{id}/season/{season}/episode/{episode} [get]
func (h *SubtitleHandler) GetEpisodeSubtitles(w http.ResponseWriter, r *http.Request) {
	tmdbID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil || tmdbID <= 0 {
		writeJSONError(w, "invalid tv id", http.StatusBadRequest)
		return
	}
	season, err := strconv.Atoi(chi.URLParam(r, "season"))
	if err != nil || season <= 0 {
		writeJSONError(w, "invalid season number", http.StatusBadRequest)
		return
	}
	episode, err := strconv.Atoi(chi.URLParam(r, "episode"))
	if err != nil || episode <= 0 {
		writeJSONError(w, "invalid episode number", http.StatusBadRequest)
		return
	}
	h.serveSearch(w, r, subtitles.Query{
		TMDBID:    tmdbID,
		Season:    season,
		Episode:   episode,
		Languages: r.URL.Query().Get("language"),
	})
}

func (h *SubtitleHandler) serveSearch(w http.ResponseWriter, r *http.Request, q subtitles.Query) {
	if h.client == nil || !h.client.Enabled() {
		writeJSON(w, SubtitleSearchResponse{Enabled: false, Subtitles: []SubtitleItem{}})
		return
	}

	ctx := r.Context()
	refresh := r.URL.Query().Get("refresh") == "1"

	if !refresh && h.store != nil {
		if cached, ok, err := h.store.GetSubtitleSearch(ctx, q.TMDBID, q.Season, q.Episode, q.Languages, subtitleSearchCacheTTL); err != nil {
			log.Printf("Subtitle search cache read error (tmdb=%d s%de%d): %v", q.TMDBID, q.Season, q.Episode, err)
		} else if ok {
			w.Header().Set("X-Orbit-Cache", "HIT")
			writeJSON(w, SubtitleSearchResponse{Enabled: true, Subtitles: tracksToItems(cached)})
			return
		}
	}

	tracks, err := h.client.Search(ctx, q)
	if err != nil {
		log.Printf("Subtitle search failed (tmdb=%d s%de%d): %v", q.TMDBID, q.Season, q.Episode, err)
		if h.store != nil {
			if stale, ok, sErr := h.store.GetSubtitleSearch(ctx, q.TMDBID, q.Season, q.Episode, q.Languages, 0); sErr == nil && ok {
				w.Header().Set("X-Orbit-Cache", "STALE")
				writeJSON(w, SubtitleSearchResponse{Enabled: true, Subtitles: tracksToItems(stale)})
				return
			}
		}
		writeJSONError(w, "Failed to fetch subtitles", http.StatusBadGateway)
		return
	}

	if h.store != nil && len(tracks) > 0 {
		if err := h.store.SaveSubtitleSearch(ctx, q.TMDBID, q.Season, q.Episode, q.Languages, tracks); err != nil {
			log.Printf("Subtitle search cache save error (tmdb=%d s%de%d): %v", q.TMDBID, q.Season, q.Episode, err)
		}
	}

	w.Header().Set("X-Orbit-Cache", "MISS")
	writeJSON(w, SubtitleSearchResponse{Enabled: true, Subtitles: tracksToItems(tracks)})
}

func tracksToItems(tracks []subtitles.Track) []SubtitleItem {
	items := make([]SubtitleItem, 0, len(tracks))
	for _, t := range tracks {
		encoded := base64.RawURLEncoding.EncodeToString([]byte(t.URL))
		vttURL := "/api/subtitles/vtt?u=" + url.QueryEscape(encoded)
		if strings.TrimSpace(t.ID) != "" {
			vttURL += "&id=" + url.QueryEscape(t.ID)
		}
		items = append(items, SubtitleItem{
			ID:       t.ID,
			Label:    t.Label,
			Language: t.Language,
			Display:  t.Display,
			FileName: t.FileName,
			IsHI:     t.IsHearingImpaired,
			VTTURL:   vttURL,
		})
	}
	return items
}

// ProxyVTT godoc
//
//	@Summary		Download Normalized Subtitle Track (WebVTT or SRT)
//	@Description	Downloads a subtitle track from the vtt_url returned by the subtitle search endpoints, caches it permanently in SQLite, optionally shifts cue timestamps backward by offset seconds, and serves it as WebVTT (default) or SubRip SRT (format=srt) with optional attachment download headers.
//	@Tags			subtitles
//	@Produce		plain
//	@Param			u			query	string	true	"Base64url-encoded Wyzie subtitle URL (from search vtt_url)"
//	@Param			id			query	string	false	"Stable subtitle track ID used as SQLite cache key"
//	@Param			offset		query	number	false	"Optional timestamp offset in seconds to subtract from all cues"
//	@Param			format		query	string	false	"Output format: vtt (default) or srt"
//	@Param			download	query	string	false	"Set to 1 to force file download (Content-Disposition: attachment)"
//	@Param			name		query	string	false	"Optional base filename when download=1"
//	@Success		200			{string}	string	"Subtitle content (text/vtt or application/x-subrip)"
//	@Failure		400			{string}	string
//	@Failure		502			{string}	string
//	@Failure		503			{string}	string
//	@Router			/api/subtitles/vtt [get]
func (h *SubtitleHandler) ProxyVTT(w http.ResponseWriter, r *http.Request) {
	if h.client == nil || !h.client.Enabled() {
		http.Error(w, "Subtitles are not configured", http.StatusServiceUnavailable)
		return
	}
	rawEncoded := strings.TrimSpace(r.URL.Query().Get("u"))
	if rawEncoded == "" {
		http.Error(w, "u parameter is required", http.StatusBadRequest)
		return
	}
	decoded, err := base64.RawURLEncoding.DecodeString(rawEncoded)
	if err != nil {
		http.Error(w, "invalid u parameter", http.StatusBadRequest)
		return
	}
	targetURL := string(decoded)
	cacheKey := stableVTTCacheKey(r.URL.Query().Get("id"), targetURL)

	var offset float64
	if rawOff := strings.TrimSpace(r.URL.Query().Get("offset")); rawOff != "" {
		if parsed, err := strconv.ParseFloat(rawOff, 64); err == nil && parsed > 0 {
			offset = parsed
		}
	}

	ctx := r.Context()
	var (
		vtt    string
		cached bool
	)
	if h.store != nil {
		if got, ok, err := h.store.GetSubtitleVTT(ctx, cacheKey); err != nil {
			log.Printf("Subtitle VTT cache read error (key=%s): %v", cacheKey, err)
		} else if ok {
			vtt = got
			cached = true
		}
	}

	if !cached {
		fetched, err := h.client.FetchVTT(ctx, targetURL)
		if err != nil {
			log.Printf("Subtitle VTT fetch failed: %v", err)
			http.Error(w, "Failed to load subtitle track", http.StatusBadGateway)
			return
		}
		vtt = fetched
		if h.store != nil {
			if err := h.store.SaveSubtitleVTT(ctx, cacheKey, vtt); err != nil {
				log.Printf("Subtitle VTT cache save error (key=%s): %v", cacheKey, err)
			}
		}
	}

	if offset > 0 {
		vtt = subtitles.ShiftVTT(vtt, offset)
	}

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	ext := "vtt"
	contentType := "text/vtt; charset=utf-8"
	out := vtt
	if format == "srt" {
		ext = "srt"
		contentType = "application/x-subrip; charset=utf-8"
		out = subtitles.VTTToSRT(vtt)
	}

	if cached {
		w.Header().Set("X-Orbit-Cache", "HIT")
	} else {
		w.Header().Set("X-Orbit-Cache", "MISS")
	}
	if r.URL.Query().Get("download") == "1" {
		fname := sanitizeSubtitleFilename(r.URL.Query().Get("name"), ext)
		w.Header().Set("Content-Disposition", `attachment; filename="`+fname+`"`)
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write([]byte(out))
}

func sanitizeSubtitleFilename(name, ext string) string {
	s := strings.TrimSpace(name)
	for _, suf := range []string{".srt", ".vtt", ".ass", ".ssa"} {
		if strings.HasSuffix(strings.ToLower(s), suf) {
			s = s[:len(s)-len(suf)]
			break
		}
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._-")
	if out == "" {
		out = "subtitle"
	}
	if len(out) > 100 {
		out = out[:100]
	}
	return out + "." + ext
}

// stableVTTCacheKey strips volatile Wyzie signature tokens (&tok=...) so the same track
// hits SQLite across restarts even after Wyzie rotates download tokens.
func stableVTTCacheKey(trackID, rawURL string) string {
	if id := strings.TrimSpace(trackID); id != "" {
		return "id:" + id
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return rawURL
	}
	q := u.Query()
	q.Del("tok")
	u.RawQuery = q.Encode()
	return u.String()
}
