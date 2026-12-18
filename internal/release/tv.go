package release

import (
	"regexp"
	"strconv"
	"strings"
)

// TVScope describes whether a TV torrent targets a single episode, a multi-episode
// batch, a full season pack, or a multi-season / complete series pack.
type TVScope string

const (
	TVScopeNone    TVScope = ""
	TVScopeEpisode TVScope = "episode"
	TVScopeBatch   TVScope = "batch"
	TVScopeSeason  TVScope = "season"
	TVScopeSeries  TVScope = "series"
)

// TVInfo holds parsed season/episode coverage for a TV torrent release.
type TVInfo struct {
	Scope       TVScope
	SeasonStart int
	SeasonEnd   int
	EpStart     int
	EpEnd       int
}

var (
	// Multi-episode ranges: S01E01-E08, S01E01-08, S01.E01-E08, S01E01~E08, S01E04E05
	tvBatchSERe = regexp.MustCompile(`(?i)\bs0*(\d{1,2})[.\- ]?e0*(\d{1,3})(?:[.\- ~]+e?0*(\d{1,3})|e0*(\d{1,3}))\b`)
	// Multi-episode 1x01-1x08 or 1x01-08
	tvBatchXRe = regexp.MustCompile(`(?i)\b0*(\d{1,2})[x×]0*(\d{1,3})[.\- ~]+(?:\d{1,2}[x×])?0*(\d{1,3})\b`)

	// Single episode: S01E05, S01.E05, S01 E05, Season 1 Episode 5, 1x05
	tvSingleSERe   = regexp.MustCompile(`(?i)\bs(?:eason)?[.\- ]?0*(\d{1,2})[.\- ]?e(?:pisode)?[.\- ]?0*(\d{1,3})\b`)
	tvSingleXRe    = regexp.MustCompile(`(?i)\b0*(\d{1,2})[x×]0*(\d{1,3})\b`)

	// Multi-season ranges: S01-S05, S01-05, Seasons 1-5, Season 1-3, S01 to S05
	tvMultiSeasonRe = regexp.MustCompile(`(?i)\b(?:s(?:easons?)?[.\- ]?0*(\d{1,2})[.\- ]*(?:-|to|–|~)[.\- ]*s?0*(\d{1,2}))\b`)
	// Complete series without explicit season range
	tvCompleteSeriesRe = regexp.MustCompile(`(?i)\b(?:complete[.\- ]+series|all[.\- ]+seasons|full[.\- ]+series)\b`)

	// Single season pack: S01, Season 1, Season 01
	tvSingleSeasonRe = regexp.MustCompile(`(?i)\b(?:s0*(\d{1,2})|season[.\- ]+0*(\d{1,2}))\b`)
)

// ParseTV extracts TV scope and season/episode ranges from a release name.
func ParseTV(raw string) TVInfo {
	spaced := strings.NewReplacer(".", " ", "_", " ").Replace(raw)

	// 1. Episode batch / range (check before single episode so S01E01-E08 isn't truncated).
	if m := tvBatchSERe.FindStringSubmatch(spaced); m != nil {
		s, _ := strconv.Atoi(m[1])
		e1, _ := strconv.Atoi(m[2])
		e2Str := m[3]
		if e2Str == "" {
			e2Str = m[4]
		}
		e2, _ := strconv.Atoi(e2Str)
		if e2 >= e1 {
			return TVInfo{Scope: TVScopeBatch, SeasonStart: s, SeasonEnd: s, EpStart: e1, EpEnd: e2}
		}
	}
	if m := tvBatchXRe.FindStringSubmatch(spaced); m != nil {
		s, _ := strconv.Atoi(m[1])
		e1, _ := strconv.Atoi(m[2])
		e2, _ := strconv.Atoi(m[3])
		if e2 >= e1 {
			return TVInfo{Scope: TVScopeBatch, SeasonStart: s, SeasonEnd: s, EpStart: e1, EpEnd: e2}
		}
	}

	// 2. Single episode.
	if m := tvSingleSERe.FindStringSubmatch(spaced); m != nil {
		s, _ := strconv.Atoi(m[1])
		e, _ := strconv.Atoi(m[2])
		return TVInfo{Scope: TVScopeEpisode, SeasonStart: s, SeasonEnd: s, EpStart: e, EpEnd: e}
	}
	if m := tvSingleXRe.FindStringSubmatch(spaced); m != nil {
		s, _ := strconv.Atoi(m[1])
		e, _ := strconv.Atoi(m[2])
		return TVInfo{Scope: TVScopeEpisode, SeasonStart: s, SeasonEnd: s, EpStart: e, EpEnd: e}
	}

	// 3. Multi-season range / complete series.
	if m := tvMultiSeasonRe.FindStringSubmatch(spaced); m != nil {
		s1, _ := strconv.Atoi(m[1])
		s2, _ := strconv.Atoi(m[2])
		if s2 > s1 && s2 <= 50 {
			return TVInfo{Scope: TVScopeSeries, SeasonStart: s1, SeasonEnd: s2}
		}
	}
	if tvCompleteSeriesRe.MatchString(spaced) {
		return TVInfo{Scope: TVScopeSeries}
	}

	// 4. Single season pack (only reached when no episode marker exists).
	if m := tvSingleSeasonRe.FindStringSubmatch(spaced); m != nil {
		sStr := m[1]
		if sStr == "" {
			sStr = m[2]
		}
		s, _ := strconv.Atoi(sStr)
		if s > 0 && s <= 50 {
			return TVInfo{Scope: TVScopeSeason, SeasonStart: s, SeasonEnd: s}
		}
	}

	return TVInfo{Scope: TVScopeNone}
}

// MatchesEpisode reports whether this TV release covers the given (season, episode).
func (t TVInfo) MatchesEpisode(season, episode int) bool {
	switch t.Scope {
	case TVScopeEpisode:
		return t.SeasonStart == season && t.EpStart == episode
	case TVScopeBatch:
		return t.SeasonStart == season && episode >= t.EpStart && episode <= t.EpEnd
	case TVScopeSeason:
		return t.SeasonStart == season
	case TVScopeSeries:
		if t.SeasonStart == 0 && t.SeasonEnd == 0 {
			return true
		}
		return season >= t.SeasonStart && season <= t.SeasonEnd
	default:
		return false
	}
}

// MatchesSeason reports whether this TV release covers the given season as a pack/batch.
func (t TVInfo) MatchesSeason(season int) bool {
	switch t.Scope {
	case TVScopeBatch, TVScopeSeason:
		return t.SeasonStart == season
	case TVScopeSeries:
		if t.SeasonStart == 0 && t.SeasonEnd == 0 {
			return true
		}
		return season >= t.SeasonStart && season <= t.SeasonEnd
	default:
		return false
	}
}
