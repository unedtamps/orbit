package fetcher

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/unedtamps/orbit/internal/model"
	"github.com/unedtamps/orbit/internal/release"
	"github.com/unedtamps/orbit/pkg/jacket"
)

type Fetcher struct {
	client *jacket.Client
	apiURL string
	apiKey string
}

func New(client *jacket.Client, apiURL, apiKey string) *Fetcher {
	return &Fetcher{client: client, apiURL: apiURL, apiKey: apiKey}
}

func (f *Fetcher) APIURL() string { return f.apiURL }
func (f *Fetcher) APIKey() string { return f.apiKey }

func isMagnetLink(link string) bool {
	return strings.HasPrefix(strings.ToLower(link), "magnet:?")
}

func (f *Fetcher) isJackettLink(link string) bool {
	if f.apiURL == "" {
		return false
	}
	return strings.HasPrefix(link, f.apiURL)
}

// ToProxyURL converts a Jackett download URL to a proxy URL, hiding the API key.
//
// From: http://localhost:9117/dl/bitsearch/?jackett_apikey=...&path=...&file=...
// To:   /dl/bitsearch?path=...&file=...
func ToProxyURL(jackettURL string) string {
	if jackettURL == "" {
		return ""
	}
	parsed, err := url.Parse(jackettURL)
	if err != nil {
		return jackettURL
	}
	pathParts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(pathParts) < 2 || pathParts[0] != "dl" {
		return jackettURL
	}
	tracker := pathParts[1]
	query := parsed.Query()
	path := query.Get("path")
	file := query.Get("file")
	if path == "" {
		return jackettURL
	}
	newQuery := url.Values{}
	newQuery.Set("path", path)
	if file != "" {
		newQuery.Set("file", file)
	}
	return fmt.Sprintf("/dl/%s?%s", tracker, newQuery.Encode())
}

// processResults converts Jackett API links to proxy URLs (hides API key),
// deduplicates results by torrent infohash, and sorts by seeders desc, then peers desc.
func (f *Fetcher) processResults(
	ctx context.Context,
	results []jacket.Result,
) ([]jacket.Result, error) {
	for i := range results {
		if results[i].Link == "" {
			continue
		}
		if isMagnetLink(results[i].Link) {
			continue
		}
		if !f.isJackettLink(results[i].Link) {
			continue
		}
		results[i].Link = ToProxyURL(results[i].Link)
	}

	results = DedupeResults(results)

	for i := range results {
		results[i].Quality = release.ClassifyQuality(results[i].Title, results[i].Categories)
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].Seeders != results[j].Seeders {
			return results[i].Seeders > results[j].Seeders
		}
		return results[i].Peers > results[j].Peers
	})

	return results, nil
}

func (f *Fetcher) FetchMovies(ctx context.Context, query string) ([]jacket.Result, error) {
	results, err := f.client.Fetch(
		ctx,
		jacket.NewMovieSearch().
			WithCategories(model.MovieCategories...).
			WithQuery(query).
			Build(),
	)
	if err != nil {
		return nil, err
	}

	altResults, err := f.client.Fetch(
		ctx,
		jacket.NewMovieSearch().
			WithCategories(model.AltSearchCategories...).
			WithTrackers("rutor").
			WithQuery(query).
			Build(),
	)
	if err != nil {
		return f.processResults(ctx, results)
	}

	return f.processResults(ctx, append(results, altResults...))
}

func (f *Fetcher) FetchTV(ctx context.Context, query string) ([]jacket.Result, error) {
	results, err := f.client.Fetch(
		ctx,
		jacket.NewTVSearch().
			WithCategories(model.TVCategories...).
			WithQuery(query).
			Build(),
	)
	if err != nil {
		return nil, err
	}

	altResults, err := f.client.Fetch(
		ctx,
		jacket.NewMovieSearch().
			WithCategories(model.AltSearchCategories...).
			WithTrackers("rutor").
			WithQuery(query).
			Build(),
	)
	if err != nil {
		return f.processResults(ctx, results)
	}

	return f.processResults(ctx, append(results, altResults...))
}

// Search does a generic Jackett search without category filters.
// Used for magnet link lookups (movies, episodes, etc).
func (f *Fetcher) Search(ctx context.Context, query string) ([]jacket.Result, error) {
	results, err := f.client.Fetch(
		ctx,
		jacket.NewRawSearch().
			WithQuery(query).
			Build(),
	)
	if err != nil {
		return nil, err
	}
	return f.processResults(ctx, results)
}

// MovieSearchParams holds structured movie metadata for Jackett searches.
type MovieSearchParams struct {
	Title         string
	OriginalTitle string
	Year          string
	IMDbID        string
}

// FetchMovieByMetadata runs a parallel IMDb-ID MovieSearch (when IMDbID is
// available) and a space-separated title+year MovieSearch restricted to movie
// categories, then merges and deduplicates the results.
func (f *Fetcher) FetchMovieByMetadata(ctx context.Context, p MovieSearchParams) ([]jacket.Result, error) {
	var (
		wg         sync.WaitGroup
		imdbRes    []jacket.Result
		imdbErr    error
		titleRes   []jacket.Result
		titleErr   error
		ranIMDb    bool
		ranTitle   bool
	)

	imdbID := strings.TrimSpace(p.IMDbID)
	if imdbID != "" {
		ranIMDb = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := f.client.Fetch(
				ctx,
				jacket.NewMovieSearch().
					WithIMDBID(imdbID).
					WithCategories(model.MovieCategories...).
					Build(),
			)
			if err != nil {
				imdbErr = err
				return
			}
			for i := range res {
				if res[i].IMDBID == "" {
					res[i].IMDBID = imdbID
				}
			}
			imdbRes = res
		}()
	}

	titleQuery := strings.TrimSpace(p.Title)
	if len(p.Year) >= 4 {
		titleQuery = strings.TrimSpace(titleQuery + " " + p.Year[:4])
	}
	if titleQuery != "" {
		ranTitle = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			titleRes, titleErr = f.client.Fetch(
				ctx,
				jacket.NewMovieSearch().
					WithCategories(model.MovieCategories...).
					WithQuery(titleQuery).
					Build(),
			)
		}()
	}

	wg.Wait()

	// Only fail if every executed query failed.
	switch {
	case ranIMDb && ranTitle && imdbErr != nil && titleErr != nil:
		return nil, fmt.Errorf("movie search failed: imdb=%v; title=%w", imdbErr, titleErr)
	case ranIMDb && !ranTitle && imdbErr != nil:
		return nil, imdbErr
	case ranTitle && !ranIMDb && titleErr != nil:
		return nil, titleErr
	}

	merged := MergeAndDedupe(imdbRes, titleRes)
	return f.processResults(ctx, merged)
}

func (f *Fetcher) FetchByType(
	ctx context.Context,
	contentType model.ContentType,
	query string,
) ([]jacket.Result, error) {
	switch contentType {
	case model.ContentTypeMovies:
		return f.FetchMovies(ctx, query)
	case model.ContentTypeTV:
		return f.FetchTV(ctx, query)
	default:
		return nil, fmt.Errorf("unknown content type: %s", contentType)
	}
}
