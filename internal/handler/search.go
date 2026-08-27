package handler

import (
	"context"
	"log"
	"sort"
	"strings"

	"github.com/unedtamps/orbit/internal/fetcher"
	"github.com/unedtamps/orbit/internal/filter"

	jackett "github.com/webtor-io/go-jackett"
)

func enrichWithMagnet(results []jackett.Result) {
	for i := range results {
		if results[i].MagnetURI != "" {
			continue
		}
		if !strings.HasPrefix(results[i].Link, "/dl/") {
			continue
		}
		if magnet := extractMagnetFromProxyLink(results[i].Link); magnet != "" {
			results[i].MagnetURI = magnet
			if results[i].InfoHash == "" {
				// try to extract infohash for dedupe key
				if h := extractInfoHash(magnet); h != "" {
					results[i].InfoHash = h
				}
			}
		}
	}
}

func searchMovieMagnets(ctx context.Context, f *fetcher.Fetcher, title, year string) ([]jackett.Result, error) {
	query := filter.Slugify(title)
	if year != "" && len(year) >= 4 {
		query = query + "-" + year[:4]
	}
	log.Printf("Magnet search: %q", query)
	results, err := f.Search(ctx, query)
	if err != nil {
		return nil, err
	}
	yearFilter := ""
	if year != "" && len(year) >= 4 {
		yearFilter = year[:4]
	}
	results = filter.FilterMovieResults(results, title, yearFilter)
	enrichWithMagnet(results)
	return results, nil
}

func searchEpisodeMagnets(ctx context.Context, f *fetcher.Fetcher, showName, season, episode, episodeTitle string) ([]jackett.Result, error) {
	query1 := filter.Slugify(showName) + "-s" + season + "e" + episode
	log.Printf("Magnet search (slug): %q", query1)
	results1, err := f.Search(ctx, query1)
	if err != nil {
		return nil, err
	}
	results1 = filter.FilterEpisodeResults(results1, showName, season, episode)

	if episodeTitle == "" {
		enrichWithMagnet(results1)
		return results1, nil
	}

	query2 := filter.Slugify(showName) + "-" + filter.Slugify(episodeTitle)
	log.Printf("Magnet search (title): %q", query2)
	results2, err := f.Search(ctx, query2)
	if err != nil {
		log.Printf("Magnet search error (title query): %v", err)
		enrichWithMagnet(results1)
		return results1, nil
	}
	results2 = filter.FilterEpisodeResults(results2, showName, season, episode)
	results := dedupe(results1, results2)
	sort.Slice(results, func(i, j int) bool {
		if results[i].Seeders != results[j].Seeders {
			return results[i].Seeders > results[j].Seeders
		}
		return results[i].Peers > results[j].Peers
	})
	enrichWithMagnet(results)
	return results, nil
}
