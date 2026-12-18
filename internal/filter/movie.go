package filter

import (
	"sort"
	"strings"
	"unicode"

	"github.com/unedtamps/orbit/internal/release"
	"github.com/unedtamps/orbit/pkg/jacket"
)

// MovieQuery describes the movie identity used to match Jackett results.
type MovieQuery struct {
	Title         string
	OriginalTitle string
	Year          int
	IMDbID        string
}

type scoredResult struct {
	result jacket.Result
	tier   int // higher is better: 3=IMDb exact, 2=exact title+year, 1=exact title±1yr or no-year
}

// MatchMovies filters and ranks Jackett results for a movie using IMDb ID
// equality and structured release parsing instead of substring regex.
func MatchMovies(results []jacket.Result, q MovieQuery) []jacket.Result {
	targetIMDb := normalizeIMDbID(q.IMDbID)
	targetTitles := buildCanonicalTitles(q.Title, q.OriginalTitle)

	matched := make([]scoredResult, 0, len(results))
	for _, r := range results {
		parsed := release.Parse(r.Title)
		if parsed.IsTV || parsed.IsExtra {
			continue
		}

		// Tier 3: Exact IMDb ID match (trusted even for localized torrent titles).
		if targetIMDb != "" && normalizeIMDbID(r.IMDBID) == targetIMDb {
			matched = append(matched, scoredResult{result: r, tier: 3})
			continue
		}

		if len(targetTitles) == 0 {
			continue
		}

		parsedCanonical := canonicalMovieTitle(parsed.Title)
		if !matchesAnyTitle(parsedCanonical, targetTitles) {
			continue
		}

		tier, ok := evaluateYear(parsed.Year, q.Year)
		if !ok {
			continue
		}
		matched = append(matched, scoredResult{result: r, tier: tier})
	}

	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].tier != matched[j].tier {
			return matched[i].tier > matched[j].tier
		}
		if matched[i].result.Seeders != matched[j].result.Seeders {
			return matched[i].result.Seeders > matched[j].result.Seeders
		}
		return matched[i].result.Peers > matched[j].result.Peers
	})

	out := make([]jacket.Result, len(matched))
	for i, m := range matched {
		out[i] = m.result
	}
	return out
}

func evaluateYear(parsedYear, targetYear int) (tier int, ok bool) {
	if targetYear == 0 {
		return 2, true
	}
	if parsedYear == 0 {
		return 1, true
	}
	diff := parsedYear - targetYear
	if diff < 0 {
		diff = -diff
	}
	switch diff {
	case 0:
		return 2, true
	case 1:
		return 1, true
	default:
		return 0, false
	}
}

func normalizeIMDbID(id string) string {
	id = strings.TrimSpace(strings.ToLower(id))
	if id == "" {
		return ""
	}
	id = strings.TrimPrefix(id, "tt")
	id = strings.TrimLeft(id, "0")
	return id
}

var romanReplacements = map[string]string{
	"ii":   "2",
	"iii":  "3",
	"iv":   "4",
	"v":    "5",
	"vi":   "6",
	"vii":  "7",
	"viii": "8",
	"ix":   "9",
	"x":    "10",
}

func canonicalMovieTitle(s string) string {
	s = Normalize(s)
	s = strings.ReplaceAll(s, "&", " and ")
	words := strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for i, w := range words {
		if repl, ok := romanReplacements[w]; ok {
			words[i] = repl
		}
	}
	return strings.Join(words, " ")
}

func buildCanonicalTitles(titles ...string) []string {
	seen := make(map[string]struct{}, len(titles))
	out := make([]string, 0, len(titles))
	for _, t := range titles {
		c := canonicalMovieTitle(t)
		if c == "" {
			continue
		}
		if _, dup := seen[c]; dup {
			continue
		}
		seen[c] = struct{}{}
		out = append(out, c)
	}
	return out
}

func matchesAnyTitle(parsed string, targets []string) bool {
	if parsed == "" {
		return false
	}
	for _, t := range targets {
		if parsed == t {
			return true
		}
	}
	return false
}
