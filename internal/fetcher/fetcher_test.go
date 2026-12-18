package fetcher

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/unedtamps/orbit/pkg/jacket"
)

func TestFetcherSearchAndProcessing(t *testing.T) {
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		xml := fmt.Sprintf(`<?xml version="1.0"?>
<rss version="1.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Low Seed</title>
      <link>%s/dl/yts/?jackett_apikey=secret&amp;path=abc&amp;file=low</link>
      <torznab:attr name="seeders" value="5" />
      <torznab:attr name="peers" value="10" />
    </item>
    <item>
      <title>High Seed</title>
      <link>magnet:?xt=urn:btih:1234567890abcdef1234567890abcdef12345678</link>
      <torznab:attr name="seeders" value="50" />
      <torznab:attr name="peers" value="60" />
    </item>
  </channel>
</rss>`, srvURL)
		_, _ = w.Write([]byte(xml))
	}))
	defer srv.Close()
	srvURL = srv.URL

	client, err := jacket.New(jacket.Settings{
		ApiURL: srv.URL,
		ApiKey: "secret",
		Client: srv.Client(),
	})
	if err != nil {
		t.Fatalf("jacket.New() error: %v", err)
	}

	f := New(client, srv.URL, "secret")
	results, err := f.Search(context.Background(), "dune")
	if err != nil {
		t.Fatalf("Search() error: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("len(results) = %d, want 2", len(results))
	}
	if results[0].Title != "High Seed" || results[1].Title != "Low Seed" {
		t.Fatalf("results not sorted by seeders desc: %q, %q", results[0].Title, results[1].Title)
	}
	if results[1].Link != "/dl/yts?file=low&path=abc" {
		t.Errorf("expected proxied link hiding apikey, got %q", results[1].Link)
	}
}

func TestFetcherMoviesFallbackWhenRutorFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2.0/indexers/rutor/results/torznab" {
			http.Error(w, "rutor unavailable", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?>
<rss version="1.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Primary Movie</title>
      <torznab:attr name="seeders" value="20" />
    </item>
  </channel>
</rss>`))
	}))
	defer srv.Close()

	client, err := jacket.New(jacket.Settings{ApiURL: srv.URL, ApiKey: "k", Client: srv.Client()})
	if err != nil {
		t.Fatalf("jacket.New() error: %v", err)
	}

	f := New(client, srv.URL, "k")
	results, err := f.FetchMovies(context.Background(), "inception")
	if err != nil {
		t.Fatalf("FetchMovies() unexpected error: %v", err)
	}
	if len(results) != 1 || results[0].Title != "Primary Movie" {
		t.Fatalf("unexpected results: %+v", results)
	}
}

func TestFetchMovieByMetadataDualQueryAndDedupe(t *testing.T) {
	var sawIMDbQuery, sawTitleQuery bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		w.Header().Set("Content-Type", "application/xml")

		if q.Get("t") != "movie" || q.Get("cat") == "" {
			http.Error(w, "expected movie search with categories", http.StatusBadRequest)
			return
		}

		if q.Get("imdbid") == "tt1375666" {
			sawIMDbQuery = true
			_, _ = w.Write([]byte(`<?xml version="1.0"?>
<rss version="1.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Inception.2010.1080p.BluRay</title>
      <torznab:attr name="infohash" value="aaaa" />
      <torznab:attr name="seeders" value="40" />
    </item>
    <item>
      <title>Начало 2010 1080p</title>
      <torznab:attr name="infohash" value="bbbb" />
      <torznab:attr name="seeders" value="80" />
    </item>
  </channel>
</rss>`))
			return
		}

		if q.Get("q") == "Inception 2010" {
			sawTitleQuery = true
			_, _ = w.Write([]byte(`<?xml version="1.0"?>
<rss version="1.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Inception.2010.1080p.BluRay</title>
      <torznab:attr name="infohash" value="aaaa" />
      <torznab:attr name="seeders" value="90" />
    </item>
    <item>
      <title>Inception.2010.720p.WEB-DL</title>
      <torznab:attr name="infohash" value="cccc" />
      <torznab:attr name="seeders" value="30" />
    </item>
  </channel>
</rss>`))
			return
		}

		http.Error(w, "unexpected query: "+r.URL.RawQuery, http.StatusBadRequest)
	}))
	defer srv.Close()

	client, err := jacket.New(jacket.Settings{ApiURL: srv.URL, ApiKey: "k", Client: srv.Client()})
	if err != nil {
		t.Fatalf("jacket.New() error: %v", err)
	}

	f := New(client, srv.URL, "k")
	results, err := f.FetchMovieByMetadata(context.Background(), MovieSearchParams{
		Title:  "Inception",
		Year:   "2010-07-16",
		IMDbID: "tt1375666",
	})
	if err != nil {
		t.Fatalf("FetchMovieByMetadata() error: %v", err)
	}
	if !sawIMDbQuery || !sawTitleQuery {
		t.Fatalf("expected both IMDb and title queries; sawIMDb=%v sawTitle=%v", sawIMDbQuery, sawTitleQuery)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 deduped results, got %d: %+v", len(results), results)
	}
	// Duplicate "aaaa" should keep higher seeders (90), preserve IMDBID, and classify quality.
	if results[0].InfoHash != "aaaa" || results[0].Seeders != 90 || results[0].IMDBID != "tt1375666" || results[0].Quality != "1080p" {
		t.Errorf("unexpected top result: %+v", results[0])
	}
	// Localized result from IMDb query should be tagged with IMDBID and quality.
	if results[1].InfoHash != "bbbb" || results[1].IMDBID != "tt1375666" || results[1].Quality != "1080p" {
		t.Errorf("expected IMDb-tagged result at index 1, got %+v", results[1])
	}
	if results[2].Quality != "720p" {
		t.Errorf("expected 720p quality on results[2], got %q", results[2].Quality)
	}
}
