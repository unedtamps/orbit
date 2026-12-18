package jacket

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNewClient(t *testing.T) {
	t.Run("rejects empty api url", func(t *testing.T) {
		t.Setenv("JACKETT_API_URL", "")
		if _, err := New(Settings{ApiKey: "k"}); err == nil {
			t.Fatal("expected error for empty API URL, got nil")
		}
	})

	t.Run("rejects invalid api url", func(t *testing.T) {
		if _, err := New(Settings{ApiURL: "://bad-url", ApiKey: "k"}); err == nil {
			t.Fatal("expected error for invalid API URL, got nil")
		}
	})

	t.Run("falls back to env vars", func(t *testing.T) {
		t.Setenv("JACKETT_API_URL", "http://localhost:9117/")
		t.Setenv("JACKETT_API_KEY", "env-key")

		c, err := New(Settings{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if c.apiKey != "env-key" {
			t.Errorf("apiKey = %q, want %q", c.apiKey, "env-key")
		}
	})

	t.Run("does not mutate http.DefaultClient", func(t *testing.T) {
		origTransport := http.DefaultClient.Transport
		if _, err := New(Settings{ApiURL: "http://localhost:9117", ApiKey: "k"}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if http.DefaultClient.Transport != origTransport {
			t.Fatal("New() mutated http.DefaultClient.Transport")
		}
	})
}

func TestClientFetchAllTracker(t *testing.T) {
	var gotPath string
	var gotQuery map[string]string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = map[string]string{
			"apikey":   r.URL.Query().Get("apikey"),
			"t":        r.URL.Query().Get("t"),
			"q":        r.URL.Query().Get("q"),
			"cat":      r.URL.Query().Get("cat"),
			"extended": r.URL.Query().Get("extended"),
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(sampleTorznabXML))
	}))
	defer srv.Close()

	// Include trailing slash to verify path normalization.
	c, err := New(Settings{
		ApiURL: srv.URL + "/",
		ApiKey: "secret-key",
		Client: srv.Client(),
	})
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}

	results, err := c.Fetch(
		context.Background(),
		NewMovieSearch().WithCategories(2000, 2040).WithQuery("dune").Build(),
	)
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}

	if gotPath != "/api/v2.0/indexers/all/results/torznab" {
		t.Errorf("path = %q, want /api/v2.0/indexers/all/results/torznab", gotPath)
	}
	if gotQuery["apikey"] != "secret-key" {
		t.Errorf("apikey = %q, want secret-key", gotQuery["apikey"])
	}
	if gotQuery["t"] != "movie" || gotQuery["q"] != "dune" || gotQuery["cat"] != "2000,2040" || gotQuery["extended"] != "1" {
		t.Errorf("unexpected query params: %v", gotQuery)
	}
	if len(results) != 2 {
		t.Fatalf("len(results) = %d, want 2", len(results))
	}
	if results[0].Title != "Dune.Part.Two.2024.1080p.BluRay.x264" {
		t.Errorf("results[0].Title = %q", results[0].Title)
	}
}

func TestClientFetchMultipleTrackers(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/xml")
		switch r.URL.Path {
		case "/api/v2.0/indexers/rutor/results/torznab":
			_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="1.0"><channel><item><title>Rutor Release</title></item></channel></rss>`))
		case "/api/v2.0/indexers/yts/results/torznab":
			_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="1.0"><channel><item><title>YTS Release</title></item></channel></rss>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := New(Settings{ApiURL: srv.URL, ApiKey: "k", Client: srv.Client()})
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}

	results, err := c.Fetch(
		context.Background(),
		NewMovieSearch().WithTrackers("rutor", "yts").WithQuery("matrix").Build(),
	)
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 requests, got %d", hits.Load())
	}
	if len(results) != 2 {
		t.Fatalf("len(results) = %d, want 2", len(results))
	}
	if results[0].Title != "Rutor Release" || results[1].Title != "YTS Release" {
		t.Errorf("unexpected result order/titles: %q, %q", results[0].Title, results[1].Title)
	}
}

func TestClientFetchHTTPErrorAndContextCancel(t *testing.T) {
	t.Run("non-2xx status returns error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}))
		defer srv.Close()

		c, _ := New(Settings{ApiURL: srv.URL, ApiKey: "bad", Client: srv.Client()})
		_, err := c.Fetch(context.Background(), NewRawSearch().WithQuery("test").Build())
		if err == nil {
			t.Fatal("expected error for 401 status, got nil")
		}
		if !strings.Contains(err.Error(), "401") {
			t.Errorf("expected status 401 in error, got %v", err)
		}
	})

	t.Run("canceled context stops request", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer srv.Close()

		c, _ := New(Settings{ApiURL: srv.URL, ApiKey: "k", Client: srv.Client()})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := c.Fetch(ctx, NewRawSearch().WithQuery("test").Build())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})

	t.Run("invalid request returns error without http call", func(t *testing.T) {
		called := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			called = true
		}))
		defer srv.Close()

		c, _ := New(Settings{ApiURL: srv.URL, ApiKey: "k", Client: srv.Client()})
		if _, err := c.Fetch(context.Background(), nil); err == nil {
			t.Fatal("expected validation error for nil request")
		}
		if called {
			t.Fatal("expected no HTTP call for invalid request")
		}
	})
}
