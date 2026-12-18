package fetcher

import (
	"encoding/base32"
	"encoding/hex"
	"net/url"
	"regexp"
	"strings"

	"github.com/unedtamps/orbit/pkg/jacket"
)

var (
	btihRe    = regexp.MustCompile(`(?i)xt=urn:btih:([a-z0-9]{32,40})`)
	hex40Re   = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	base32Re  = regexp.MustCompile(`^[A-Za-z2-7]{32}$`)
)

// ExtractInfoHash extracts a torrent's BitTorrent v1 infohash from any available
// field on r (InfoHash, MagnetURI, Link, or ID) and normalizes it to a lowercase
// 40-character hex string (converting 32-char Base32 BTIH to hex).
func ExtractInfoHash(r jacket.Result) string {
	if h := normalizeHash(r.InfoHash); h != "" {
		return h
	}
	if h := extractHashFromMagnet(r.MagnetURI); h != "" {
		return h
	}
	if h := extractHashFromMagnet(r.Link); h != "" {
		return h
	}
	if h := extractHashFromMagnet(r.ID); h != "" {
		return h
	}
	if h := extractHashFromURLPath(r.ID); h != "" {
		return h
	}
	return ""
}

// DedupeResults normalizes InfoHash on each result and removes duplicates that
// share the same infohash (or identical non-empty Link when no hash is present).
// When duplicates collide, the copy with more seeders (then peers) wins while
// preserving MagnetURI and IMDBID from any losing duplicate.
func DedupeResults(results []jacket.Result) []jacket.Result {
	seen := make(map[string]int, len(results))
	out := make([]jacket.Result, 0, len(results))

	for _, r := range results {
		if h := ExtractInfoHash(r); h != "" {
			r.InfoHash = h
		}

		key := dedupeKey(r)
		if idx, ok := seen[key]; ok {
			out[idx] = mergeDuplicate(out[idx], r)
			continue
		}
		seen[key] = len(out)
		out = append(out, r)
	}
	return out
}

// MergeAndDedupe combines two result slices and deduplicates them by infohash.
func MergeAndDedupe(a, b []jacket.Result) []jacket.Result {
	combined := make([]jacket.Result, 0, len(a)+len(b))
	combined = append(combined, a...)
	combined = append(combined, b...)
	return DedupeResults(combined)
}

func dedupeKey(r jacket.Result) string {
	if r.InfoHash != "" {
		return "hash:" + r.InfoHash
	}
	if r.Link != "" {
		return "link:" + r.Link
	}
	return "title:" + strings.ToLower(strings.TrimSpace(r.Title))
}

func mergeDuplicate(existing, candidate jacket.Result) jacket.Result {
	winner, loser := existing, candidate
	// Prefer an unpacked BEP-53 single-episode entry over the whole season/batch pack.
	existingUnpacked := existing.PackType == "episode" && strings.Contains(existing.MagnetURI, "&so=")
	candidateUnpacked := candidate.PackType == "episode" && strings.Contains(candidate.MagnetURI, "&so=")
	if candidateUnpacked && !existingUnpacked {
		winner, loser = candidate, existing
	} else if !existingUnpacked && (candidate.Seeders > existing.Seeders ||
		(candidate.Seeders == existing.Seeders && candidate.Peers > existing.Peers)) {
		winner, loser = candidate, existing
	}
	if winner.InfoHash == "" && loser.InfoHash != "" {
		winner.InfoHash = loser.InfoHash
	}
	if winner.MagnetURI == "" && loser.MagnetURI != "" {
		winner.MagnetURI = loser.MagnetURI
	}
	if winner.IMDBID == "" && loser.IMDBID != "" {
		winner.IMDBID = loser.IMDBID
	}
	if winner.PackType == "" && loser.PackType != "" {
		winner.PackType = loser.PackType
	}
	return winner
}

func normalizeHash(raw string) string {
	s := strings.TrimSpace(raw)
	if hex40Re.MatchString(s) {
		return strings.ToLower(s)
	}
	if base32Re.MatchString(s) {
		decoded, err := base32.StdEncoding.DecodeString(strings.ToUpper(s))
		if err == nil && len(decoded) == 20 {
			return hex.EncodeToString(decoded)
		}
	}
	return ""
}

func extractHashFromMagnet(s string) string {
	if s == "" {
		return ""
	}
	m := btihRe.FindStringSubmatch(s)
	if len(m) < 2 {
		return ""
	}
	return normalizeHash(m[1])
}

func extractHashFromURLPath(rawURL string) string {
	if rawURL == "" || (!strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://")) {
		return ""
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	for _, seg := range strings.Split(strings.Trim(parsed.Path, "/"), "/") {
		if hex40Re.MatchString(seg) {
			return strings.ToLower(seg)
		}
	}
	return ""
}
