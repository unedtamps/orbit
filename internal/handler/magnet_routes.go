package handler

import (
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/unedtamps/orbit/internal/fetcher"
	"github.com/unedtamps/orbit/internal/filter"
	"github.com/unedtamps/orbit/internal/store"
	"github.com/unedtamps/orbit/pkg/jacket"
)

type MagnetResultsView struct {
	Results    []jacket.Result
	FromCache  bool
	UpdatedAt  time.Time
	RefreshURL string
}

type MagnetHandler struct {
	fetcher  *fetcher.Fetcher
	store    *store.Store
	cacheTTL time.Duration
	template *template.Template
}

func NewMagnetHandler(f *fetcher.Fetcher, s *store.Store, cacheTTL time.Duration, tmpl *template.Template) *MagnetHandler {
	return &MagnetHandler{
		fetcher:  f,
		store:    s,
		cacheTTL: cacheTTL,
		template: tmpl,
	}
}

func (h *MagnetHandler) GetMovieMagnets(w http.ResponseWriter, r *http.Request) {
	title := r.URL.Query().Get("title")
	yearStr := r.URL.Query().Get("year")
	imdbID := r.URL.Query().Get("imdb_id")
	originalTitle := r.URL.Query().Get("original_title")
	if title == "" && imdbID == "" {
		http.Error(w, "title or imdb_id parameter is required", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	tmdbID, _ := strconv.Atoi(chi.URLParam(r, "id"))
	refresh := r.URL.Query().Get("refresh") == "1"
	key := store.LookupKey{MediaType: store.MediaTypeMovie, TMDBID: tmdbID}

	if !refresh && h.store != nil && tmdbID > 0 {
		if cached, err := h.store.Get(ctx, key, h.cacheTTL); err != nil {
			log.Printf("Magnet cache read error (movie tmdb=%d): %v", tmdbID, err)
		} else if cached.Found {
			log.Printf("Magnet cache HIT (movie tmdb=%d, %d results)", tmdbID, len(cached.Results))
			h.writeResults(w, MagnetResultsView{
				Results:    cached.Results,
				FromCache:  true,
				UpdatedAt:  cached.FetchedAt,
				RefreshURL: buildRefreshURL(r.URL),
			})
			return
		}
	}

	log.Printf("Magnet movie search (Jackett): tmdb=%d title=%q year=%q imdb_id=%q", tmdbID, title, yearStr, imdbID)
	results, err := h.fetcher.FetchMovieByMetadata(ctx, fetcher.MovieSearchParams{
		Title:         title,
		OriginalTitle: originalTitle,
		Year:          yearStr,
		IMDbID:        imdbID,
	})
	if err != nil {
		log.Printf("Magnet search error: %v", err)
		if h.store != nil && tmdbID > 0 {
			if stale, sErr := h.store.Get(ctx, key, 0); sErr == nil && stale.Found {
				log.Printf("Serving stale cached magnets for movie tmdb=%d (%d results)", tmdbID, len(stale.Results))
				h.writeResults(w, MagnetResultsView{
					Results:    stale.Results,
					FromCache:  true,
					UpdatedAt:  stale.FetchedAt,
					RefreshURL: buildRefreshURL(r.URL),
				})
				return
			}
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	var year int
	if len(yearStr) >= 4 {
		year, _ = strconv.Atoi(yearStr[:4])
	}
	results = filter.MatchMovies(results, filter.MovieQuery{
		Title:         title,
		OriginalTitle: originalTitle,
		Year:          year,
		IMDbID:        imdbID,
	})

	if h.store != nil && tmdbID > 0 && len(results) > 0 {
		if err := h.store.Save(ctx, key, store.Metadata{Title: title, IMDbID: imdbID}, results); err != nil {
			log.Printf("Magnet cache save error (movie tmdb=%d): %v", tmdbID, err)
		}
	}

	h.writeResults(w, MagnetResultsView{
		Results:    results,
		FromCache:  false,
		UpdatedAt:  time.Now().UTC(),
		RefreshURL: buildRefreshURL(r.URL),
	})
}

func (h *MagnetHandler) GetEpisodeMagnets(w http.ResponseWriter, r *http.Request) {
	showName := r.URL.Query().Get("name")
	season := r.URL.Query().Get("season")
	episode := r.URL.Query().Get("episode")
	episodeTitle := r.URL.Query().Get("title")
	if showName == "" || season == "" || episode == "" {
		http.Error(w, "name, season, and episode parameters are required", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	tmdbID, _ := strconv.Atoi(chi.URLParam(r, "id"))
	seasonNum, _ := strconv.Atoi(season)
	episodeNum, _ := strconv.Atoi(episode)
	refresh := r.URL.Query().Get("refresh") == "1"
	key := store.LookupKey{
		MediaType: store.MediaTypeTV,
		TMDBID:    tmdbID,
		Season:    seasonNum,
		Episode:   episodeNum,
	}

	if !refresh && h.store != nil && tmdbID > 0 {
		if cached, err := h.store.Get(ctx, key, h.cacheTTL); err != nil {
			log.Printf("Magnet cache read error (tv tmdb=%d s%de%d): %v", tmdbID, seasonNum, episodeNum, err)
		} else if cached.Found {
			log.Printf("Magnet cache HIT (tv tmdb=%d s%02de%02d, %d results)", tmdbID, seasonNum, episodeNum, len(cached.Results))
			h.writeResults(w, MagnetResultsView{
				Results:    cached.Results,
				FromCache:  true,
				UpdatedAt:  cached.FetchedAt,
				RefreshURL: buildRefreshURL(r.URL),
			})
			return
		}
	}

	results, err := fetchEpisodeWithSeasonPacks(
		ctx, h.fetcher, h.store, h.cacheTTL,
		tmdbID, showName, seasonNum, episodeNum, episodeTitle, refresh,
	)
	if err != nil {
		log.Printf("Magnet search error: %v", err)
		if h.store != nil && tmdbID > 0 {
			if stale, sErr := h.store.Get(ctx, key, 0); sErr == nil && stale.Found {
				log.Printf("Serving stale cached magnets for tv tmdb=%d s%02de%02d", tmdbID, seasonNum, episodeNum)
				h.writeResults(w, MagnetResultsView{
					Results:    stale.Results,
					FromCache:  true,
					UpdatedAt:  stale.FetchedAt,
					RefreshURL: buildRefreshURL(r.URL),
				})
				return
			}
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if h.store != nil && tmdbID > 0 && len(results) > 0 {
		if err := h.store.Save(ctx, key, store.Metadata{Title: showName}, results); err != nil {
			log.Printf("Magnet cache save error (tv tmdb=%d s%de%d): %v", tmdbID, seasonNum, episodeNum, err)
		}
	}

	h.writeResults(w, MagnetResultsView{
		Results:    results,
		FromCache:  false,
		UpdatedAt:  time.Now().UTC(),
		RefreshURL: buildRefreshURL(r.URL),
	})
}

func (h *MagnetHandler) GetSeasonMagnets(w http.ResponseWriter, r *http.Request) {
	showName := r.URL.Query().Get("name")
	seasonStr := r.URL.Query().Get("season")
	if showName == "" || seasonStr == "" {
		http.Error(w, "name and season parameters are required", http.StatusBadRequest)
		return
	}

	tmdbID, _ := strconv.Atoi(chi.URLParam(r, "id"))
	seasonNum, err := strconv.Atoi(seasonStr)
	if err != nil || seasonNum <= 0 {
		http.Error(w, "invalid season parameter", http.StatusBadRequest)
		return
	}
	refresh := r.URL.Query().Get("refresh") == "1"

	packs, fromCache, updatedAt, err := getOrFetchSeasonPacks(
		r.Context(), h.fetcher, h.store, h.cacheTTL,
		tmdbID, showName, seasonNum, refresh,
	)
	if err != nil {
		log.Printf("Season pack search error: %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	h.writeResults(w, MagnetResultsView{
		Results:    packs,
		FromCache:  fromCache,
		UpdatedAt:  updatedAt,
		RefreshURL: buildRefreshURL(r.URL),
	})
}

func (h *MagnetHandler) writeResults(w http.ResponseWriter, view MagnetResultsView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.template.ExecuteTemplate(w, "magnet_results.html", view); err != nil {
		log.Printf("Magnet template error: %v", err)
		http.Error(w, "Failed to render results", http.StatusInternalServerError)
	}
}

func buildRefreshURL(u *url.URL) string {
	cp := *u
	q := cp.Query()
	q.Set("refresh", "1")
	cp.RawQuery = q.Encode()
	return cp.RequestURI()
}
