package handler

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/unedtamps/orbit/internal/tmdb"
)

type TMDBHandler struct {
	client       *tmdb.Client
	catalogCache *catalogCache
}

func NewTMDBHandler(client *tmdb.Client) *TMDBHandler {
	return &TMDBHandler{
		client:       client,
		catalogCache: newCatalogCache(),
	}
}

func writeJSONError(w http.ResponseWriter, msg string, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func cleanTMDBError(err error) string {
	msg := err.Error()
	if strings.Contains(msg, "context deadline exceeded") || strings.Contains(msg, "Client.Timeout") {
		return "TMDB API timed out. Please try again."
	}
	if strings.Contains(msg, "connection refused") {
		return "Cannot connect to TMDB API. Please try again later."
	}
	if strings.Contains(msg, "no such host") {
		return "Cannot reach TMDB API. Check your internet connection."
	}
	if strings.Contains(msg, "TMDB API error") {
		return "TMDB API returned an error. Please try again."
	}
	return "Failed to fetch data from TMDB. Please try again."
}

// Search godoc
//
//	@Summary		Search Movies, TV Shows & People (TMDB)
//	@Description	Search TMDB for movies, TV shows, and people by text query to obtain TMDB IDs and metadata. Use the optional type parameter to restrict results.
//	@Tags			tmdb
//	@Produce		json
//	@Param			q		query		string	true	"Search query"
//	@Param			page	query		int		false	"Page number (default 1)"
//	@Param			type	query		string	false	"Result type: all (default), movie, tv, or person"
//	@Success		200		{object}	tmdb.MultiSearchResponse
//	@Failure		400		{object}	map[string]string
//	@Failure		502		{object}	map[string]string
//	@Router			/api/search [get]
func (h *TMDBHandler) Search(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	if query == "" {
		writeJSONError(w, "query parameter q is required", http.StatusBadRequest)
		return
	}

	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}

	searchType := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("type")))

	var (
		result *tmdb.MultiSearchResponse
		err    error
	)
	switch searchType {
	case "movie":
		result, err = h.client.SearchMovies(query, page)
		if err == nil && result != nil {
			for i := range result.Results {
				if result.Results[i].MediaType == "" {
					result.Results[i].MediaType = "movie"
				}
			}
		}
	case "tv":
		result, err = h.client.SearchTV(query, page)
		if err == nil && result != nil {
			for i := range result.Results {
				if result.Results[i].MediaType == "" {
					result.Results[i].MediaType = "tv"
				}
			}
		}
	case "person":
		result, err = h.client.SearchPeople(query, page)
		if err == nil && result != nil {
			for i := range result.Results {
				if result.Results[i].MediaType == "" {
					result.Results[i].MediaType = "person"
				}
			}
		}
	case "", "all":
		result, err = h.client.MultiSearch(query, page)
	default:
		writeJSONError(w, "invalid type parameter; expected all, movie, tv, or person", http.StatusBadRequest)
		return
	}
	if err != nil {
		log.Printf("TMDB search error: %v", err)
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

// GetMovie godoc
//
//	@Summary		Get Movie by TMDB ID
//	@Description	Fetch detailed movie metadata (including IMDb ID, credits, and reviews) from TMDB by movie ID.
//	@Tags			tmdb
//	@Produce		json
//	@Param			id	path		int	true	"TMDB Movie ID (e.g. 27205 for Inception)"
//	@Success		200	{object}	tmdb.MovieDetails
//	@Failure		400	{object}	map[string]string
//	@Failure		502	{object}	map[string]string
//	@Router			/api/movie/{id} [get]
func (h *TMDBHandler) GetMovie(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeJSONError(w, "invalid movie id", http.StatusBadRequest)
		return
	}

	cacheKey := fmt.Sprintf("movie:%d", id)
	if v, ok := h.catalogCache.get(cacheKey); ok {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
		return
	}

	result, err := h.client.GetMovieDetails(id)
	if err != nil {
		log.Printf("TMDB movie error: %v", err)
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}
	h.catalogCache.set(cacheKey, result, catalogCacheTTL)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

// GetTV godoc
//
//	@Summary		Get TV Series by TMDB ID
//	@Description	Fetch detailed TV series metadata (including seasons and credits) from TMDB by TV ID.
//	@Tags			tmdb
//	@Produce		json
//	@Param			id	path		int	true	"TMDB TV Show ID (e.g. 95396 for Severance)"
//	@Success		200	{object}	tmdb.TVDetails
//	@Failure		400	{object}	map[string]string
//	@Failure		502	{object}	map[string]string
//	@Router			/api/tv/{id} [get]
func (h *TMDBHandler) GetTV(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeJSONError(w, "invalid tv id", http.StatusBadRequest)
		return
	}

	cacheKey := fmt.Sprintf("tv:%d", id)
	if v, ok := h.catalogCache.get(cacheKey); ok {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
		return
	}

	result, err := h.client.GetTVDetails(id)
	if err != nil {
		log.Printf("TMDB TV error: %v", err)
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}
	h.catalogCache.set(cacheKey, result, catalogCacheTTL)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

// GetSeason godoc
//
//	@Summary		Get TV Season by TMDB ID
//	@Description	Fetch season and episode list from TMDB by TV ID and season number.
//	@Tags			tmdb
//	@Produce		json
//	@Param			id		path		int	true	"TMDB TV Show ID"
//	@Param			season	path		int	true	"Season number"
//	@Success		200		{object}	tmdb.SeasonDetails
//	@Failure		400		{object}	map[string]string
//	@Failure		502		{object}	map[string]string
//	@Router			/api/tv/{id}/season/{season} [get]
func (h *TMDBHandler) GetSeason(w http.ResponseWriter, r *http.Request) {
	tvID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeJSONError(w, "invalid tv_id", http.StatusBadRequest)
		return
	}
	season, err := strconv.Atoi(chi.URLParam(r, "season"))
	if err != nil {
		writeJSONError(w, "invalid season number", http.StatusBadRequest)
		return
	}

	cacheKey := fmt.Sprintf("season:%d:%d", tvID, season)
	if v, ok := h.catalogCache.get(cacheKey); ok {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
		return
	}

	result, err := h.client.GetSeasonDetails(tvID, season)
	if err != nil {
		log.Printf("TMDB season error: %v", err)
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}
	h.catalogCache.set(cacheKey, result, catalogCacheTTL)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func (h *TMDBHandler) GetMovieReviews(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeJSONError(w, "invalid movie id", http.StatusBadRequest)
		return
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}

	result, err := h.client.GetMovieReviews(id, page)
	if err != nil {
		log.Printf("TMDB movie reviews error: %v", err)
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func (h *TMDBHandler) GetTVReviews(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		writeJSONError(w, "invalid tv id", http.StatusBadRequest)
		return
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}

	result, err := h.client.GetTVReviews(id, page)
	if err != nil {
		log.Printf("TMDB TV reviews error: %v", err)
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func (h *TMDBHandler) GetTrendingMovies(w http.ResponseWriter, r *http.Request) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "week"
	}

	result, err := h.client.GetTrendingMovies(window)
	if err != nil {
		log.Printf("TMDB trending movies error: %v", err)
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func (h *TMDBHandler) GetTrendingTV(w http.ResponseWriter, r *http.Request) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "week"
	}

	result, err := h.client.GetTrendingTV(window)
	if err != nil {
		log.Printf("TMDB trending TV error: %v", err)
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}
