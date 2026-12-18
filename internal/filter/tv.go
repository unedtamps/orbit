package filter

import (
	"sort"
	"strings"

	"github.com/unedtamps/orbit/internal/release"
	"github.com/unedtamps/orbit/pkg/jacket"
)

// MatchEpisodes filters results matching (showName, season, episode) — including
// single episodes, multi-episode batches covering episode, full season packs,
// and multi-season/complete series packs. Results are tagged with PackType and
// ranked by specificity tier (episode -> batch -> season -> series), then
// Seeders desc, then Peers desc.
func MatchEpisodes(results []jacket.Result, showName string, season, episode int) []jacket.Result {
	target := canonicalMovieTitle(showName)
	var matched []scoredResult

	for _, r := range results {
		parsed := release.Parse(r.Title)
		if parsed.IsExtra {
			continue
		}

		// Preserve explicit "episode" tag if already unpacked from a multi-file .torrent pack.
		tv := release.ParseTV(r.Title)
		if r.PackType == string(release.TVScopeEpisode) && tv.Scope == release.TVScopeNone {
			tv = release.TVInfo{
				Scope:       release.TVScopeEpisode,
				SeasonStart: season,
				SeasonEnd:   season,
				EpStart:     episode,
				EpEnd:       episode,
			}
		}

		if !tv.MatchesEpisode(season, episode) {
			continue
		}
		if !matchesShowTitle(parsed.Title, target) {
			continue
		}

		r.PackType = string(tv.Scope)
		matched = append(matched, scoredResult{
			result: r,
			tier:   episodeTier(tv.Scope),
		})
	}

	sortScored(matched)
	return extractResults(matched)
}

// MatchSeasonPacks filters season packs, multi-episode batches, and multi-season
// / complete series packs covering (showName, season), excluding single episodes.
// Results are tagged with PackType and ranked season -> batch -> series, then seeders desc.
func MatchSeasonPacks(results []jacket.Result, showName string, season int) []jacket.Result {
	target := canonicalMovieTitle(showName)
	var matched []scoredResult

	for _, r := range results {
		parsed := release.Parse(r.Title)
		if parsed.IsExtra {
			continue
		}

		tv := release.ParseTV(r.Title)
		if !tv.MatchesSeason(season) {
			continue
		}
		if !matchesShowTitle(parsed.Title, target) {
			continue
		}

		r.PackType = string(tv.Scope)
		matched = append(matched, scoredResult{
			result: r,
			tier:   seasonTier(tv.Scope),
		})
	}

	sortScored(matched)
	return extractResults(matched)
}

// MatchEpisodesOnly keeps ONLY single-episode torrents matching (showName, season, episode),
// excluding all batches, season packs, and multi-season/series packs.
func MatchEpisodesOnly(results []jacket.Result, showName string, season, episode int) []jacket.Result {
	target := canonicalMovieTitle(showName)
	var matched []scoredResult

	for _, r := range results {
		parsed := release.Parse(r.Title)
		if parsed.IsExtra {
			continue
		}
		tv := release.ParseTV(r.Title)
		if tv.Scope != release.TVScopeEpisode || tv.SeasonStart != season || tv.EpStart != episode {
			continue
		}
		if !matchesShowTitle(parsed.Title, target) {
			continue
		}
		r.PackType = string(release.TVScopeEpisode)
		matched = append(matched, scoredResult{result: r, tier: 1})
	}

	sortScored(matched)
	return extractResults(matched)
}

// MatchSingleSeasonPacks keeps ONLY single-season packs matching (showName, season),
// excluding multi-season/complete series packs, multi-episode batches, and single episodes.
func MatchSingleSeasonPacks(results []jacket.Result, showName string, season int) []jacket.Result {
	target := canonicalMovieTitle(showName)
	var matched []scoredResult

	for _, r := range results {
		parsed := release.Parse(r.Title)
		if parsed.IsExtra {
			continue
		}
		tv := release.ParseTV(r.Title)
		if tv.Scope != release.TVScopeSeason || tv.SeasonStart != season || tv.SeasonEnd != season {
			continue
		}
		if !matchesShowTitle(parsed.Title, target) {
			continue
		}
		r.PackType = string(release.TVScopeSeason)
		matched = append(matched, scoredResult{result: r, tier: 1})
	}

	sortScored(matched)
	return extractResults(matched)
}

func matchesShowTitle(parsedTitle, targetCanon string) bool {
	if targetCanon == "" {
		return true
	}
	parsedCanon := canonicalMovieTitle(parsedTitle)
	if parsedCanon == "" {
		return false
	}
	if parsedCanon == targetCanon {
		return true
	}
	// Single-word show names (e.g. "From") require exact match to avoid false positives.
	if len(strings.Fields(targetCanon)) == 1 {
		return false
	}
	return strings.HasPrefix(parsedCanon, targetCanon+" ")
}

func episodeTier(scope release.TVScope) int {
	switch scope {
	case release.TVScopeEpisode:
		return 4
	case release.TVScopeBatch:
		return 3
	case release.TVScopeSeason:
		return 2
	case release.TVScopeSeries:
		return 1
	default:
		return 0
	}
}

func seasonTier(scope release.TVScope) int {
	switch scope {
	case release.TVScopeSeason:
		return 3
	case release.TVScopeBatch:
		return 2
	case release.TVScopeSeries:
		return 1
	default:
		return 0
	}
}

func sortScored(items []scoredResult) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].tier != items[j].tier {
			return items[i].tier > items[j].tier
		}
		if items[i].result.Seeders != items[j].result.Seeders {
			return items[i].result.Seeders > items[j].result.Seeders
		}
		return items[i].result.Peers > items[j].result.Peers
	})
}

func extractResults(items []scoredResult) []jacket.Result {
	out := make([]jacket.Result, len(items))
	for i, it := range items {
		out[i] = it.result
	}
	return out
}
