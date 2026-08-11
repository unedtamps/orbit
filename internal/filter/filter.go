// Package filter provides relevance filters for Jackett search results.
package filter

import (
	"regexp"
	"strings"
	"unicode"

	jackett "github.com/webtor-io/go-jackett"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

var multiHyphen = regexp.MustCompile(`-{2,}`)

var stripCombining = transform.Chain(
	norm.NFD,
	transform.RemoveFunc(func(r rune) bool {
		return unicode.Is(unicode.Mn, r)
	}),
	norm.NFC,
)

// Normalize lowercases s and strips Unicode combining marks
// (e.g. "München" -> "munchen", "Straße" -> "strasse").
func Normalize(s string) string {
	s = strings.ReplaceAll(s, "ß", "ss")
	result, _, _ := transform.String(stripCombining, strings.ToLower(s))
	return result
}

// Slugify converts s to a lowercase URL-safe slug
// (e.g. "The Dark Knight" -> "the-dark-knight").
func Slugify(s string) string {
	s = Normalize(s)
	s = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			return r
		}
		if r == ' ' || r == '_' {
			return '-'
		}
		return -1
	}, s)
	s = multiHyphen.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	return s
}

var stopWords = map[string]struct{}{
	"the": {}, "a": {}, "an": {}, "and": {}, "of": {},
	"for": {}, "to": {}, "in": {}, "on": {}, "with": {},
	"it": {},
}

func splitWords(s string) []string {
	s = Normalize(s)
	return strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// Tokenize returns the significant (non stop-word) tokens of s.
func Tokenize(s string) []string {
	tokens := make([]string, 0, len(s))
	for _, w := range splitWords(s) {
		if _, ok := stopWords[w]; ok {
			continue
		}
		tokens = append(tokens, w)
	}
	return tokens
}

// FilterMovieResults keeps results whose titles contain every significant
// token of the movie title, the exact year when one is given, and no
// season/episode marker (TV content). For single-word titles (e.g.
// "From"), the name must be immediately followed by the year or the end
// of the title. The year check is enforced even when no significant
// tokens can be derived (e.g. title "It").
func FilterMovieResults(results []jackett.Result, title, year string) []jackett.Result {
	tokens := Tokenize(title)
	normalized := Normalize(title)
	phrase := compactPhrase(normalized)
	adjacent := len(strings.Fields(normalized)) == 1 && len(phrase) >= 3

	var yearRe *regexp.Regexp
	if year != "" {
		yearRe = regexp.MustCompile(`\b` + regexp.QuoteMeta(year) + `\b`)
	}

	filtered := make([]jackett.Result, 0, len(results))
	for _, r := range results {
		compacted := compactPhrase(Normalize(r.Title))
		if anySE.MatchString(compacted) {
			continue
		}
		if yearRe != nil && !yearRe.MatchString(Normalize(r.Title)) {
			continue
		}
		if adjacent {
			idx := strings.Index(compacted, phrase)
			if idx < 0 {
				continue
			}
			rest := compacted[idx+len(phrase):]
			if rest != "" && !compactYear.MatchString(rest) {
				continue
			}
		} else if len(tokens) > 0 && !matchesAllTokens(r.Title, tokens) {
			continue
		}
		filtered = append(filtered, r)
	}
	return filtered
}

// matchesAllTokens reports whether every token appears as a whole word in title.
func matchesAllTokens(title string, tokens []string) bool {
	words := splitWords(title)
	if len(words) == 0 {
		return false
	}
	set := make(map[string]struct{}, len(words))
	for _, w := range words {
		set[w] = struct{}{}
	}
	for _, t := range tokens {
		if _, ok := set[t]; !ok {
			return false
		}
	}
	return true
}

var (
	// compactSE matches a season/episode marker at the start of a
	// compacted title fragment (e.g. "s01e12", "1x12", "season1episode12").
	compactSE = regexp.MustCompile(`^(?:s0*\d{1,2}e0*\d{1,2}|0*\d{1,2}x0*\d{1,2}|season0*\d{1,2}episode0*\d{1,2})`)
	// compactYear matches a release year (19xx/20xx) at the start of a
	// compacted title fragment.
	compactYear = regexp.MustCompile(`^(?:19|20)\d{2}`)
	// anySE matches a season/episode marker anywhere in a compacted title
	// (e.g. "s01e01", "1x12", "season1episode12"). Movie releases never
	// carry one, so its presence marks the result as TV content.
	anySE = regexp.MustCompile(`(?i)(?:s0*\d{1,2}e0*\d{1,2}|\d{1,2}x\d{1,2}|season0*\d{1,2}episode0*\d{1,2})`)
)

// FilterEpisodeResults keeps only results whose titles carry the exact
// season/episode marker (e.g. S01E12, S01.E12, 1x12) and contain the
// show name as a contiguous phrase. For single-word show names (e.g.
// "From"), the name must be immediately followed by the S/E marker or
// a year, so titles of other shows that merely contain the word are
// dropped. Titles with a different episode or season, season packs,
// unmarked titles, or a different show are dropped. When no result
// contains the show name phrase, the S/E-only matches are kept to avoid
// dropping releases that abbreviate the show name.
func FilterEpisodeResults(results []jackett.Result, showName, season, episode string) []jackett.Result {
	re := regexp.MustCompile(episodePattern(season, episode))
	matched := make([]jackett.Result, 0, len(results))
	for _, r := range results {
		if re.MatchString(r.Title) {
			matched = append(matched, r)
		}
	}

	normalized := Normalize(showName)
	phrase := compactPhrase(normalized)
	if len(phrase) < 3 {
		return matched
	}
	adjacent := len(strings.Fields(normalized)) == 1

	filtered := make([]jackett.Result, 0, len(matched))
	for _, r := range matched {
		compacted := compactPhrase(Normalize(r.Title))
		idx := strings.Index(compacted, phrase)
		if idx < 0 {
			continue
		}
		if adjacent {
			rest := compacted[idx+len(phrase):]
			if rest != "" && !compactSE.MatchString(rest) && !compactYear.MatchString(rest) {
				continue
			}
		}
		filtered = append(filtered, r)
	}
	if len(filtered) == 0 {
		return matched
	}
	return filtered
}

// compactPhrase removes all non-alphanumeric characters so that
// "The.Office", "The Office" and "theoffice" compare equal.
func compactPhrase(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, s)
}

// episodePattern builds a case-insensitive regex matching the exact
// season/episode marker in common release formats: S01E12, S01.E12,
// S01 E12, S01.12, s1e12, 1x12, Season 1 Episode 12.
func episodePattern(season, episode string) string {
	s := strings.TrimLeft(season, "0")
	e := strings.TrimLeft(episode, "0")
	if s == "" {
		s = "0"
	}
	if e == "" {
		e = "0"
	}
	return `(?i)\b(?:s(?:eason)?[ .\-]?0*` + s + `(?:[ .\-]?e(?:pisode)?|\.)[ .\-]?0*` + e + `|0*` + s + `[x×]0*` + e + `)\b`
}
