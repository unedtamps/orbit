package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/unedtamps/orbit/internal/tmdb"
)

func TestCatalogHomeShelfAndDirectorEndpoints(t *testing.T) {
	var tmdbHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tmdbHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/trending/movie/week":
			_, _ = w.Write([]byte(`{"page":1,"results":[
				{"id":101,"title":"Trend 1","overview":"Desc 1","backdrop_path":"/t1.jpg","release_date":"2024-01-01","vote_average":8.1},
				{"id":102,"title":"Trend 2","overview":"Desc 2","backdrop_path":"/t2.jpg","release_date":"2024-02-01","vote_average":8.2},
				{"id":103,"title":"Trend 3","overview":"Desc 3","backdrop_path":"/t3.jpg","release_date":"2024-03-01","vote_average":8.3},
				{"id":104,"title":"Trend 4","overview":"Desc 4","backdrop_path":"/t4.jpg","release_date":"2024-04-01","vote_average":8.4},
				{"id":105,"title":"Trend 5","overview":"Desc 5","backdrop_path":"/t5.jpg","release_date":"2024-05-01","vote_average":8.5},
				{"id":106,"title":"Trend 6","overview":"Desc 6","backdrop_path":"/t6.jpg","release_date":"2024-06-01","vote_average":8.6}
			]}`))
		case r.URL.Path == "/movie/now_playing":
			_, _ = w.Write([]byte(`{"page":1,"total_pages":2,"results":[{"id":101,"title":"Dune: Part Two","overview":"Paul Atreides unites with the Fremen.","backdrop_path":"/dune.jpg","release_date":"2024-02-27","vote_average":8.3}]}`))
		case r.URL.Path == "/discover/movie":
			_, _ = w.Write([]byte(`{"page":1,"total_pages":3,"results":[{"id":202,"title":"Mad Max: Fury Road","overview":"Fury Road.","backdrop_path":"/madmax.jpg","release_date":"2015-05-13","vote_average":7.6}]}`))
		case r.URL.Path == "/discover/tv":
			_, _ = w.Write([]byte(`{"page":1,"total_pages":2,"results":[{"id":303,"name":"Severance","overview":"Work-life split.","backdrop_path":"/sev.jpg","first_air_date":"2022-02-18","vote_average":8.4}]}`))
		case strings.HasPrefix(r.URL.Path, "/movie/") && strings.HasSuffix(r.URL.Path, "/videos"):
			_, _ = w.Write([]byte(`{"results":[{"key":"Way9Dexny3w","site":"YouTube","type":"Trailer","official":true}]}`))
		case strings.HasPrefix(r.URL.Path, "/person/") && strings.HasSuffix(r.URL.Path, "/movie_credits"):
			_, _ = w.Write([]byte(`{"crew":[{"id":1018,"title":"Mulholland Drive","job":"Director","backdrop_path":"/md.jpg","release_date":"2001-05-16","popularity":40}]}`))
		case strings.HasPrefix(r.URL.Path, "/person/"):
			_, _ = w.Write([]byte(`{"id":5602,"name":"David Lynch","biography":"Director bio.","profile_path":"/lynch.jpg"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmdbH := NewTMDBHandler(tmdb.NewClientWithBaseURL("k", srv.URL))

	r := chi.NewRouter()
	r.Get("/api/catalog/home", tmdbH.GetHomeCatalog)
	r.Get("/api/catalog/shelf/{slug}", tmdbH.GetShelf)
	r.Get("/api/director/{id}", tmdbH.GetDirector)
	r.Get("/api/preview/{type}/{id}", tmdbH.GetPreviewVideo)

	// 1. Home catalog builds Spotlight (capped at 5 trending movies with trailer keys), Shelves, and Directors.
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/catalog/home", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("home catalog status = %d, body = %s", rec1.Code, rec1.Body.String())
	}
	var home HomeCatalogResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &home); err != nil {
		t.Fatalf("unmarshal home: %v", err)
	}
	if len(home.Spotlight) != 6 || home.Spotlight[0].TrailerKey != "Way9Dexny3w" {
		t.Errorf("expected 6 trending spotlight items (under 10 cap) with trailer key, got len=%d %+v", len(home.Spotlight), home.Spotlight)
	}
	if len(home.Shelves) < 5 {
		t.Errorf("expected at least 5 curated shelves, got %d", len(home.Shelves))
	}
	if len(home.Directors) != len(featuredDirectors) {
		t.Errorf("expected %d featured directors, got %d", len(featuredDirectors), len(home.Directors))
	}

	hitsAfterWarm := tmdbHits.Load()

	// 2. Second home catalog call hits in-memory cache (0 new TMDB requests!).
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/catalog/home", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("2nd home catalog status = %d", rec2.Code)
	}
	if tmdbHits.Load() != hitsAfterWarm {
		t.Fatalf("expected 0 TMDB calls on cached home catalog, got %d new", tmdbHits.Load()-hitsAfterWarm)
	}

	// 3. Shelf endpoint hits cache populated by home catalog.
	recShelf := httptest.NewRecorder()
	r.ServeHTTP(recShelf, httptest.NewRequest(http.MethodGet, "/api/catalog/shelf/action-hot?page=1", nil))
	if recShelf.Code != http.StatusOK {
		t.Fatalf("shelf status = %d", recShelf.Code)
	}
	if tmdbHits.Load() != hitsAfterWarm {
		t.Fatalf("expected shelf page 1 to be cached already")
	}

	// 4. Unknown shelf returns 404.
	rec404 := httptest.NewRecorder()
	r.ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "/api/catalog/shelf/nope", nil))
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown shelf, got %d", rec404.Code)
	}

	// 5. Director endpoint returns bio + directed films and caches.
	recDir := httptest.NewRecorder()
	r.ServeHTTP(recDir, httptest.NewRequest(http.MethodGet, "/api/director/5602", nil))
	if recDir.Code != http.StatusOK {
		t.Fatalf("director status = %d", recDir.Code)
	}
	var dir DirectorResponse
	if err := json.Unmarshal(recDir.Body.Bytes(), &dir); err != nil || dir.Person == nil || len(dir.Films) != 1 {
		t.Fatalf("unexpected director payload: %s", recDir.Body.String())
	}

	// 6. Preview video endpoint returns trailer key and caches on 2nd call.
	recPrev1 := httptest.NewRecorder()
	r.ServeHTTP(recPrev1, httptest.NewRequest(http.MethodGet, "/api/preview/movie/101", nil))
	if recPrev1.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body = %s", recPrev1.Code, recPrev1.Body.String())
	}
	var prev PreviewVideoResponse
	if err := json.Unmarshal(recPrev1.Body.Bytes(), &prev); err != nil || prev.Key != "Way9Dexny3w" {
		t.Fatalf("unexpected preview response: %s", recPrev1.Body.String())
	}
	hitsBeforePrev2 := tmdbHits.Load()
	recPrev2 := httptest.NewRecorder()
	r.ServeHTTP(recPrev2, httptest.NewRequest(http.MethodGet, "/api/preview/movie/101", nil))
	if recPrev2.Code != http.StatusOK || tmdbHits.Load() != hitsBeforePrev2 {
		t.Fatalf("expected 2nd preview call to hit cache")
	}
}
