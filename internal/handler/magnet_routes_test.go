package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/unedtamps/orbit/internal/fetcher"
	"github.com/unedtamps/orbit/internal/store"
	"github.com/unedtamps/orbit/pkg/jacket"
)

func TestGetMovieMagnetsChecksDBBeforeJackett(t *testing.T) {
	var jackettCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jackettCalls.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?>
<rss version="1.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Inception.2010.1080p.BluRay</title>
      <jackettindexer id="yts">YTS</jackettindexer>
      <size>2147483648</size>
      <torznab:attr name="infohash" value="224bf45881252643dfc2e71abc7b2660a21c68c4" />
      <torznab:attr name="magneturl" value="magnet:?xt=urn:btih:224bf45881252643dfc2e71abc7b2660a21c68c4" />
      <torznab:attr name="seeders" value="200" />
      <torznab:attr name="peers" value="220" />
    </item>
  </channel>
</rss>`))
	}))
	defer srv.Close()

	client, err := jacket.New(jacket.Settings{ApiURL: srv.URL, ApiKey: "k", Client: srv.Client()})
	if err != nil {
		t.Fatalf("jacket.New() error: %v", err)
	}
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open() error: %v", err)
	}
	defer s.Close()

	tmpl := LoadTemplates("../../templates/*.html")
	h := NewMagnetHandler(fetcher.New(client, srv.URL, "k"), s, 24*time.Hour, tmpl)

	r := chi.NewRouter()
	r.Get("/magnet/movie/{id}", h.GetMovieMagnets)

	// 1st request: cache miss -> hits Jackett and stores in SQLite.
	req1 := httptest.NewRequest(http.MethodGet, "/magnet/movie/27205?title=Inception&year=2010-07-16&imdb_id=tt1375666", nil)
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("1st request status = %d, body = %s", rec1.Code, rec1.Body.String())
	}
	callsAfterFirst := jackettCalls.Load()
	if callsAfterFirst == 0 {
		t.Fatal("expected 1st request to hit Jackett")
	}
	if strings.Contains(rec1.Body.String(), "Cached") {
		t.Error("1st request should not be marked Cached")
	}
	if !strings.Contains(rec1.Body.String(), "Inception.2010.1080p.BluRay") {
		t.Error("expected torrent title in 1st response")
	}

	// 2nd request: DB hit -> ZERO additional Jackett calls!
	req2 := httptest.NewRequest(http.MethodGet, "/magnet/movie/27205?title=Inception&year=2010-07-16&imdb_id=tt1375666", nil)
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("2nd request status = %d", rec2.Code)
	}
	if jackettCalls.Load() != callsAfterFirst {
		t.Fatalf("expected 0 new Jackett calls on cache hit; had %d, now %d", callsAfterFirst, jackettCalls.Load())
	}
	if !strings.Contains(rec2.Body.String(), "Cached") {
		t.Error("2nd request should include Cached badge")
	}
	if !strings.Contains(rec2.Body.String(), "1080p") {
		t.Error("expected quality badge preserved from DB")
	}

	// 3rd request with refresh=1 -> bypasses DB and hits Jackett again.
	req3 := httptest.NewRequest(http.MethodGet, "/magnet/movie/27205?title=Inception&year=2010-07-16&imdb_id=tt1375666&refresh=1", nil)
	rec3 := httptest.NewRecorder()
	r.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("3rd request status = %d", rec3.Code)
	}
	if jackettCalls.Load() <= callsAfterFirst {
		t.Fatal("expected refresh=1 to call Jackett")
	}
}
