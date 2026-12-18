package handler

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/unedtamps/orbit/internal/fetcher"
	"github.com/unedtamps/orbit/internal/filter"
	"github.com/unedtamps/orbit/internal/store"
	"github.com/unedtamps/orbit/pkg/jacket"
)

// getOrFetchSeasonPacks checks SQLite (tv, tmdbID, season, 0) first; on miss or
// refresh it queries Jackett for season packs/batches and caches them so all
// episodes in the season share one pack lookup.
func getOrFetchSeasonPacks(
	ctx context.Context,
	f *fetcher.Fetcher,
	s *store.Store,
	cacheTTL time.Duration,
	tmdbID int,
	showName string,
	season int,
	refresh bool,
) ([]jacket.Result, bool, time.Time, error) {
	key := store.LookupKey{
		MediaType: store.MediaTypeTV,
		TMDBID:    tmdbID,
		Season:    season,
		Episode:   0,
	}

	if !refresh && s != nil && tmdbID > 0 {
		if cached, err := s.Get(ctx, key, cacheTTL); err != nil {
			log.Printf("Season pack cache read error (tv tmdb=%d s%d): %v", tmdbID, season, err)
		} else if cached.Found {
			return cached.Results, true, cached.FetchedAt, nil
		}
	}

	raw, err := f.FetchSeasonPacks(ctx, showName, season)
	if err != nil {
		if s != nil && tmdbID > 0 {
			if stale, sErr := s.Get(ctx, key, 0); sErr == nil && stale.Found {
				return stale.Results, true, stale.FetchedAt, nil
			}
		}
		return nil, false, time.Time{}, err
	}

	packs := filter.MatchSeasonPacks(raw, showName, season)
	if packs == nil {
		packs = []jacket.Result{}
	}

	if s != nil && tmdbID > 0 && len(packs) > 0 {
		if err := s.Save(ctx, key, store.Metadata{Title: showName}, packs); err != nil {
			log.Printf("Season pack cache save error (tv tmdb=%d s%d): %v", tmdbID, season, err)
		}
	}

	return packs, false, time.Now().UTC(), nil
}

// fetchEpisodeWithSeasonPacks runs the episode Jackett query in parallel with
// the cached season-pack lookup, unpacks any multi-file .torrent packs into
// BEP 53 (&so=<idx>) per-episode links, merges, deduplicates, and ranks by
// tier (episode -> batch -> season -> series), then seeders desc.
func fetchEpisodeWithSeasonPacks(
	ctx context.Context,
	f *fetcher.Fetcher,
	s *store.Store,
	cacheTTL time.Duration,
	tmdbID int,
	showName string,
	season int,
	episode int,
	episodeTitle string,
	refresh bool,
) ([]jacket.Result, error) {
	var (
		wg        sync.WaitGroup
		epRes1    []jacket.Result
		epErr1    error
		epRes2    []jacket.Result
		packRes   []jacket.Result
		packErr   error
	)

	epQuery := fmt.Sprintf("%s S%02dE%02d", strings.TrimSpace(showName), season, episode)
	wg.Add(1)
	go func() {
		defer wg.Done()
		log.Printf("Magnet episode search: %q", epQuery)
		epRes1, epErr1 = f.Search(ctx, epQuery)
	}()

	if strings.TrimSpace(episodeTitle) != "" {
		titleQuery := fmt.Sprintf("%s %s", strings.TrimSpace(showName), strings.TrimSpace(episodeTitle))
		wg.Add(1)
		go func() {
			defer wg.Done()
			log.Printf("Magnet episode search (title): %q", titleQuery)
			if r, err := f.Search(ctx, titleQuery); err == nil {
				epRes2 = r
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		packRes, _, _, packErr = getOrFetchSeasonPacks(ctx, f, s, cacheTTL, tmdbID, showName, season, refresh)
	}()

	wg.Wait()

	if epErr1 != nil && packErr != nil {
		return nil, epErr1
	}

	// Unpack any multi-file .torrent season packs for this specific episode.
	unpackedPacks := f.UnpackSeasonPacksForEpisode(ctx, packRes, season, episode)

	combined := make([]jacket.Result, 0, len(epRes1)+len(epRes2)+len(unpackedPacks))
	combined = append(combined, epRes1...)
	combined = append(combined, epRes2...)
	combined = append(combined, unpackedPacks...)

	deduped := fetcher.DedupeResults(combined)
	matched := filter.MatchEpisodes(deduped, showName, season, episode)
	if matched == nil {
		matched = []jacket.Result{}
	}
	return matched, nil
}

// fetchEpisodeOnly queries Jackett strictly for single-episode torrents
// matching (showName, season, episode), without fetching or mixing season packs
// or multi-episode batches.
func fetchEpisodeOnly(
	ctx context.Context,
	f *fetcher.Fetcher,
	showName string,
	season int,
	episode int,
	episodeTitle string,
) ([]jacket.Result, error) {
	var (
		wg     sync.WaitGroup
		epRes1 []jacket.Result
		epErr1 error
		epRes2 []jacket.Result
	)

	epQuery := fmt.Sprintf("%s S%02dE%02d", strings.TrimSpace(showName), season, episode)
	wg.Add(1)
	go func() {
		defer wg.Done()
		log.Printf("Magnet episode-only search: %q", epQuery)
		epRes1, epErr1 = f.Search(ctx, epQuery)
	}()

	if strings.TrimSpace(episodeTitle) != "" {
		titleQuery := fmt.Sprintf("%s %s", strings.TrimSpace(showName), strings.TrimSpace(episodeTitle))
		wg.Add(1)
		go func() {
			defer wg.Done()
			log.Printf("Magnet episode-only search (title): %q", titleQuery)
			if r, err := f.Search(ctx, titleQuery); err == nil {
				epRes2 = r
			}
		}()
	}

	wg.Wait()

	if epErr1 != nil && len(epRes2) == 0 {
		return nil, epErr1
	}

	combined := make([]jacket.Result, 0, len(epRes1)+len(epRes2))
	combined = append(combined, epRes1...)
	combined = append(combined, epRes2...)

	deduped := fetcher.DedupeResults(combined)
	matched := filter.MatchEpisodesOnly(deduped, showName, season, episode)
	if matched == nil {
		matched = []jacket.Result{}
	}
	return matched, nil
}
