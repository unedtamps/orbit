package handler

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

func (h *Handler) Landing(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.template.ExecuteTemplate(w, "landing.html", map[string]interface{}{
		"ActiveNav": "landing",
		"IsLanding": true,
	}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *Handler) Index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.template.ExecuteTemplate(w, "index.html", map[string]interface{}{
		"ActiveNav": "home",
	}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *Handler) BrowsePage(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	if slug == "" {
		slug = curatedShelves[0].Slug
	}
	def, ok := findShelfDef(slug)
	if !ok {
		def = curatedShelves[0]
		slug = def.Slug
	}

	data := map[string]interface{}{
		"ActiveNav":   "browse",
		"ActiveSlug":  slug,
		"ActiveTitle": def.Title,
		"Shelves":     curatedShelves,
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.template.ExecuteTemplate(w, "browse.html", data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *Handler) DirectorPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil || id <= 0 {
		http.Error(w, "Invalid director ID", http.StatusBadRequest)
		return
	}

	person, err := h.tmdb.GetPersonDetails(id)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to fetch director: %v", err), http.StatusBadGateway)
		return
	}
	films, err := h.tmdb.GetDirectedMovies(id)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to fetch filmography: %v", err), http.StatusBadGateway)
		return
	}

	data := map[string]interface{}{
		"ActiveNav": "browse",
		"Person":    person,
		"Films":     films,
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.template.ExecuteTemplate(w, "director_detail.html", data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *Handler) PersonPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil || id <= 0 {
		http.Error(w, "Invalid person ID", http.StatusBadRequest)
		return
	}

	person, err := h.tmdb.GetPersonDetails(id)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to fetch person: %v", err), http.StatusBadGateway)
		return
	}
	filmography, err := h.tmdb.GetCombinedCredits(id)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to fetch filmography: %v", err), http.StatusBadGateway)
		return
	}

	totalCredits := len(filmography.Acting) + len(filmography.Directing) + len(filmography.Crew)
	if strings.Contains(strings.ToLower(person.KnownForDepartment), "act") && len(filmography.Acting) > 0 {
		totalCredits = len(filmography.Acting)
	}

	data := map[string]interface{}{
		"ActiveNav":    "browse",
		"Person":       person,
		"Filmography":  filmography,
		"TotalCredits": totalCredits,
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.template.ExecuteTemplate(w, "person_detail.html", data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *Handler) SearchPage(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	if query == "" {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	data := map[string]interface{}{
		"Query":     query,
		"ActiveNav": "search",
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.template.ExecuteTemplate(w, "search.html", data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *Handler) MovieDetailPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "Invalid movie ID", http.StatusBadRequest)
		return
	}

	movie, err := h.tmdb.GetMovieDetails(id)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to fetch movie: %v", err), http.StatusInternalServerError)
		return
	}

	data := map[string]interface{}{
		"Movie":  movie,
		"IsHome": false,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.template.ExecuteTemplate(w, "movie_detail.html", data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *Handler) TVDetailPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "Invalid TV ID", http.StatusBadRequest)
		return
	}

	tv, err := h.tmdb.GetTVDetails(id)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to fetch TV show: %v", err), http.StatusInternalServerError)
		return
	}

	data := map[string]interface{}{
		"TV":     tv,
		"TVID":   id,
		"IsHome": false,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.template.ExecuteTemplate(w, "tv_detail.html", data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *Handler) SeasonPage(w http.ResponseWriter, r *http.Request) {
	tvID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "Invalid TV ID", http.StatusBadRequest)
		return
	}
	seasonNum, err := strconv.Atoi(chi.URLParam(r, "season"))
	if err != nil {
		http.Error(w, "Invalid season number", http.StatusBadRequest)
		return
	}

	season, err := h.tmdb.GetSeasonDetails(tvID, seasonNum)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to fetch season: %v", err), http.StatusInternalServerError)
		return
	}

	tv, err := h.tmdb.GetTVDetails(tvID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to fetch TV show: %v", err), http.StatusInternalServerError)
		return
	}

	data := map[string]interface{}{
		"TVName": tv.Name,
		"TVID":   tvID,
		"Season": season,
		"IsHome": false,
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.template.ExecuteTemplate(w, "season_detail.html", data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
