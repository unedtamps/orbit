package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// TestLandingAndCatalogRoutes verifies the page swap: the editorial landing
// page is mounted on "/" and the spotlight/rails catalog page on "/catalog".
func TestLandingAndCatalogRoutes(t *testing.T) {
	tmpl := LoadTemplates("../../templates/*.html")
	h := New(nil, nil, nil, 0, tmpl)

	r := chi.NewRouter()
	r.Get("/", h.Landing)
	r.Get("/catalog", h.Index)

	t.Run("GET / renders landing", func(t *testing.T) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("GET / status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("Content-Type = %q, want text/html", ct)
		}
		body := rec.Body.String()
		if strings.TrimSpace(body) == "" {
			t.Fatal("GET / returned an empty body")
		}
		if !strings.Contains(body, "Orbit") {
			t.Errorf("GET / body does not contain %q", "Orbit")
		}
	})

	t.Run("GET /catalog renders catalog", func(t *testing.T) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/catalog", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("GET /catalog status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("Content-Type = %q, want text/html", ct)
		}
		body := rec.Body.String()
		if strings.TrimSpace(body) == "" {
			t.Fatal("GET /catalog returned an empty body")
		}
		if !strings.Contains(body, "homeCatalog") {
			t.Errorf("GET /catalog body does not contain %q", "homeCatalog")
		}
	})
}
