package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/unedtamps/orbit/internal/fetcher"
	"github.com/unedtamps/orbit/internal/store"
	"github.com/unedtamps/orbit/internal/tmdb"
	"github.com/unedtamps/orbit/pkg/jacket"
)

func TestGetMoviesResolvesViaTMDBAndHitsDBCache(t *testing.T) {
	var tmdbCalls, jackettCalls atomic.Int32

	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tmdbCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/search/movie" {
			_, _ = w.Write([]byte(`{"page":1,"results":[{"id":120,"title":"The Lord of the Rings: The Fellowship of the Ring","release_date":"2001-12-18"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer tmdbSrv.Close()

	jackettSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jackettCalls.Add(1)
		http.Error(w, "should not be called on cache hit", http.StatusInternalServerError)
	}))
	defer jackettSrv.Close()

	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open() error: %v", err)
	}
	defer s.Close()

	// Pre-populate SQLite as if the movie was previously viewed in the Web UI.
	err = s.Save(
		context.Background(),
		store.LookupKey{MediaType: store.MediaTypeMovie, TMDBID: 120},
		store.Metadata{Title: "The Lord of the Rings: The Fellowship of the Ring", IMDbID: "tt0120737"},
		[]jacket.Result{
			{
				InfoHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				Title:    "The.Lord.of.the.Rings.The.Fellowship.of.the.Ring.2001.2160p.UHD",
				Quality:  "4K",
				Seeders:  300,
			},
		},
	)
	if err != nil {
		t.Fatalf("seed Save() error: %v", err)
	}

	jClient, _ := jacket.New(jacket.Settings{ApiURL: jackettSrv.URL, ApiKey: "k", Client: jackettSrv.Client()})
	h := New(fetcher.New(jClient, jackettSrv.URL, "k"), tmdb.NewClientWithBaseURL("k", tmdbSrv.URL), s, 24*time.Hour, nil)

	r := chi.NewRouter()
	r.Get("/api/movies/search/{query}", h.GetMovies)

	// 1st call with partial/short phrasing -> TMDB resolves to 120 -> SQLite HIT (0 Jackett calls).
	req1 := httptest.NewRequest(http.MethodGet, "/api/movies/search/fellowship%20of%20the%20ring", nil)
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, req1)

	if rec1.Code != http.StatusOK {
		t.Fatalf("1st status = %d, body = %s", rec1.Code, rec1.Body.String())
	}
	if rec1.Header().Get("X-Orbit-Cache") != "HIT" {
		t.Errorf("X-Orbit-Cache = %q, want HIT", rec1.Header().Get("X-Orbit-Cache"))
	}
	if rec1.Header().Get("X-Orbit-TMDB-ID") != "120" {
		t.Errorf("X-Orbit-TMDB-ID = %q, want 120", rec1.Header().Get("X-Orbit-TMDB-ID"))
	}
	if jackettCalls.Load() != 0 {
		t.Fatalf("expected 0 Jackett calls on DB hit, got %d", jackettCalls.Load())
	}
	if tmdbCalls.Load() != 1 {
		t.Fatalf("expected 1 TMDB call on first alias lookup, got %d", tmdbCalls.Load())
	}

	var results []jacket.Result
	if err := json.Unmarshal(rec1.Body.Bytes(), &results); err != nil || len(results) != 1 || results[0].Quality != "4K" {
		t.Fatalf("unexpected JSON body: %s", rec1.Body.String())
	}

	// 2nd call with same query -> alias hit -> 0 new TMDB calls AND 0 Jackett calls!
	req2 := httptest.NewRequest(http.MethodGet, "/api/movies/search/fellowship%20of%20the%20ring", nil)
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)

	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Orbit-Cache") != "HIT" {
		t.Fatalf("2nd call failed: status=%d cache=%q", rec2.Code, rec2.Header().Get("X-Orbit-Cache"))
	}
	if tmdbCalls.Load() != 1 {
		t.Fatalf("expected 0 additional TMDB calls via query_aliases, got total %d", tmdbCalls.Load())
	}
	if jackettCalls.Load() != 0 {
		t.Fatalf("expected 0 Jackett calls, got %d", jackettCalls.Load())
	}
}

func TestGetMoviesCacheMissSavesAndSharesAcrossPhrasings(t *testing.T) {
	var jackettCalls atomic.Int32

	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search/movie":
			_, _ = w.Write([]byte(`{"page":1,"results":[{"id":27205,"title":"Inception","release_date":"2010-07-16"}]}`))
		case "/movie/27205":
			_, _ = w.Write([]byte(`{"id":27205,"imdb_id":"tt1375666","title":"Inception","original_title":"Inception","release_date":"2010-07-16"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer tmdbSrv.Close()

	jackettSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jackettCalls.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?>
<rss version="1.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Inception.2010.1080p.BluRay</title>
      <torznab:attr name="infohash" value="224bf45881252643dfc2e71abc7b2660a21c68c4" />
      <torznab:attr name="seeders" value="150" />
    </item>
  </channel>
</rss>`))
	}))
	defer jackettSrv.Close()

	s, _ := store.Open(":memory:")
	defer s.Close()

	jClient, _ := jacket.New(jacket.Settings{ApiURL: jackettSrv.URL, ApiKey: "k", Client: jackettSrv.Client()})
	h := New(fetcher.New(jClient, jackettSrv.URL, "k"), tmdb.NewClientWithBaseURL("k", tmdbSrv.URL), s, 24*time.Hour, nil)

	r := chi.NewRouter()
	r.Get("/api/movies/search/{query}", h.GetMovies)

	// 1st call: miss -> fetches from Jackett & caches under tmdb_id=27205.
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/movies/search/inception", nil))
	if rec1.Code != http.StatusOK || rec1.Header().Get("X-Orbit-Cache") != "MISS" {
		t.Fatalf("1st call status=%d cache=%q body=%s", rec1.Code, rec1.Header().Get("X-Orbit-Cache"), rec1.Body.String())
	}
	callsAfterFirst := jackettCalls.Load()
	if callsAfterFirst == 0 {
		t.Fatal("expected Jackett call on cache miss")
	}

	// 2nd call with DIFFERENT phrasing ("inception 2010") -> TMDB resolves to 27205 -> DB HIT!
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/movies/search/inception%202010", nil))
	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Orbit-Cache") != "HIT" {
		t.Fatalf("2nd call status=%d cache=%q", rec2.Code, rec2.Header().Get("X-Orbit-Cache"))
	}
	if jackettCalls.Load() != callsAfterFirst {
		t.Fatalf("expected 0 new Jackett calls for second phrasing, got %d vs %d", jackettCalls.Load(), callsAfterFirst)
	}

	// 3rd call with ?refresh=1 -> bypasses cache and calls Jackett again.
	rec3 := httptest.NewRecorder()
	r.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/api/movies/search/inception?refresh=1", nil))
	if rec3.Code != http.StatusOK || rec3.Header().Get("X-Orbit-Cache") != "MISS" {
		t.Fatalf("3rd call status=%d cache=%q", rec3.Code, rec3.Header().Get("X-Orbit-Cache"))
	}
	if jackettCalls.Load() <= callsAfterFirst {
		t.Fatal("expected refresh=1 to call Jackett")
	}
}

func TestGetTVResolvesViaTMDBAndCaches(t *testing.T) {
	var tmdbCalls, jackettCalls atomic.Int32

	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tmdbCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/search/tv" {
			_, _ = w.Write([]byte(`{"page":1,"results":[{"id":95396,"name":"Severance","first_air_date":"2022-02-18"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer tmdbSrv.Close()

	jackettSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jackettCalls.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?>
<rss version="1.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Severance.S01.1080p.WEB-DL</title>
      <torznab:attr name="infohash" value="bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" />
      <torznab:attr name="seeders" value="90" />
    </item>
  </channel>
</rss>`))
	}))
	defer jackettSrv.Close()

	s, _ := store.Open(":memory:")
	defer s.Close()

	jClient, _ := jacket.New(jacket.Settings{ApiURL: jackettSrv.URL, ApiKey: "k", Client: jackettSrv.Client()})
	h := New(fetcher.New(jClient, jackettSrv.URL, "k"), tmdb.NewClientWithBaseURL("k", tmdbSrv.URL), s, 24*time.Hour, nil)

	r := chi.NewRouter()
	r.Get("/api/tv/search/{query}", h.GetTV)

	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/tv/search/severance", nil))
	if rec1.Code != http.StatusOK || rec1.Header().Get("X-Orbit-Cache") != "MISS" || rec1.Header().Get("X-Orbit-TMDB-ID") != "95396" {
		t.Fatalf("1st TV call failed: status=%d cache=%q tmdb=%q", rec1.Code, rec1.Header().Get("X-Orbit-Cache"), rec1.Header().Get("X-Orbit-TMDB-ID"))
	}
	jCalls1 := jackettCalls.Load()
	tCalls1 := tmdbCalls.Load()

	// 2nd TV call -> alias hit + SQLite hit -> 0 new TMDB calls & 0 new Jackett calls.
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/tv/search/severance", nil))
	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Orbit-Cache") != "HIT" {
		t.Fatalf("2nd TV call failed: status=%d cache=%q", rec2.Code, rec2.Header().Get("X-Orbit-Cache"))
	}
	if tmdbCalls.Load() != tCalls1 || jackettCalls.Load() != jCalls1 {
		t.Fatalf("expected 0 new calls on 2nd TV search; tmdb=%d/%d jackett=%d/%d", tmdbCalls.Load(), tCalls1, jackettCalls.Load(), jCalls1)
	}
}

func TestGetMovieMagnetsJSONByTMDBID(t *testing.T) {
	var tmdbCalls, jackettCalls atomic.Int32

	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tmdbCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/movie/27205" {
			_, _ = w.Write([]byte(`{"id":27205,"imdb_id":"tt1375666","title":"Inception","original_title":"Inception","release_date":"2010-07-16"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer tmdbSrv.Close()

	jackettSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jackettCalls.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?>
<rss version="1.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Inception.2010.1080p.BluRay</title>
      <torznab:attr name="infohash" value="224bf45881252643dfc2e71abc7b2660a21c68c4" />
      <torznab:attr name="seeders" value="200" />
    </item>
  </channel>
</rss>`))
	}))
	defer jackettSrv.Close()

	s, _ := store.Open(":memory:")
	defer s.Close()

	jClient, _ := jacket.New(jacket.Settings{ApiURL: jackettSrv.URL, ApiKey: "k", Client: jackettSrv.Client()})
	h := New(fetcher.New(jClient, jackettSrv.URL, "k"), tmdb.NewClientWithBaseURL("k", tmdbSrv.URL), s, 24*time.Hour, nil)

	r := chi.NewRouter()
	r.Get("/api/movie/{id}/magnets", h.GetMovieMagnetsJSON)

	// Invalid ID -> 400.
	recBad := httptest.NewRecorder()
	r.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "/api/movie/abc/magnets", nil))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid id, got %d", recBad.Code)
	}

	// 1st call -> MISS -> fetches TMDB + Jackett -> saves to SQLite.
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/movie/27205/magnets", nil))
	if rec1.Code != http.StatusOK || rec1.Header().Get("X-Orbit-Cache") != "MISS" {
		t.Fatalf("1st call failed: status=%d cache=%q body=%s", rec1.Code, rec1.Header().Get("X-Orbit-Cache"), rec1.Body.String())
	}
	var got []jacket.Result
	if err := json.Unmarshal(rec1.Body.Bytes(), &got); err != nil || len(got) != 1 || got[0].Quality != "1080p" {
		t.Fatalf("unexpected JSON: %s", rec1.Body.String())
	}
	t1, j1 := tmdbCalls.Load(), jackettCalls.Load()

	// 2nd call -> SQLite HIT -> 0 TMDB calls and 0 Jackett calls.
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/movie/27205/magnets", nil))
	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Orbit-Cache") != "HIT" {
		t.Fatalf("2nd call failed: status=%d cache=%q", rec2.Code, rec2.Header().Get("X-Orbit-Cache"))
	}
	if tmdbCalls.Load() != t1 || jackettCalls.Load() != j1 {
		t.Fatalf("expected 0 new upstream calls on cache hit")
	}
}

func TestGetEpisodeMagnetsJSONByTMDBID(t *testing.T) {
	var tmdbCalls, jackettCalls atomic.Int32

	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tmdbCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/tv/95396":
			_, _ = w.Write([]byte(`{"id":95396,"name":"Severance"}`))
		case "/tv/95396/season/1":
			_, _ = w.Write([]byte(`{"season_number":1,"episodes":[{"episode_number":1,"name":"Good News About Hell"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer tmdbSrv.Close()

	jackettSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jackettCalls.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?>
<rss version="1.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Severance.S01E01.1080p.WEB-DL</title>
      <torznab:attr name="infohash" value="cccccccccccccccccccccccccccccccccccccccc" />
      <torznab:attr name="seeders" value="110" />
    </item>
  </channel>
</rss>`))
	}))
	defer jackettSrv.Close()

	s, _ := store.Open(":memory:")
	defer s.Close()

	jClient, _ := jacket.New(jacket.Settings{ApiURL: jackettSrv.URL, ApiKey: "k", Client: jackettSrv.Client()})
	h := New(fetcher.New(jClient, jackettSrv.URL, "k"), tmdb.NewClientWithBaseURL("k", tmdbSrv.URL), s, 24*time.Hour, nil)

	r := chi.NewRouter()
	r.Get("/api/tv/{id}/season/{season}/episode/{episode}/magnets", h.GetEpisodeMagnetsJSON)

	// 1st call -> MISS -> fetches TMDB + Jackett -> saves to SQLite.
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/tv/95396/season/1/episode/1/magnets", nil))
	if rec1.Code != http.StatusOK || rec1.Header().Get("X-Orbit-Cache") != "MISS" {
		t.Fatalf("1st episode call failed: status=%d cache=%q body=%s", rec1.Code, rec1.Header().Get("X-Orbit-Cache"), rec1.Body.String())
	}
	t1, j1 := tmdbCalls.Load(), jackettCalls.Load()

	// 2nd call -> SQLite HIT -> 0 new upstream calls.
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/tv/95396/season/1/episode/1/magnets", nil))
	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Orbit-Cache") != "HIT" {
		t.Fatalf("2nd episode call failed: status=%d cache=%q", rec2.Code, rec2.Header().Get("X-Orbit-Cache"))
	}
	if tmdbCalls.Load() != t1 || jackettCalls.Load() != j1 {
		t.Fatalf("expected 0 new upstream calls on episode cache hit")
	}
}

func TestFetchEpisodeWithSeasonPacksUnpacksMultiFileTorrent(t *testing.T) {
	bstr := func(s string) string { return fmt.Sprintf("%d:%s", len(s), s) }
	bint := func(n int64) string { return fmt.Sprintf("i%de", n) }

	// Multi-file season pack .torrent containing S01E01 (idx 0) and S01E02 (idx 1).
	f0 := "d" + bstr("length") + bint(1100000000) + bstr("path") + "l" + bstr("Severance.S01E01.1080p.mkv") + "ee"
	f1 := "d" + bstr("length") + bint(1300000000) + bstr("path") + "l" + bstr("Severance.S01E02.1080p.mkv") + "ee"
	info := "d" + bstr("files") + "l" + f0 + f1 + "e" +
		bstr("name") + bstr("Severance.S01.1080p.WEB-DL") +
		bstr("piece length") + bint(262144) +
		bstr("pieces") + bstr(strings.Repeat("a", 20)) + "e"
	rawTorrent := []byte("d" + bstr("info") + info + "e")

	var jackettURL string
	jackettSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/dl/rutor/") {
			w.Header().Set("Content-Type", "application/x-bittorrent")
			_, _ = w.Write(rawTorrent)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		if r.URL.Query().Get("t") == "tvsearch" {
			xml := fmt.Sprintf(`<?xml version="1.0"?>
<rss version="1.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Severance.S01.1080p.WEB-DL</title>
      <jackettindexer id="rutor">Rutor</jackettindexer>
      <link>%s/dl/rutor/?jackett_apikey=k&amp;path=pack1</link>
      <size>10000000000</size>
      <files>2</files>
      <torznab:attr name="seeders" value="90" />
    </item>
    <item>
      <title>Severance.S01.Complete.2160p.WEB-DL</title>
      <jackettindexer id="thepiratebay">TPB</jackettindexer>
      <link>magnet:?xt=urn:btih:dddddddddddddddddddddddddddddddddddddddd</link>
      <size>25000000000</size>
      <torznab:attr name="infohash" value="dddddddddddddddddddddddddddddddddddddddd" />
      <torznab:attr name="magneturl" value="magnet:?xt=urn:btih:dddddddddddddddddddddddddddddddddddddddd" />
      <torznab:attr name="seeders" value="400" />
    </item>
  </channel>
</rss>`, jackettURL)
			_, _ = w.Write([]byte(xml))
			return
		}
		_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="1.0"><channel></channel></rss>`))
	}))
	defer jackettSrv.Close()
	jackettURL = jackettSrv.URL

	s, _ := store.Open(":memory:")
	defer s.Close()

	jClient, _ := jacket.New(jacket.Settings{ApiURL: jackettSrv.URL, ApiKey: "k", Client: jackettSrv.Client()})
	f := fetcher.New(jClient, jackettSrv.URL, "k")

	results, err := fetchEpisodeWithSeasonPacks(context.Background(), f, s, 24*time.Hour, 95396, "Severance", 1, 2, "Half Loop", false)
	if err != nil {
		t.Fatalf("fetchEpisodeWithSeasonPacks() error: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results (1 unpacked episode + 1 bare season pack), got %d: %+v", len(results), results)
	}
	if results[0].PackType != "episode" || results[0].Title != "Severance.S01E02.1080p.mkv" || results[0].Size != 1300000000 || !strings.Contains(results[0].MagnetURI, "&so=1") {
		t.Errorf("unexpected unpacked episode result[0]: %+v", results[0])
	}
	if results[1].PackType != "season" || results[1].Title != "Severance.S01.Complete.2160p.WEB-DL" {
		t.Errorf("unexpected bare season pack result[1]: %+v", results[1])
	}
}

func TestSeparateTVAPIEndpointsEpisodeOnlyVsSingleSeasonPack(t *testing.T) {
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/tv/95396":
			_, _ = w.Write([]byte(`{"id":95396,"name":"Severance"}`))
		case "/tv/95396/season/1":
			_, _ = w.Write([]byte(`{"season_number":1,"episodes":[{"episode_number":1,"name":"Good News About Hell"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer tmdbSrv.Close()

	jackettSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?>
<rss version="1.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Severance.S01E01.1080p.WEB-DL</title>
      <torznab:attr name="infohash" value="1111111111111111111111111111111111111111" />
      <torznab:attr name="seeders" value="120" />
    </item>
    <item>
      <title>Severance.S01E01-E08.1080p.WEB-DL</title>
      <torznab:attr name="infohash" value="2222222222222222222222222222222222222222" />
      <torznab:attr name="seeders" value="250" />
    </item>
    <item>
      <title>Severance.S01.Complete.2160p.WEB-DL</title>
      <torznab:attr name="infohash" value="3333333333333333333333333333333333333333" />
      <torznab:attr name="seeders" value="400" />
    </item>
    <item>
      <title>Severance.S01-S02.Complete.1080p.WEB-DL</title>
      <torznab:attr name="infohash" value="4444444444444444444444444444444444444444" />
      <torznab:attr name="seeders" value="500" />
    </item>
  </channel>
</rss>`))
	}))
	defer jackettSrv.Close()

	s, _ := store.Open(":memory:")
	defer s.Close()

	jClient, _ := jacket.New(jacket.Settings{ApiURL: jackettSrv.URL, ApiKey: "k", Client: jackettSrv.Client()})
	h := New(fetcher.New(jClient, jackettSrv.URL, "k"), tmdb.NewClientWithBaseURL("k", tmdbSrv.URL), s, 24*time.Hour, nil)

	r := chi.NewRouter()
	r.Get("/api/tv/{id}/season/{season}/episode/{episode}/magnets", h.GetEpisodeMagnetsJSON)
	r.Get("/api/tv/{id}/season/{season}/pack", h.GetSeasonPackJSON)

	// 1. Episode endpoint -> ONLY single episode (no batch, season, or series packs).
	recEp := httptest.NewRecorder()
	r.ServeHTTP(recEp, httptest.NewRequest(http.MethodGet, "/api/tv/95396/season/1/episode/1/magnets", nil))
	if recEp.Code != http.StatusOK {
		t.Fatalf("episode status = %d, body = %s", recEp.Code, recEp.Body.String())
	}
	var epResults []jacket.Result
	if err := json.Unmarshal(recEp.Body.Bytes(), &epResults); err != nil {
		t.Fatalf("unmarshal ep: %v", err)
	}
	if len(epResults) != 1 || epResults[0].PackType != "episode" || epResults[0].Title != "Severance.S01E01.1080p.WEB-DL" {
		t.Fatalf("expected strictly 1 episode result, got: %+v", epResults)
	}

	// 2. 1-Season pack endpoint -> ONLY single-season pack (no batch, multi-season, or single episode).
	recPack := httptest.NewRecorder()
	r.ServeHTTP(recPack, httptest.NewRequest(http.MethodGet, "/api/tv/95396/season/1/pack", nil))
	if recPack.Code != http.StatusOK {
		t.Fatalf("pack status = %d, body = %s", recPack.Code, recPack.Body.String())
	}
	var packResults []jacket.Result
	if err := json.Unmarshal(recPack.Body.Bytes(), &packResults); err != nil {
		t.Fatalf("unmarshal pack: %v", err)
	}
	if len(packResults) != 1 || packResults[0].PackType != "season" || packResults[0].Title != "Severance.S01.Complete.2160p.WEB-DL" {
		t.Fatalf("expected strictly 1 single-season pack result, got: %+v", packResults)
	}

	// 3. Second call to /pack -> SQLite HIT!
	recPack2 := httptest.NewRecorder()
	r.ServeHTTP(recPack2, httptest.NewRequest(http.MethodGet, "/api/tv/95396/season/1/pack", nil))
	if recPack2.Code != http.StatusOK || recPack2.Header().Get("X-Orbit-Cache") != "HIT" {
		t.Fatalf("expected 2nd /pack call cache HIT, got status=%d cache=%q", recPack2.Code, recPack2.Header().Get("X-Orbit-Cache"))
	}
}
