package jacket

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	envAPIURL        = "JACKETT_API_URL"
	envAPIKey        = "JACKETT_API_KEY"
	defaultTimeout   = 90 * time.Second
	defaultUserAgent = "orbit-jacket/1.0"
)

// Settings configures the Jackett Torznab client.
type Settings struct {
	// ApiURL is the base URL for Jackett (falls back to JACKETT_API_URL).
	ApiURL string
	// ApiKey is the Jackett API key (falls back to JACKETT_API_KEY).
	ApiKey string
	// Client is an optional custom HTTP client. If nil, a dedicated client
	// with a 30s timeout is created (http.DefaultClient is never mutated).
	Client *http.Client
	// DefaultTrackers specifies tracker IDs used when a FetchRequest has none.
	// Defaults to ["all"] if empty.
	DefaultTrackers []string
}

// Client communicates with Jackett's Torznab API.
type Client struct {
	baseURL         *url.URL
	apiKey          string
	httpClient      *http.Client
	defaultTrackers []string
}

// New constructs a new Jackett Torznab Client.
func New(s Settings) (*Client, error) {
	rawURL := strings.TrimSpace(valOrEnv(s.ApiURL, envAPIURL))
	if rawURL == "" {
		return nil, fmt.Errorf("jackett api url is required")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid jackett api url %q: %w", rawURL, err)
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")

	httpClient := s.Client
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultTimeout}
	}

	return &Client{
		baseURL:         parsed,
		apiKey:          valOrEnv(s.ApiKey, envAPIKey),
		httpClient:      httpClient,
		defaultTrackers: append([]string(nil), s.DefaultTrackers...),
	}, nil
}

// Fetch executes a Torznab search request across the selected trackers.
func (c *Client) Fetch(ctx context.Context, req *FetchRequest) ([]Result, error) {
	q, err := req.Values()
	if err != nil {
		return nil, fmt.Errorf("invalid fetch request: %w", err)
	}
	if c.apiKey != "" {
		q.Set("apikey", c.apiKey)
	}

	trackers := req.Trackers()
	if len(trackers) == 0 {
		trackers = c.defaultTrackers
	}
	if len(trackers) == 0 {
		trackers = []string{"all"}
	}

	if len(trackers) == 1 {
		return c.fetchTracker(ctx, trackers[0], q)
	}

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		firstEr error
	)
	batches := make([][]Result, len(trackers))

	for i, tracker := range trackers {
		wg.Add(1)
		go func(idx int, tr string) {
			defer wg.Done()
			res, fetchErr := c.fetchTracker(ctx, tr, q)
			if fetchErr != nil {
				mu.Lock()
				if firstEr == nil {
					firstEr = fetchErr
				}
				mu.Unlock()
				return
			}
			batches[idx] = res
		}(i, tracker)
	}

	wg.Wait()
	if firstEr != nil {
		return nil, firstEr
	}
	return slices.Concat(batches...), nil
}

func (c *Client) fetchTracker(ctx context.Context, tracker string, q url.Values) ([]Result, error) {
	u := *c.baseURL
	u.Path = fmt.Sprintf("%s/api/v2.0/indexers/%s/results/torznab", c.baseURL.Path, url.PathEscape(tracker))
	u.RawQuery = q.Encode()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("create torznab request: %w", err)
	}
	httpReq.Header.Set("User-Agent", defaultUserAgent)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("torznab request (%s): %w", tracker, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read torznab response (%s): %w", tracker, err)
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("torznab request (%s) failed with status %d: %s", tracker, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	results, err := parseSearchResponse(body)
	if err != nil {
		return nil, fmt.Errorf("parse torznab response (%s): %w", tracker, err)
	}
	return results, nil
}

func valOrEnv(v, env string) string {
	if v != "" {
		return v
	}
	return os.Getenv(env)
}
