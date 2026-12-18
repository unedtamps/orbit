package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/unedtamps/orbit/internal/store"
	"github.com/unedtamps/orbit/internal/subtitles"
)

func TestSubtitleHandlerSQLitePersistenceAndShiftedVTT(t *testing.T) {
	var searchCalls atomic.Int32
	var vttCalls atomic.Int32

	wyzieSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			searchCalls.Add(1)
			_, _ = w.Write([]byte(`[{"id":"m1","url":"http://` + r.Host + `/en.vtt?tok=abc","display":"English","language":"en","format":"vtt"}]`))
		case "/en.vtt":
			vttCalls.Add(1)
			_, _ = w.Write([]byte("WEBVTT\n\n00:00:15.000 --> 00:00:20.000\nDream within a dream\n"))
		}
	}))
	defer wyzieSrv.Close()

	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open error: %v", err)
	}
	defer db.Close()

	sh := NewSubtitleHandler(subtitles.NewClient(wyzieSrv.URL, "wyzie-test"), db)
	r := chi.NewRouter()
	r.Get("/api/subtitles/movie/{id}", sh.GetMovieSubtitles)
	r.Get("/api/subtitles/vtt", sh.ProxyVTT)

	// 1. First search -> MISS (hits Wyzie)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/subtitles/movie/27205", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Orbit-Cache") != "MISS" {
		t.Fatalf("expected 200 MISS, got %d (%s)", rec.Code, rec.Header().Get("X-Orbit-Cache"))
	}
	var res SubtitleSearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if !res.Enabled || len(res.Subtitles) != 1 || res.Subtitles[0].Label != "English" {
		t.Fatalf("unexpected subtitles response: %+v", res)
	}

	// 2. Second search on a brand-new handler sharing the same SQLite DB (simulates restart) -> HIT!
	sh2 := NewSubtitleHandler(subtitles.NewClient(wyzieSrv.URL, "wyzie-test"), db)
	r2 := chi.NewRouter()
	r2.Get("/api/subtitles/movie/{id}", sh2.GetMovieSubtitles)
	r2.Get("/api/subtitles/vtt", sh2.ProxyVTT)

	rec = httptest.NewRecorder()
	r2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/subtitles/movie/27205", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Orbit-Cache") != "HIT" {
		t.Fatalf("expected 200 HIT after restart, got %d (%s)", rec.Code, rec.Header().Get("X-Orbit-Cache"))
	}
	if searchCalls.Load() != 1 {
		t.Fatalf("expected Wyzie /search called once, got %d", searchCalls.Load())
	}

	// 3. First VTT fetch -> MISS (downloads once & saves to SQLite)
	rec = httptest.NewRecorder()
	r2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, res.Subtitles[0].VTTURL, nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Orbit-Cache") != "MISS" {
		t.Fatalf("expected 200 VTT MISS, got %d (%s)", rec.Code, rec.Header().Get("X-Orbit-Cache"))
	}

	// 4. Shifted VTT fetch (+10s offset) -> HIT from SQLite (0 upstream Wyzie calls!)
	rec = httptest.NewRecorder()
	r2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, res.Subtitles[0].VTTURL+"&offset=10", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Orbit-Cache") != "HIT" {
		t.Fatalf("expected 200 shifted VTT HIT, got %d (%s)", rec.Code, rec.Header().Get("X-Orbit-Cache"))
	}
	if !strings.Contains(rec.Body.String(), "00:00:05.000 --> 00:00:10.000\nDream within a dream") {
		t.Fatalf("expected shifted VTT timestamps, got:\n%s", rec.Body.String())
	}
	if vttCalls.Load() != 1 {
		t.Fatalf("expected Wyzie VTT downloaded once, got %d", vttCalls.Load())
	}

	// 5. SRT attachment download served from SQLite cache (0 extra Wyzie calls!)
	rec = httptest.NewRecorder()
	r2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, res.Subtitles[0].VTTURL+"&format=srt&download=1&name=Inception+English", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Orbit-Cache") != "HIT" {
		t.Fatalf("expected 200 SRT HIT, got %d (%s)", rec.Code, rec.Header().Get("X-Orbit-Cache"))
	}
	if !strings.Contains(rec.Header().Get("Content-Disposition"), `filename="Inception_English.srt"`) {
		t.Fatalf("unexpected Content-Disposition: %q", rec.Header().Get("Content-Disposition"))
	}
	if !strings.Contains(rec.Body.String(), "1\n00:00:15,000 --> 00:00:20,000\nDream within a dream") {
		t.Fatalf("expected valid SRT body, got:\n%s", rec.Body.String())
	}
	if vttCalls.Load() != 1 {
		t.Fatalf("expected Wyzie VTT still called only once, got %d", vttCalls.Load())
	}
}
