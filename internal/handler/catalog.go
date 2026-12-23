package handler

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/unedtamps/orbit/internal/tmdb"
)

const catalogCacheTTL = 30 * time.Minute

type ShelfDef struct {
	Slug      string
	Title     string
	MediaType string // "movie" or "tv"
	Params    url.Values
	IsNowPlay bool
}

var curatedShelves = []ShelfDef{
	{
		Slug:      "now-playing",
		Title:     "Now Playing",
		MediaType: "movie",
		IsNowPlay: true,
	},
	{
		Slug:      "action-hot",
		Title:     "Action Hot",
		MediaType: "movie",
		Params: url.Values{
			"with_genres":    {"28"},
			"sort_by":        {"popularity.desc"},
			"vote_count.gte": {"200"},
		},
	},
	{
		Slug:      "critically-acclaimed",
		Title:     "Critically Acclaimed",
		MediaType: "movie",
		Params: url.Values{
			"sort_by":        {"vote_average.desc"},
			"vote_count.gte": {"2500"},
		},
	},
	{
		Slug:      "scifi-thriller",
		Title:     "Sci-Fi & Thriller",
		MediaType: "movie",
		Params: url.Values{
			"with_genres":    {"878,53"},
			"sort_by":        {"popularity.desc"},
			"vote_count.gte": {"300"},
		},
	},
	{
		Slug:      "world-cinema",
		Title:     "World Cinema",
		MediaType: "movie",
		Params: url.Values{
			"with_original_language": {"ko|ja"},
			"sort_by":                {"vote_average.desc"},
			"vote_count.gte":         {"500"},
		},
	},
	{
		Slug:      "acclaimed-tv",
		Title:     "Acclaimed Series",
		MediaType: "tv",
		Params: url.Values{
			"sort_by":        {"vote_average.desc"},
			"vote_count.gte": {"1000"},
		},
	},
}

type DirectorCard struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	KnownFor     string `json:"known_for"`
	ProfilePath  string `json:"profile_path"`
	BackdropPath string `json:"backdrop_path"`
	FilmCount    int    `json:"film_count"`
}

var featuredDirectors = []DirectorCard{
	{ID: 525, Name: "Christopher Nolan", KnownFor: "Inception · Interstellar"},
	{ID: 137427, Name: "Denis Villeneuve", KnownFor: "Dune · Blade Runner 2049"},
	{ID: 5602, Name: "David Lynch", KnownFor: "Mulholland Drive · Blue Velvet"},
	{ID: 21684, Name: "Bong Joon-ho", KnownFor: "Parasite · Memories of Murder"},
	{ID: 12453, Name: "Wong Kar-wai", KnownFor: "In the Mood for Love · Chungking Express"},
	{ID: 138, Name: "Quentin Tarantino", KnownFor: "Pulp Fiction · Inglourious Basterds"},
	{ID: 5026, Name: "Akira Kurosawa", KnownFor: "Seven Samurai · Rashomon"},
	{ID: 1032, Name: "Martin Scorsese", KnownFor: "GoodFellas · Taxi Driver"},
}

type SpotlightItem struct {
	ID           int     `json:"id"`
	MediaType    string  `json:"media_type"`
	Title        string  `json:"title"`
	Overview     string  `json:"overview"`
	BackdropPath string  `json:"backdrop_path"`
	ReleaseDate  string  `json:"release_date"`
	VoteAverage  float64 `json:"vote_average"`
	TrailerKey   string  `json:"trailer_key,omitempty"`
}

type ShelfPayload struct {
	Slug       string              `json:"slug"`
	Title      string              `json:"title"`
	MediaType  string              `json:"media_type"`
	Page       int                 `json:"page"`
	TotalPages int                 `json:"total_pages"`
	Items      []tmdb.SearchResult `json:"items"`
}

type HomeCatalogResponse struct {
	Spotlight []SpotlightItem `json:"spotlight"`
	Shelves   []ShelfPayload  `json:"shelves"`
	Directors []DirectorCard  `json:"directors"`
}

type DirectorResponse struct {
	Person *tmdb.PersonDetails `json:"person"`
	Films  []tmdb.SearchResult `json:"films"`
}

type PersonResponse struct {
	Person    *tmdb.PersonDetails `json:"person"`
	Acting    []tmdb.PersonCredit `json:"acting"`
	Directing []tmdb.PersonCredit `json:"directing"`
	Crew      []tmdb.PersonCredit `json:"crew"`
}

type timedEntry struct {
	data      any
	expiresAt time.Time
}

type catalogCache struct {
	mu      sync.RWMutex
	entries map[string]timedEntry
}

func newCatalogCache() *catalogCache {
	return &catalogCache{entries: make(map[string]timedEntry)}
}

func (c *catalogCache) get(key string) (any, bool) {
	c.mu.RLock()
	e, ok := c.entries[key]
	c.mu.RUnlock()
	if !ok || time.Now().After(e.expiresAt) {
		return nil, false
	}
	return e.data, true
}

func (c *catalogCache) set(key string, data any, ttl time.Duration) {
	c.mu.Lock()
	c.entries[key] = timedEntry{data: data, expiresAt: time.Now().Add(ttl)}
	c.mu.Unlock()
}

func findShelfDef(slug string) (ShelfDef, bool) {
	for _, s := range curatedShelves {
		if s.Slug == slug {
			return s, true
		}
	}
	return ShelfDef{}, false
}

func (h *TMDBHandler) fetchShelf(def ShelfDef, page int) (*ShelfPayload, error) {
	if page < 1 {
		page = 1
	}
	cacheKey := fmt.Sprintf("shelf:%s:%d", def.Slug, page)
	if v, ok := h.catalogCache.get(cacheKey); ok {
		return v.(*ShelfPayload), nil
	}

	var (
		res *tmdb.MultiSearchResponse
		err error
	)
	switch {
	case def.IsNowPlay:
		res, err = h.client.GetNowPlaying(page)
	case def.MediaType == "tv":
		q := cloneValues(def.Params)
		q.Set("page", strconv.Itoa(page))
		res, err = h.client.DiscoverTV(q)
	default:
		q := cloneValues(def.Params)
		q.Set("page", strconv.Itoa(page))
		res, err = h.client.DiscoverMovies(q)
	}
	if err != nil {
		return nil, err
	}

	items := make([]tmdb.SearchResult, 0, len(res.Results))
	for _, it := range res.Results {
		if it.BackdropPath == "" && it.PosterPath == "" {
			continue
		}
		if it.MediaType == "" {
			it.MediaType = def.MediaType
		}
		items = append(items, it)
	}

	payload := &ShelfPayload{
		Slug:       def.Slug,
		Title:      def.Title,
		MediaType:  def.MediaType,
		Page:       res.Page,
		TotalPages: res.TotalPages,
		Items:      items,
	}
	h.catalogCache.set(cacheKey, payload, catalogCacheTTL)
	return payload, nil
}

func (h *TMDBHandler) fetchDirectorCards() []DirectorCard {
	const cacheKey = "directors:featured"
	if v, ok := h.catalogCache.get(cacheKey); ok {
		return v.([]DirectorCard)
	}

	cards := make([]DirectorCard, len(featuredDirectors))
	copy(cards, featuredDirectors)

	var wg sync.WaitGroup
	for i := range cards {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			id := cards[idx].ID
			if p, err := h.client.GetPersonDetails(id); err == nil && p != nil {
				cards[idx].ProfilePath = p.ProfilePath
			}
			if films, err := h.client.GetDirectedMovies(id); err == nil {
				cards[idx].FilmCount = len(films)
				for _, f := range films {
					if f.BackdropPath != "" {
						cards[idx].BackdropPath = f.BackdropPath
						break
					}
				}
			}
		}(i)
	}
	wg.Wait()

	h.catalogCache.set(cacheKey, cards, catalogCacheTTL)
	return cards
}

func (h *TMDBHandler) GetHomeCatalog(w http.ResponseWriter, r *http.Request) {
	const cacheKey = "catalog:home"
	if v, ok := h.catalogCache.get(cacheKey); ok {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
		return
	}

	shelves := make([]*ShelfPayload, len(curatedShelves))
	var (
		wg        sync.WaitGroup
		directors []DirectorCard
	)

	for i, def := range curatedShelves {
		wg.Add(1)
		go func(idx int, d ShelfDef) {
			defer wg.Done()
			p, err := h.fetchShelf(d, 1)
			if err != nil {
				log.Printf("Catalog shelf %s error: %v", d.Slug, err)
				return
			}
			shelves[idx] = p
		}(i, def)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		directors = h.fetchDirectorCards()
	}()

	wg.Wait()

	finalShelves := make([]ShelfPayload, 0, len(shelves))
	for _, s := range shelves {
		if s != nil && len(s.Items) > 0 {
			finalShelves = append(finalShelves, *s)
		}
	}

	// Build top 5 Spotlight Hero picks from Trending Movies (week), falling back to Now Playing.
	var spotlight []SpotlightItem
	if trending, err := h.client.GetTrendingMovies("week"); err == nil && trending != nil {
		for _, it := range trending.Results {
			if it.BackdropPath == "" || it.Overview == "" {
				continue
			}
			spotlight = append(spotlight, SpotlightItem{
				ID:           it.ID,
				MediaType:    "movie",
				Title:        it.DisplayTitle(),
				Overview:     it.Overview,
				BackdropPath: it.BackdropPath,
				ReleaseDate:  it.ReleaseDate,
				VoteAverage:  it.VoteAverage,
			})
			if len(spotlight) >= 10 {
				break
			}
		}
	}
	if len(spotlight) == 0 {
		for _, s := range finalShelves {
			if s.MediaType != "movie" {
				continue
			}
			for _, it := range s.Items {
				if it.BackdropPath == "" || it.Overview == "" {
					continue
				}
				spotlight = append(spotlight, SpotlightItem{
					ID:           it.ID,
					MediaType:    "movie",
					Title:        it.DisplayTitle(),
					Overview:     it.Overview,
					BackdropPath: it.BackdropPath,
					ReleaseDate:  it.ReleaseDate,
					VoteAverage:  it.VoteAverage,
				})
				if len(spotlight) >= 10 {
					break
				}
			}
			if len(spotlight) > 0 {
				break
			}
		}
	}

	// Enrich Spotlight items with YouTube trailer keys concurrently via lightweight /videos.
	var swg sync.WaitGroup
	for i := range spotlight {
		swg.Add(1)
		go func(idx int) {
			defer swg.Done()
			if vids, err := h.client.GetVideos("movie", spotlight[idx].ID); err == nil && vids != nil {
				if tr := vids.Trailer(); tr != nil {
					spotlight[idx].TrailerKey = tr.Key
				}
			}
		}(i)
	}
	swg.Wait()

	resp := HomeCatalogResponse{
		Spotlight: spotlight,
		Shelves:   finalShelves,
		Directors: directors,
	}
	if len(finalShelves) > 0 {
		h.catalogCache.set(cacheKey, resp, catalogCacheTTL)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *TMDBHandler) GetShelf(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	def, ok := findShelfDef(slug)
	if !ok {
		writeJSONError(w, "unknown catalog shelf", http.StatusNotFound)
		return
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}

	payload, err := h.fetchShelf(def, page)
	if err != nil {
		log.Printf("Catalog shelf %s error: %v", slug, err)
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

func (h *TMDBHandler) GetDirector(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil || id <= 0 {
		writeJSONError(w, "invalid director id", http.StatusBadRequest)
		return
	}

	cacheKey := fmt.Sprintf("director:%d", id)
	if v, ok := h.catalogCache.get(cacheKey); ok {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
		return
	}

	person, err := h.client.GetPersonDetails(id)
	if err != nil {
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}
	films, err := h.client.GetDirectedMovies(id)
	if err != nil {
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}

	resp := DirectorResponse{Person: person, Films: films}
	h.catalogCache.set(cacheKey, resp, catalogCacheTTL)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *TMDBHandler) GetPerson(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil || id <= 0 {
		writeJSONError(w, "invalid person id", http.StatusBadRequest)
		return
	}

	cacheKey := fmt.Sprintf("person:%d", id)
	if v, ok := h.catalogCache.get(cacheKey); ok {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
		return
	}

	person, err := h.client.GetPersonDetails(id)
	if err != nil {
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}
	filmography, err := h.client.GetCombinedCredits(id)
	if err != nil {
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}

	resp := PersonResponse{
		Person:    person,
		Acting:    filmography.Acting,
		Directing: filmography.Directing,
		Crew:      filmography.Crew,
	}
	h.catalogCache.set(cacheKey, resp, catalogCacheTTL)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

type PreviewVideoResponse struct {
	Key  string `json:"key"`
	Type string `json:"type,omitempty"`
}

// GetPreviewVideo returns the best YouTube trailer/teaser key for a movie or TV
// show (cached in memory for 30m) to power hover-to-preview cards.
func (h *TMDBHandler) GetPreviewVideo(w http.ResponseWriter, r *http.Request) {
	mediaType := chi.URLParam(r, "type")
	if mediaType != "movie" && mediaType != "tv" {
		writeJSONError(w, "type must be movie or tv", http.StatusBadRequest)
		return
	}
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil || id <= 0 {
		writeJSONError(w, "invalid id", http.StatusBadRequest)
		return
	}

	cacheKey := fmt.Sprintf("preview:%s:%d", mediaType, id)
	if v, ok := h.catalogCache.get(cacheKey); ok {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
		return
	}

	vids, err := h.client.GetVideos(mediaType, id)
	if err != nil {
		writeJSONError(w, cleanTMDBError(err), http.StatusBadGateway)
		return
	}

	var resp PreviewVideoResponse
	if v := vids.Trailer(); v != nil {
		resp.Key = v.Key
		resp.Type = v.Type
	} else if v := vids.ShortClip(); v != nil {
		resp.Key = v.Key
		resp.Type = v.Type
	}

	h.catalogCache.set(cacheKey, resp, catalogCacheTTL)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func cloneValues(in url.Values) url.Values {
	out := url.Values{}
	for k, vals := range in {
		out[k] = append([]string(nil), vals...)
	}
	return out
}
