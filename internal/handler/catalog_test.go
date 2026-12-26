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

func TestPersonAndTypedSearchEndpoints(t *testing.T) {
	var tmdbHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tmdbHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/person/525/combined_credits":
			_, _ = w.Write([]byte(`{
				"cast": [
					{"id": 1, "media_type": "movie", "title": "Movie A", "poster_path": "/a.jpg", "vote_count": 10, "popularity": 5}
				],
				"crew": [
					{"id": 2, "media_type": "movie", "title": "Directed Film", "job": "Director", "poster_path": "/b.jpg", "vote_count": 20, "popularity": 6}
				]
			}`))
		case r.URL.Path == "/person/525":
			_, _ = w.Write([]byte(`{"id":525,"name":"Christopher Nolan","profile_path":"/nolan.jpg"}`))
		case r.URL.Path == "/search/person":
			_, _ = w.Write([]byte(`{"page":1,"results":[{"id":525,"name":"Christopher Nolan","profile_path":"/nolan.jpg","known_for_department":"Directing"}]}`))
		case r.URL.Path == "/search/movie":
			_, _ = w.Write([]byte(`{"page":1,"results":[{"id":101,"title":"Inception"}]}`))
		case r.URL.Path == "/search/tv":
			_, _ = w.Write([]byte(`{"page":1,"results":[{"id":303,"name":"Severance"}]}`))
		case r.URL.Path == "/search/multi":
			_, _ = w.Write([]byte(`{"page":1,"results":[{"id":101,"title":"Inception","media_type":"movie"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmdbH := NewTMDBHandler(tmdb.NewClientWithBaseURL("k", srv.URL))

	r := chi.NewRouter()
	r.Get("/api/person/{id}", tmdbH.GetPerson)
	r.Get("/api/search", tmdbH.Search)

	// 1. Person endpoint returns bio plus grouped filmography and caches.
	recPerson := httptest.NewRecorder()
	r.ServeHTTP(recPerson, httptest.NewRequest(http.MethodGet, "/api/person/525", nil))
	if recPerson.Code != http.StatusOK {
		t.Fatalf("person status = %d, body = %s", recPerson.Code, recPerson.Body.String())
	}
	var person PersonResponse
	if err := json.Unmarshal(recPerson.Body.Bytes(), &person); err != nil {
		t.Fatalf("unmarshal person: %v", err)
	}
	if person.Person == nil || person.Person.Name != "Christopher Nolan" {
		t.Fatalf("unexpected person payload: %s", recPerson.Body.String())
	}
	if len(person.Acting) != 1 || len(person.Directing) != 1 || len(person.Crew) != 0 {
		t.Fatalf("unexpected filmography groups: %s", recPerson.Body.String())
	}
	if person.Directing[0].Title != "Directed Film" {
		t.Errorf("unexpected directing entry: %+v", person.Directing[0])
	}

	hitsAfterPerson := tmdbHits.Load()
	recPerson2 := httptest.NewRecorder()
	r.ServeHTTP(recPerson2, httptest.NewRequest(http.MethodGet, "/api/person/525", nil))
	if recPerson2.Code != http.StatusOK || tmdbHits.Load() != hitsAfterPerson {
		t.Fatalf("expected 2nd person call to hit cache (new hits=%d)", tmdbHits.Load()-hitsAfterPerson)
	}

	// 2. type=person routes to /search/person and backfills media_type.
	recSearchPerson := httptest.NewRecorder()
	r.ServeHTTP(recSearchPerson, httptest.NewRequest(http.MethodGet, "/api/search?q=nolan&type=person", nil))
	if recSearchPerson.Code != http.StatusOK {
		t.Fatalf("search person status = %d, body = %s", recSearchPerson.Code, recSearchPerson.Body.String())
	}
	var personSearch tmdb.MultiSearchResponse
	if err := json.Unmarshal(recSearchPerson.Body.Bytes(), &personSearch); err != nil {
		t.Fatalf("unmarshal person search: %v", err)
	}
	if len(personSearch.Results) != 1 || personSearch.Results[0].MediaType != "person" {
		t.Fatalf("expected person media_type backfill, got %+v", personSearch.Results)
	}

	// 3. type=movie routes to /search/movie and backfills media_type.
	recSearchMovie := httptest.NewRecorder()
	r.ServeHTTP(recSearchMovie, httptest.NewRequest(http.MethodGet, "/api/search?q=inception&type=movie", nil))
	if recSearchMovie.Code != http.StatusOK {
		t.Fatalf("search movie status = %d, body = %s", recSearchMovie.Code, recSearchMovie.Body.String())
	}
	var movieSearch tmdb.MultiSearchResponse
	if err := json.Unmarshal(recSearchMovie.Body.Bytes(), &movieSearch); err != nil {
		t.Fatalf("unmarshal movie search: %v", err)
	}
	if len(movieSearch.Results) != 1 || movieSearch.Results[0].MediaType != "movie" {
		t.Fatalf("expected movie media_type backfill, got %+v", movieSearch.Results)
	}

	// 4. type=tv routes to /search/tv and backfills media_type.
	recSearchTV := httptest.NewRecorder()
	r.ServeHTTP(recSearchTV, httptest.NewRequest(http.MethodGet, "/api/search?q=severance&type=tv", nil))
	if recSearchTV.Code != http.StatusOK {
		t.Fatalf("search tv status = %d, body = %s", recSearchTV.Code, recSearchTV.Body.String())
	}
	var tvSearch tmdb.MultiSearchResponse
	if err := json.Unmarshal(recSearchTV.Body.Bytes(), &tvSearch); err != nil {
		t.Fatalf("unmarshal tv search: %v", err)
	}
	if len(tvSearch.Results) != 1 || tvSearch.Results[0].MediaType != "tv" {
		t.Fatalf("expected tv media_type backfill, got %+v", tvSearch.Results)
	}

	// 5. Invalid type returns 400.
	recInvalid := httptest.NewRecorder()
	r.ServeHTTP(recInvalid, httptest.NewRequest(http.MethodGet, "/api/search?q=x&type=show", nil))
	if recInvalid.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid type, got %d", recInvalid.Code)
	}
}

func TestDirectorsEndpointAndEssentialClassicsShelf(t *testing.T) {
	var tmdbHits atomic.Int32
	var active atomic.Int32
	var maxActive atomic.Int32
	var sawClassicsQuery atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := active.Add(1)
		defer active.Add(-1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}

		tmdbHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/discover/movie":
			q := r.URL.Query()
			if q.Get("primary_release_date.lte") == "1990-12-31" && q.Get("sort_by") == "vote_average.desc" && q.Get("vote_count.gte") == "500" {
				sawClassicsQuery.Store(true)
			}
			_, _ = w.Write([]byte(`{"page":1,"total_pages":5,"results":[{"id":346,"title":"Seven Samurai","overview":"A samurai tale.","backdrop_path":"/ss.jpg","release_date":"1954-04-26","vote_average":8.5}]}`))
		case strings.HasPrefix(r.URL.Path, "/person/") && strings.HasSuffix(r.URL.Path, "/movie_credits"):
			_, _ = w.Write([]byte(`{"crew":[{"id":346,"title":"Seven Samurai","job":"Director","backdrop_path":"/ss.jpg","release_date":"1954-04-26","popularity":50}]}`))
		case strings.HasPrefix(r.URL.Path, "/person/"):
			_, _ = w.Write([]byte(`{"id":5026,"name":"Akira Kurosawa","profile_path":"/ak.jpg"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmdbH := NewTMDBHandler(tmdb.NewClientWithBaseURL("k", srv.URL))

	r := chi.NewRouter()
	r.Get("/api/directors", tmdbH.GetDirectors)
	r.Get("/api/catalog/shelf/{slug}", tmdbH.GetShelf)

	// 1. Verify essential-classics shelf exists and sends expected discover params.
	recShelf := httptest.NewRecorder()
	r.ServeHTTP(recShelf, httptest.NewRequest(http.MethodGet, "/api/catalog/shelf/essential-classics?page=1", nil))
	if recShelf.Code != http.StatusOK {
		t.Fatalf("essential-classics status = %d, body = %s", recShelf.Code, recShelf.Body.String())
	}
	if !sawClassicsQuery.Load() {
		t.Fatalf("expected essential-classics TMDB discover params to be sent")
	}

	// 2. GET /api/directors returns all directors with era metadata and caches.
	recAll := httptest.NewRecorder()
	r.ServeHTTP(recAll, httptest.NewRequest(http.MethodGet, "/api/directors", nil))
	if recAll.Code != http.StatusOK {
		t.Fatalf("directors status = %d, body = %s", recAll.Code, recAll.Body.String())
	}
	var all []DirectorCard
	if err := json.Unmarshal(recAll.Body.Bytes(), &all); err != nil {
		t.Fatalf("unmarshal all directors: %v", err)
	}
	if len(all) != len(allDirectors) {
		t.Fatalf("expected %d directors, got %d", len(allDirectors), len(all))
	}
	if maxActive.Load() > 8 {
		t.Fatalf("expected bounded concurrency <= 8, observed %d", maxActive.Load())
	}
	for _, d := range all {
		if d.Era != "classic" && d.Era != "contemporary" {
			t.Fatalf("unexpected era %q on director %s (%d)", d.Era, d.Name, d.ID)
		}
		if d.ProfilePath == "" || d.BackdropPath == "" || d.FilmCount != 1 {
			t.Fatalf("director card not enriched: %+v", d)
		}
	}

	hitsAfterAll := tmdbHits.Load()

	// 3. ?era=all, ?era=classic, and ?era=contemporary all hit cache (0 new TMDB requests).
	recEraAll := httptest.NewRecorder()
	r.ServeHTTP(recEraAll, httptest.NewRequest(http.MethodGet, "/api/directors?era=all", nil))
	if recEraAll.Code != http.StatusOK {
		t.Fatalf("directors?era=all status = %d", recEraAll.Code)
	}

	recClassic := httptest.NewRecorder()
	r.ServeHTTP(recClassic, httptest.NewRequest(http.MethodGet, "/api/directors?era=classic", nil))
	if recClassic.Code != http.StatusOK {
		t.Fatalf("directors?era=classic status = %d", recClassic.Code)
	}
	var classics []DirectorCard
	if err := json.Unmarshal(recClassic.Body.Bytes(), &classics); err != nil {
		t.Fatalf("unmarshal classics: %v", err)
	}
	if len(classics) == 0 {
		t.Fatalf("expected classic directors")
	}
	for _, d := range classics {
		if d.Era != "classic" {
			t.Fatalf("expected era=classic, got %+v", d)
		}
	}

	recContemp := httptest.NewRecorder()
	r.ServeHTTP(recContemp, httptest.NewRequest(http.MethodGet, "/api/directors?era=contemporary", nil))
	if recContemp.Code != http.StatusOK {
		t.Fatalf("directors?era=contemporary status = %d", recContemp.Code)
	}
	var contemp []DirectorCard
	if err := json.Unmarshal(recContemp.Body.Bytes(), &contemp); err != nil {
		t.Fatalf("unmarshal contemporary: %v", err)
	}
	if len(contemp) == 0 {
		t.Fatalf("expected contemporary directors")
	}
	for _, d := range contemp {
		if d.Era != "contemporary" {
			t.Fatalf("expected era=contemporary, got %+v", d)
		}
	}

	if len(classics)+len(contemp) != len(all) {
		t.Fatalf("expected classic (%d) + contemporary (%d) = all (%d)", len(classics), len(contemp), len(all))
	}
	if tmdbHits.Load() != hitsAfterAll {
		t.Fatalf("expected 0 new TMDB calls on cached /api/directors queries, got %d", tmdbHits.Load()-hitsAfterAll)
	}

	// 4. Invalid era returns 400.
	recBad := httptest.NewRecorder()
	r.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "/api/directors?era=silent", nil))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid era, got %d", recBad.Code)
	}
}

func TestDirectorsDynamicDiscoverPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/discover/movie":
			_, _ = w.Write([]byte(`{"page":1,"total_pages":10,"results":[
				{"id":9001,"title":"L'Atalante","release_date":"1934-09-14","backdrop_path":"/at.jpg"},
				{"id":9002,"title":"Seven Samurai","release_date":"1954-04-26","backdrop_path":"/ss.jpg"}
			]}`))
		case r.URL.Path == "/movie/9001":
			_, _ = w.Write([]byte(`{"id":9001,"title":"L'Atalante","release_date":"1934-09-14","backdrop_path":"/at.jpg","credits":{"crew":[
				{"id":99991,"name":"Jean Vigo","job":"Director","profile_path":"/vigo.jpg"}
			]}}`))
		case r.URL.Path == "/movie/9002":
			_, _ = w.Write([]byte(`{"id":9002,"title":"Seven Samurai","release_date":"1954-04-26","backdrop_path":"/ss.jpg","credits":{"crew":[
				{"id":5026,"name":"Akira Kurosawa","job":"Director","profile_path":"/ak.jpg"}
			]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmdbH := NewTMDBHandler(tmdb.NewClientWithBaseURL("k", srv.URL))
	r := chi.NewRouter()
	r.Get("/api/directors", tmdbH.GetDirectors)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/directors?era=classic&page=2", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("discover directors page 2 status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got []DirectorCard
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// Akira Kurosawa (5026) is deduplicated against curated allDirectors; Jean Vigo (99991) is returned!
	if len(got) != 1 || got[0].ID != 99991 || got[0].Name != "Jean Vigo" || got[0].Era != "classic" {
		t.Fatalf("unexpected discovered directors: %+v", got)
	}
}
