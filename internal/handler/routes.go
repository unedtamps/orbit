package handler

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/unedtamps/orbit/internal/fetcher"
	"github.com/unedtamps/orbit/internal/filter"
	"github.com/unedtamps/orbit/internal/store"
	"github.com/unedtamps/orbit/pkg/jacket"
)

// GetMovies godoc
//
//	@Summary		Get Movies
//	@Description	Get Movies (JSON API). Resolves query via TMDB to check the local SQLite cache before querying Jackett.
//	@Tags			movies
//	@Produce		json
//	@Param			query	path	string	true	"Search query"
//	@Param			refresh	query	string	false	"Set to 1 to bypass cache and fetch fresh results from Jackett"
//	@Success		200		{array}	jacket.Result
//	@Router			/api/movies/search/{query} [get]
func (h *Handler) GetMovies(w http.ResponseWriter, r *http.Request) {
	query := decodeQueryParam(chi.URLParam(r, "query"))
	ctx := r.Context()
	refresh := r.URL.Query().Get("refresh") == "1"

	tmdbID, canonicalTitle := h.resolveMovieTMDB(ctx, query)
	if tmdbID > 0 {
		w.Header().Set("X-Orbit-TMDB-ID", strconv.Itoa(tmdbID))
		key := store.LookupKey{MediaType: store.MediaTypeMovie, TMDBID: tmdbID}

		if !refresh && h.store != nil {
			if cached, err := h.store.Get(ctx, key, h.cacheTTL); err != nil {
				log.Printf("API movie cache read error (tmdb=%d): %v", tmdbID, err)
			} else if cached.Found {
				w.Header().Set("X-Orbit-Cache", "HIT")
				w.WriteHeader(http.StatusOK)
				writeJSON(w, cached.Results)
				return
			}
		}

		results, metaTitle, metaIMDb, err := h.fetchMovieByTMDB(ctx, tmdbID, canonicalTitle, query)
		if err != nil {
			if h.store != nil {
				if stale, sErr := h.store.Get(ctx, key, 0); sErr == nil && stale.Found {
					w.Header().Set("X-Orbit-Cache", "STALE")
					w.WriteHeader(http.StatusOK)
					writeJSON(w, stale.Results)
					return
				}
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		if h.store != nil && len(results) > 0 {
			if err := h.store.Save(ctx, key, store.Metadata{Title: metaTitle, IMDbID: metaIMDb}, results); err != nil {
				log.Printf("API movie cache save error (tmdb=%d): %v", tmdbID, err)
			}
		}

		w.Header().Set("X-Orbit-Cache", "MISS")
		w.WriteHeader(http.StatusOK)
		writeJSON(w, results)
		return
	}

	// Fallback when TMDB has no matching movie.
	results, err := h.fetcher.FetchMovies(ctx, query)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("X-Orbit-Cache", "BYPASS")
	w.WriteHeader(http.StatusOK)
	writeJSON(w, results)
}

// GetTV godoc
//
//	@Summary		Get TV Series
//	@Description	Get TV Series (JSON API). Resolves query via TMDB to check the local SQLite cache before querying Jackett.
//	@Tags			tv
//	@Produce		json
//	@Param			query	path	string	true	"Search query"
//	@Param			refresh	query	string	false	"Set to 1 to bypass cache and fetch fresh results from Jackett"
//	@Success		200		{array}	jacket.Result
//	@Router			/api/tv/search/{query} [get]
func (h *Handler) GetTV(w http.ResponseWriter, r *http.Request) {
	query := decodeQueryParam(chi.URLParam(r, "query"))
	ctx := r.Context()
	refresh := r.URL.Query().Get("refresh") == "1"

	tmdbID, canonicalName := h.resolveTVTMDB(ctx, query)
	if tmdbID > 0 {
		w.Header().Set("X-Orbit-TMDB-ID", strconv.Itoa(tmdbID))
		key := store.LookupKey{MediaType: store.MediaTypeTV, TMDBID: tmdbID}

		if !refresh && h.store != nil {
			if cached, err := h.store.Get(ctx, key, h.cacheTTL); err != nil {
				log.Printf("API TV cache read error (tmdb=%d): %v", tmdbID, err)
			} else if cached.Found {
				w.Header().Set("X-Orbit-Cache", "HIT")
				w.WriteHeader(http.StatusOK)
				writeJSON(w, cached.Results)
				return
			}
		}

		searchQuery := canonicalName
		if searchQuery == "" {
			searchQuery = query
		}
		results, err := h.fetcher.FetchTV(ctx, searchQuery)
		if err != nil {
			if h.store != nil {
				if stale, sErr := h.store.Get(ctx, key, 0); sErr == nil && stale.Found {
					w.Header().Set("X-Orbit-Cache", "STALE")
					w.WriteHeader(http.StatusOK)
					writeJSON(w, stale.Results)
					return
				}
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		if h.store != nil && len(results) > 0 {
			if err := h.store.Save(ctx, key, store.Metadata{Title: searchQuery}, results); err != nil {
				log.Printf("API TV cache save error (tmdb=%d): %v", tmdbID, err)
			}
		}

		w.Header().Set("X-Orbit-Cache", "MISS")
		w.WriteHeader(http.StatusOK)
		writeJSON(w, results)
		return
	}

	results, err := h.fetcher.FetchTV(ctx, query)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("X-Orbit-Cache", "BYPASS")
	w.WriteHeader(http.StatusOK)
	writeJSON(w, results)
}

// GetMovieMagnetsJSON godoc
//
//	@Summary		Get Movie Magnets by TMDB ID
//	@Description	Search magnet links for a movie by its TMDB ID. Checks the local SQLite database first before querying Jackett.
//	@Tags			magnets
//	@Produce		json
//	@Param			id		path	int		true	"TMDB Movie ID (e.g. 27205 for Inception)"
//	@Param			refresh	query	string	false	"Set to 1 to bypass cache and fetch fresh results from Jackett"
//	@Success		200		{array}	jacket.Result
//	@Failure		400		{object}	map[string]string
//	@Failure		502		{object}	map[string]string
//	@Router			/api/movie/{id}/magnets [get]
func (h *Handler) GetMovieMagnetsJSON(w http.ResponseWriter, r *http.Request) {
	tmdbID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil || tmdbID <= 0 {
		writeJSONError(w, "invalid movie id", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	refresh := r.URL.Query().Get("refresh") == "1"
	key := store.LookupKey{MediaType: store.MediaTypeMovie, TMDBID: tmdbID}
	w.Header().Set("X-Orbit-TMDB-ID", strconv.Itoa(tmdbID))

	if !refresh && h.store != nil {
		if cached, err := h.store.Get(ctx, key, h.cacheTTL); err != nil {
			log.Printf("API movie magnets cache read error (tmdb=%d): %v", tmdbID, err)
		} else if cached.Found {
			w.Header().Set("X-Orbit-Cache", "HIT")
			w.WriteHeader(http.StatusOK)
			writeJSON(w, cached.Results)
			return
		}
	}

	if h.tmdb == nil {
		writeJSONError(w, "TMDB client is not configured", http.StatusInternalServerError)
		return
	}
	details, err := h.tmdb.GetMovieDetails(tmdbID)
	if err != nil {
		if h.store != nil {
			if stale, sErr := h.store.Get(ctx, key, 0); sErr == nil && stale.Found {
				w.Header().Set("X-Orbit-Cache", "STALE")
				w.WriteHeader(http.StatusOK)
				writeJSON(w, stale.Results)
				return
			}
		}
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}

	results, err := h.fetcher.FetchMovieByMetadata(ctx, fetcher.MovieSearchParams{
		Title:         details.Title,
		OriginalTitle: details.OriginalTitle,
		Year:          details.ReleaseDate,
		IMDbID:        details.IMDbID,
	})
	if err != nil {
		if h.store != nil {
			if stale, sErr := h.store.Get(ctx, key, 0); sErr == nil && stale.Found {
				w.Header().Set("X-Orbit-Cache", "STALE")
				w.WriteHeader(http.StatusOK)
				writeJSON(w, stale.Results)
				return
			}
		}
		writeJSONError(w, err.Error(), http.StatusBadGateway)
		return
	}

	var year int
	if len(details.ReleaseDate) >= 4 {
		year, _ = strconv.Atoi(details.ReleaseDate[:4])
	}
	results = filter.MatchMovies(results, filter.MovieQuery{
		Title:         details.Title,
		OriginalTitle: details.OriginalTitle,
		Year:          year,
		IMDbID:        details.IMDbID,
	})
	if results == nil {
		results = []jacket.Result{}
	}

	if h.store != nil && len(results) > 0 {
		if err := h.store.Save(ctx, key, store.Metadata{Title: details.Title, IMDbID: details.IMDbID}, results); err != nil {
			log.Printf("API movie magnets cache save error (tmdb=%d): %v", tmdbID, err)
		}
	}

	w.Header().Set("X-Orbit-Cache", "MISS")
	w.WriteHeader(http.StatusOK)
	writeJSON(w, results)
}

// GetEpisodeMagnetsJSON godoc
//
//	@Summary		Get Single TV Episode Magnets by TMDB ID
//	@Description	Search magnet links strictly for a single TV episode (no batches, season packs, or series packs mixed in). Checks SQLite cache first before querying Jackett.
//	@Tags			magnets
//	@Produce		json
//	@Param			id		path	int		true	"TMDB TV Show ID (e.g. 95396 for Severance)"
//	@Param			season	path	int		true	"Season number (e.g. 1)"
//	@Param			episode	path	int		true	"Episode number (e.g. 1)"
//	@Param			refresh	query	string	false	"Set to 1 to bypass cache and fetch fresh results from Jackett"
//	@Success		200		{array}	jacket.Result
//	@Failure		400		{object}	map[string]string
//	@Failure		502		{object}	map[string]string
//	@Router			/api/tv/{id}/season/{season}/episode/{episode}/magnets [get]
func (h *Handler) GetEpisodeMagnetsJSON(w http.ResponseWriter, r *http.Request) {
	tmdbID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil || tmdbID <= 0 {
		writeJSONError(w, "invalid tv id", http.StatusBadRequest)
		return
	}
	seasonNum, err := strconv.Atoi(chi.URLParam(r, "season"))
	if err != nil || seasonNum < 0 {
		writeJSONError(w, "invalid season number", http.StatusBadRequest)
		return
	}
	episodeNum, err := strconv.Atoi(chi.URLParam(r, "episode"))
	if err != nil || episodeNum <= 0 {
		writeJSONError(w, "invalid episode number", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	refresh := r.URL.Query().Get("refresh") == "1"
	includePacks := r.URL.Query().Get("include_packs") == "1"
	mediaType := store.MediaTypeTVEpisode
	if includePacks {
		mediaType = store.MediaTypeTV
	}
	key := store.LookupKey{
		MediaType: mediaType,
		TMDBID:    tmdbID,
		Season:    seasonNum,
		Episode:   episodeNum,
	}
	w.Header().Set("X-Orbit-TMDB-ID", strconv.Itoa(tmdbID))

	if !refresh && h.store != nil {
		if cached, err := h.store.Get(ctx, key, h.cacheTTL); err != nil {
			log.Printf("API episode magnets cache read error (tmdb=%d s%de%d): %v", tmdbID, seasonNum, episodeNum, err)
		} else if cached.Found {
			w.Header().Set("X-Orbit-Cache", "HIT")
			w.WriteHeader(http.StatusOK)
			writeJSON(w, cached.Results)
			return
		}
	}

	if h.tmdb == nil {
		writeJSONError(w, "TMDB client is not configured", http.StatusInternalServerError)
		return
	}
	tvDetails, err := h.tmdb.GetTVDetails(tmdbID)
	if err != nil {
		if h.store != nil {
			if stale, sErr := h.store.Get(ctx, key, 0); sErr == nil && stale.Found {
				w.Header().Set("X-Orbit-Cache", "STALE")
				w.WriteHeader(http.StatusOK)
				writeJSON(w, stale.Results)
				return
			}
		}
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}

	var episodeTitle string
	if seasonDetails, err := h.tmdb.GetSeasonDetails(tmdbID, seasonNum); err == nil && seasonDetails != nil {
		for _, ep := range seasonDetails.Episodes {
			if ep.EpisodeNumber == episodeNum {
				episodeTitle = ep.Name
				break
			}
		}
	}

	var results []jacket.Result
	if includePacks {
		results, err = fetchEpisodeWithSeasonPacks(
			ctx, h.fetcher, h.store, h.cacheTTL, tmdbID, tvDetails.Name, seasonNum, episodeNum, episodeTitle, refresh,
		)
	} else {
		results, err = fetchEpisodeOnly(
			ctx, h.fetcher, tvDetails.Name, seasonNum, episodeNum, episodeTitle,
		)
	}
	if err != nil {
		if h.store != nil {
			if stale, sErr := h.store.Get(ctx, key, 0); sErr == nil && stale.Found {
				w.Header().Set("X-Orbit-Cache", "STALE")
				w.WriteHeader(http.StatusOK)
				writeJSON(w, stale.Results)
				return
			}
		}
		writeJSONError(w, err.Error(), http.StatusBadGateway)
		return
	}

	if h.store != nil && len(results) > 0 {
		if err := h.store.Save(ctx, key, store.Metadata{Title: tvDetails.Name}, results); err != nil {
			log.Printf("API episode magnets cache save error (tmdb=%d s%de%d): %v", tmdbID, seasonNum, episodeNum, err)
		}
	}

	w.Header().Set("X-Orbit-Cache", "MISS")
	w.WriteHeader(http.StatusOK)
	writeJSON(w, results)
}

// GetSeasonPackJSON godoc
//
//	@Summary		Get Single-Season (1 Season) Pack Magnets by TMDB ID
//	@Description	Search magnet links strictly for 1-season packs (e.g. S01, Season 1 Complete), excluding multi-season/complete-series packs, multi-episode batches, and single episodes. Checks SQLite cache first.
//	@Tags			magnets
//	@Produce		json
//	@Param			id		path	int		true	"TMDB TV Show ID (e.g. 95396 for Severance)"
//	@Param			season	path	int		true	"Season number (e.g. 1)"
//	@Param			refresh	query	string	false	"Set to 1 to bypass cache and fetch fresh results from Jackett"
//	@Success		200		{array}	jacket.Result
//	@Failure		400		{object}	map[string]string
//	@Failure		502		{object}	map[string]string
//	@Router			/api/tv/{id}/season/{season}/pack [get]
func (h *Handler) GetSeasonPackJSON(w http.ResponseWriter, r *http.Request) {
	tmdbID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil || tmdbID <= 0 {
		writeJSONError(w, "invalid tv id", http.StatusBadRequest)
		return
	}
	seasonNum, err := strconv.Atoi(chi.URLParam(r, "season"))
	if err != nil || seasonNum <= 0 {
		writeJSONError(w, "invalid season number", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	refresh := r.URL.Query().Get("refresh") == "1"
	key := store.LookupKey{MediaType: store.MediaTypeTV, TMDBID: tmdbID, Season: seasonNum, Episode: 0}
	w.Header().Set("X-Orbit-TMDB-ID", strconv.Itoa(tmdbID))

	if !refresh && h.store != nil {
		if cached, err := h.store.Get(ctx, key, h.cacheTTL); err == nil && cached.Found {
			w.Header().Set("X-Orbit-Cache", "HIT")
			w.WriteHeader(http.StatusOK)
			writeJSON(w, onlySingleSeasonPacks(cached.Results))
			return
		}
	}

	if h.tmdb == nil {
		writeJSONError(w, "TMDB client is not configured", http.StatusInternalServerError)
		return
	}
	tvDetails, err := h.tmdb.GetTVDetails(tmdbID)
	if err != nil {
		if h.store != nil {
			if stale, sErr := h.store.Get(ctx, key, 0); sErr == nil && stale.Found {
				w.Header().Set("X-Orbit-Cache", "STALE")
				w.WriteHeader(http.StatusOK)
				writeJSON(w, onlySingleSeasonPacks(stale.Results))
				return
			}
		}
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}

	packs, fromCache, _, err := getOrFetchSeasonPacks(
		ctx, h.fetcher, h.store, h.cacheTTL,
		tmdbID, tvDetails.Name, seasonNum, refresh,
	)
	if err != nil {
		writeJSONError(w, err.Error(), http.StatusBadGateway)
		return
	}

	if fromCache {
		w.Header().Set("X-Orbit-Cache", "HIT")
	} else {
		w.Header().Set("X-Orbit-Cache", "MISS")
	}
	w.WriteHeader(http.StatusOK)
	writeJSON(w, onlySingleSeasonPacks(packs))
}

func onlySingleSeasonPacks(packs []jacket.Result) []jacket.Result {
	out := make([]jacket.Result, 0, len(packs))
	for _, p := range packs {
		if p.PackType == "season" {
			out = append(out, p)
		}
	}
	return out
}

// GetSeasonMagnetsJSON godoc
//
//	@Summary		Get TV Season Pack Magnets by TMDB ID
//	@Description	Search season packs, multi-episode batches, and series packs for a TV season by TMDB TV ID and season number. Checks SQLite cache first.
//	@Tags			magnets
//	@Produce		json
//	@Param			id		path	int		true	"TMDB TV Show ID (e.g. 95396 for Severance)"
//	@Param			season	path	int		true	"Season number (e.g. 1)"
//	@Param			refresh	query	string	false	"Set to 1 to bypass cache and fetch fresh results from Jackett"
//	@Success		200		{array}	jacket.Result
//	@Failure		400		{object}	map[string]string
//	@Failure		502		{object}	map[string]string
//	@Router			/api/tv/{id}/season/{season}/magnets [get]
func (h *Handler) GetSeasonMagnetsJSON(w http.ResponseWriter, r *http.Request) {
	tmdbID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil || tmdbID <= 0 {
		writeJSONError(w, "invalid tv id", http.StatusBadRequest)
		return
	}
	seasonNum, err := strconv.Atoi(chi.URLParam(r, "season"))
	if err != nil || seasonNum <= 0 {
		writeJSONError(w, "invalid season number", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	refresh := r.URL.Query().Get("refresh") == "1"
	key := store.LookupKey{MediaType: store.MediaTypeTV, TMDBID: tmdbID, Season: seasonNum, Episode: 0}
	w.Header().Set("X-Orbit-TMDB-ID", strconv.Itoa(tmdbID))

	if !refresh && h.store != nil {
		if cached, err := h.store.Get(ctx, key, h.cacheTTL); err == nil && cached.Found {
			w.Header().Set("X-Orbit-Cache", "HIT")
			w.WriteHeader(http.StatusOK)
			writeJSON(w, cached.Results)
			return
		}
	}

	if h.tmdb == nil {
		writeJSONError(w, "TMDB client is not configured", http.StatusInternalServerError)
		return
	}
	tvDetails, err := h.tmdb.GetTVDetails(tmdbID)
	if err != nil {
		if h.store != nil {
			if stale, sErr := h.store.Get(ctx, key, 0); sErr == nil && stale.Found {
				w.Header().Set("X-Orbit-Cache", "STALE")
				w.WriteHeader(http.StatusOK)
				writeJSON(w, stale.Results)
				return
			}
		}
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}

	packs, fromCache, _, err := getOrFetchSeasonPacks(
		ctx, h.fetcher, h.store, h.cacheTTL,
		tmdbID, tvDetails.Name, seasonNum, refresh,
	)
	if err != nil {
		writeJSONError(w, err.Error(), http.StatusBadGateway)
		return
	}

	if fromCache {
		w.Header().Set("X-Orbit-Cache", "HIT")
	} else {
		w.Header().Set("X-Orbit-Cache", "MISS")
	}
	w.WriteHeader(http.StatusOK)
	writeJSON(w, packs)
}

func (h *Handler) resolveMovieTMDB(ctx context.Context, query string) (int, string) {
	if h.store != nil {
		if id, ok, err := h.store.ResolveQueryAlias(ctx, store.MediaTypeMovie, query); err == nil && ok {
			return id, ""
		}
	}
	if h.tmdb == nil {
		return 0, ""
	}
	res, err := h.tmdb.SearchMovies(query, 1)
	if err != nil || len(res.Results) == 0 {
		return 0, ""
	}
	top := res.Results[0]
	if h.store != nil && top.ID > 0 {
		_ = h.store.SaveQueryAlias(ctx, store.MediaTypeMovie, query, top.ID)
	}
	return top.ID, top.DisplayTitle()
}

func (h *Handler) resolveTVTMDB(ctx context.Context, query string) (int, string) {
	if h.store != nil {
		if id, ok, err := h.store.ResolveQueryAlias(ctx, store.MediaTypeTV, query); err == nil && ok {
			return id, ""
		}
	}
	if h.tmdb == nil {
		return 0, ""
	}
	res, err := h.tmdb.SearchTV(query, 1)
	if err != nil || len(res.Results) == 0 {
		return 0, ""
	}
	top := res.Results[0]
	if h.store != nil && top.ID > 0 {
		_ = h.store.SaveQueryAlias(ctx, store.MediaTypeTV, query, top.ID)
	}
	return top.ID, top.DisplayTitle()
}

func (h *Handler) fetchMovieByTMDB(ctx context.Context, tmdbID int, fallbackTitle, rawQuery string) ([]jacket.Result, string, string, error) {
	if h.tmdb != nil {
		if details, err := h.tmdb.GetMovieDetails(tmdbID); err == nil && details != nil {
			results, err := h.fetcher.FetchMovieByMetadata(ctx, fetcher.MovieSearchParams{
				Title:         details.Title,
				OriginalTitle: details.OriginalTitle,
				Year:          details.ReleaseDate,
				IMDbID:        details.IMDbID,
			})
			if err != nil {
				return nil, details.Title, details.IMDbID, err
			}
			var year int
			if len(details.ReleaseDate) >= 4 {
				year, _ = strconv.Atoi(details.ReleaseDate[:4])
			}
			results = filter.MatchMovies(results, filter.MovieQuery{
				Title:         details.Title,
				OriginalTitle: details.OriginalTitle,
				Year:          year,
				IMDbID:        details.IMDbID,
			})
			return results, details.Title, details.IMDbID, nil
		}
	}

	searchQuery := fallbackTitle
	if searchQuery == "" {
		searchQuery = rawQuery
	}
	results, err := h.fetcher.FetchMovies(ctx, searchQuery)
	return results, searchQuery, "", err
}

func decodeQueryParam(raw string) string {
	if unescaped, err := url.PathUnescape(raw); err == nil {
		return unescaped
	}
	return raw
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
