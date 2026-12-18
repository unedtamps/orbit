package fetcher

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/unedtamps/orbit/internal/model"
	"github.com/unedtamps/orbit/internal/release"
	"github.com/unedtamps/orbit/internal/torrent"
	"github.com/unedtamps/orbit/pkg/jacket"
)

const (
	maxTorrentBytes   = 5 << 20 // 5 MiB safety cap for .torrent downloads
	maxPacksToUnpack  = 5
	packUnpackTimeout = 8 * time.Second
)

// FetchSeasonPacks queries Jackett for season packs and multi-episode batches
// using a clean space-separated "Show S01" TVSearch query.
func (f *Fetcher) FetchSeasonPacks(ctx context.Context, showName string, season int) ([]jacket.Result, error) {
	query := fmt.Sprintf("%s S%02d", strings.TrimSpace(showName), season)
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
	return f.processResults(ctx, results)
}

// UnpackSeasonPacksForEpisode inspects up to maxPacksToUnpack multi-file
// /dl/... .torrent packs and unpacks any matching episode file into a BEP 53
// (&so=<file_index>) per-episode result. Single-file packs and bare magnet
// packs cannot be unpacked and are returned untouched.
func (f *Fetcher) UnpackSeasonPacksForEpisode(ctx context.Context, packs []jacket.Result, season, episode int) []jacket.Result {
	if len(packs) == 0 || f.apiURL == "" {
		return packs
	}

	type unpackOutcome struct {
		idx      int
		unpacked *jacket.Result
	}

	var candidates []int
	for i, p := range packs {
		if len(candidates) >= maxPacksToUnpack {
			break
		}
		if p.Files == 1 {
			// Single-file complete pack cannot be unpacked.
			continue
		}
		if !strings.HasPrefix(p.Link, "/dl/") {
			continue
		}
		candidates = append(candidates, i)
	}

	if len(candidates) == 0 {
		return packs
	}

	ch := make(chan unpackOutcome, len(candidates))
	var wg sync.WaitGroup
	for _, idx := range candidates {
		wg.Add(1)
		go func(i int, pack jacket.Result) {
			defer wg.Done()
			reqCtx, cancel := context.WithTimeout(ctx, packUnpackTimeout)
			defer cancel()
			epRes := f.unpackSinglePack(reqCtx, pack, season, episode)
			ch <- unpackOutcome{idx: i, unpacked: epRes}
		}(idx, packs[idx])
	}
	wg.Wait()
	close(ch)

	out := append([]jacket.Result(nil), packs...)
	for res := range ch {
		if res.unpacked != nil {
			out[res.idx] = *res.unpacked
		}
	}
	return out
}

func (f *Fetcher) unpackSinglePack(ctx context.Context, pack jacket.Result, season, episode int) *jacket.Result {
	dlURL, ok := f.expandProxyURL(pack.Link)
	if !ok {
		return nil
	}

	httpClient := &http.Client{
		Timeout: packUnpackTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// Don't follow redirects to magnet:? URIs.
			return http.ErrUseLastResponse
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return nil
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTorrentBytes))
	if err != nil || len(body) == 0 || body[0] != 'd' {
		return nil
	}

	episodes, err := torrent.UnpackEpisodes(body, season)
	if err != nil || len(episodes) == 0 {
		return nil
	}

	for _, ep := range episodes {
		if ep.Season == season && ep.Episode == episode {
			res := pack
			res.Title = ep.FileName
			res.Size = ep.Size
			res.Files = 1
			res.InfoHash = ep.InfoHash
			res.MagnetURI = ep.MagnetURI
			res.Link = ep.MagnetURI
			res.PackType = string(release.TVScopeEpisode)
			if q := release.ClassifyQuality(ep.FileName, pack.Categories); q != release.QualityOther {
				res.Quality = q
			}
			return &res
		}
	}
	return nil
}

func (f *Fetcher) expandProxyURL(proxyLink string) (string, bool) {
	parsed, err := url.Parse(proxyLink)
	if err != nil {
		return "", false
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "dl" {
		return "", false
	}
	tracker := parts[1]
	q := parsed.Query()
	p := q.Get("path")
	if p == "" {
		return "", false
	}
	base := strings.TrimRight(f.apiURL, "/")
	out := fmt.Sprintf("%s/dl/%s/?jackett_apikey=%s&path=%s", base, tracker, url.QueryEscape(f.apiKey), url.QueryEscape(p))
	if file := q.Get("file"); file != "" {
		out += "&file=" + url.QueryEscape(file)
	}
	return out, true
}
