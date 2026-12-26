package ui

import (
	"sort"
	"strings"

	"github.com/unedtamps/orbit-desktop/internal/api"
)

// qualityDisplayOrder defines the YouTube-style resolution picker order.
var qualityDisplayOrder = []string{"4K", "1080p", "720p", "480p", "SD"}

// qualityDefaultOrder defines the automatic initial selection order:
// always prefer 1080p first, then fall back cleanly.
var qualityDefaultOrder = []string{"1080p", "720p", "4K", "480p", "SD"}

type sourceCandidate struct {
	Quality string
	Index   int
	Key     string
	Magnet  api.MagnetResult
}

// sourcePlan organizes raw backend releases into clean resolution buckets
// sorted by highest seeders first, and remembers working vs failed sources
// across quality switches and failovers.
type sourcePlan struct {
	Groups     map[string][]api.MagnetResult
	Qualities  []string
	WorkingKey map[string]string
	FailedKeys map[string]bool
}

// NormalizeQuality maps raw quality/title strings into clean streaming labels.
func NormalizeQuality(quality, title string) string {
	combined := strings.ToUpper(strings.TrimSpace(quality) + " " + strings.TrimSpace(title))
	switch {
	case strings.Contains(combined, "2160") || strings.Contains(combined, "4K") || strings.Contains(combined, "UHD"):
		return "4K"
	case strings.Contains(combined, "1080") || strings.Contains(combined, "FHD"):
		return "1080p"
	case strings.Contains(combined, "720"):
		return "720p"
	case strings.Contains(combined, "480") || strings.Contains(combined, "576"):
		return "480p"
	default:
		return "SD"
	}
}

func candidateKey(m api.MagnetResult) string {
	if h := strings.ToLower(strings.TrimSpace(m.InfoHash)); h != "" {
		return "ih:" + h
	}
	if u := strings.TrimSpace(m.MagnetURI); u != "" {
		return "mag:" + u
	}
	if l := strings.TrimSpace(m.Link); l != "" {
		return "lnk:" + l
	}
	return "title:" + m.Title
}

// BuildSourcePlan deduplicates, buckets by resolution, and sorts every bucket
// by highest seeders first (then peers desc, then streaming-friendly size).
func BuildSourcePlan(results []api.MagnetResult) *sourcePlan {
	plan := &sourcePlan{
		Groups:     make(map[string][]api.MagnetResult),
		WorkingKey: make(map[string]string),
		FailedKeys: make(map[string]bool),
	}

	seen := make(map[string]bool, len(results))
	for _, m := range results {
		if strings.TrimSpace(m.MagnetURI) == "" && strings.TrimSpace(m.Link) == "" {
			continue
		}
		key := candidateKey(m)
		if seen[key] {
			continue
		}
		seen[key] = true
		q := NormalizeQuality(m.Quality, m.Title)
		plan.Groups[q] = append(plan.Groups[q], m)
	}

	for _, q := range qualityDisplayOrder {
		items := plan.Groups[q]
		if len(items) == 0 {
			continue
		}
		sort.SliceStable(items, func(i, j int) bool {
			a, b := items[i], items[j]
			ta, tb := sourceStreamTier(q, a), sourceStreamTier(q, b)
			if ta != tb {
				return ta < tb
			}

			if ta == 1 {
				// Within the Tier 1 sweet spot, prefer clean rips over CAM/TS.
				aCam, bCam := isCamRelease(a.Title), isCamRelease(b.Title)
				if aCam != bCam {
					return !aCam
				}
				// Once a source has plenty of seeders (>= 30), smaller size starts
				// faster and streams with far less buffering than a larger file.
				aPlenty, bPlenty := a.Seeders >= 30, b.Seeders >= 30
				if aPlenty != bPlenty {
					return aPlenty
				}
				if aPlenty && bPlenty && a.Size > 0 && b.Size > 0 && a.Size != b.Size {
					return a.Size < b.Size
				}
			}

			if a.Seeders != b.Seeders {
				return a.Seeders > b.Seeders
			}
			if a.Peers != b.Peers {
				return a.Peers > b.Peers
			}
			// Prefer non-zero moderate file sizes for faster startup when seeds tie.
			if a.Size > 0 && b.Size > 0 && a.Size != b.Size {
				return a.Size < b.Size
			}
			return a.Title < b.Title
		})
		plan.Groups[q] = items
		plan.Qualities = append(plan.Qualities, q)
	}

	return plan
}

// sourceStreamTier classifies a candidate into 4 streaming tiers (1 = best):
//
//	Tier 1: Sweet spot (> 15 seeders, compact streamable size above fake/sample floor)
//	Tier 2: Healthy mid-size (> 15 seeders, moderate bitrate or unknown size)
//	Tier 3: Large high-bitrate / remux (> 15 seeders, > Tier 2 cap)
//	Tier 4: Low seeders (<= 15) or suspiciously tiny sample/fake files
func sourceStreamTier(quality string, m api.MagnetResult) int {
	if m.Seeders <= 15 {
		return 4
	}
	if m.Size == 0 {
		return 2
	}

	const (
		miB = uint64(1 << 20)
		giB = uint64(1 << 30)
	)
	if isMultiEpisodePack(m.PackType) {
		switch {
		case m.Size <= 25*giB:
			return 1
		case m.Size <= 60*giB:
			return 2
		default:
			return 3
		}
	}
	switch quality {
	case "1080p":
		switch {
		case m.Size < 300*miB:
			return 4
		case m.Size <= 2*giB+512*miB: // <= 2.5 GiB
			return 1
		case m.Size <= 4*giB+512*miB: // <= 4.5 GiB
			return 2
		default:
			return 3
		}
	case "720p":
		switch {
		case m.Size < 150*miB:
			return 4
		case m.Size <= giB+102*miB: // <= ~1.1 GiB
			return 1
		case m.Size <= 2*giB+512*miB: // <= 2.5 GiB
			return 2
		default:
			return 3
		}
	case "4K":
		switch {
		case m.Size < giB:
			return 4
		case m.Size <= 8*giB:
			return 1
		case m.Size <= 16*giB:
			return 2
		default:
			return 3
		}
	default:
		if m.Size < 100*miB {
			return 4
		}
		if m.Size <= giB+512*miB {
			return 1
		}
		return 2
	}
}

func isMultiEpisodePack(packType string) bool {
	return strings.EqualFold(packType, "season") ||
		strings.EqualFold(packType, "batch") ||
		strings.EqualFold(packType, "series")
}

func isCamRelease(title string) bool {
	up := " " + strings.ToUpper(title) + " "
	replacer := strings.NewReplacer(".", " ", "_", " ", "-", " ", "[", " ", "]", " ", "(", " ", ")", " ")
	norm := replacer.Replace(up)
	for _, tok := range []string{" CAM ", " CAMRIP ", " HDCAM ", " HDTS ", " TELESYNC ", " TS ", " TC ", " TELECINE "} {
		if strings.Contains(norm, tok) {
			return true
		}
	}
	return false
}

// DefaultQuality returns 1080p when available, otherwise the best fallback tier.
func (p *sourcePlan) DefaultQuality() string {
	if p == nil || len(p.Qualities) == 0 {
		return ""
	}
	for _, q := range qualityDefaultOrder {
		if len(p.Groups[q]) > 0 {
			return q
		}
	}
	return p.Qualities[0]
}

// MarkWorking remembers the candidate that successfully started playing for its
// quality tier so switching back reconnects to it immediately.
func (p *sourcePlan) MarkWorking(c sourceCandidate) {
	if p == nil || c.Key == "" {
		return
	}
	p.WorkingKey[c.Quality] = c.Key
	delete(p.FailedKeys, c.Key)
}

// MarkFailed excludes a dead/unreachable candidate from subsequent retries.
func (p *sourcePlan) MarkFailed(c sourceCandidate) {
	if p == nil || c.Key == "" {
		return
	}
	p.FailedKeys[c.Key] = true
	if p.WorkingKey[c.Quality] == c.Key {
		delete(p.WorkingKey, c.Quality)
	}
}

// Queue returns the ordered failover sequence for preferredQuality.
// Previously-working sources for a tier come first, followed by remaining
// highest-seeded non-failed sources. When allowFallback is true, it cascades
// through other resolution tiers in qualityDefaultOrder so initial playback
// tries every available source before giving up.
func (p *sourcePlan) Queue(preferredQuality string, allowFallback bool) []sourceCandidate {
	if p == nil || len(p.Qualities) == 0 {
		return nil
	}

	var tierOrder []string
	addedTier := make(map[string]bool)
	if preferredQuality != "" && len(p.Groups[preferredQuality]) > 0 {
		tierOrder = append(tierOrder, preferredQuality)
		addedTier[preferredQuality] = true
	}
	if allowFallback {
		for _, q := range qualityDefaultOrder {
			if !addedTier[q] && len(p.Groups[q]) > 0 {
				tierOrder = append(tierOrder, q)
				addedTier[q] = true
			}
		}
		for _, q := range p.Qualities {
			if !addedTier[q] && len(p.Groups[q]) > 0 {
				tierOrder = append(tierOrder, q)
				addedTier[q] = true
			}
		}
	}

	var queue []sourceCandidate
	for _, q := range tierOrder {
		items := p.Groups[q]
		workKey := p.WorkingKey[q]

		// First: previously-proven working source for this quality tier.
		if workKey != "" && !p.FailedKeys[workKey] {
			for idx, m := range items {
				k := candidateKey(m)
				if k == workKey {
					queue = append(queue, sourceCandidate{
						Quality: q,
						Index:   idx,
						Key:     k,
						Magnet:  m,
					})
					break
				}
			}
		}

		// Next: all remaining highest-seeded sources that haven't failed.
		for idx, m := range items {
			k := candidateKey(m)
			if k == workKey || p.FailedKeys[k] {
				continue
			}
			queue = append(queue, sourceCandidate{
				Quality: q,
				Index:   idx,
				Key:     k,
				Magnet:  m,
			})
		}
	}

	return queue
}

// AvailableQualities returns resolution tiers that still have at least one
// non-failed candidate.
func (p *sourcePlan) AvailableQualities() []string {
	if p == nil {
		return nil
	}
	var out []string
	for _, q := range p.Qualities {
		for _, m := range p.Groups[q] {
			if !p.FailedKeys[candidateKey(m)] {
				out = append(out, q)
				break
			}
		}
	}
	return out
}

// CandidatesForQuality returns all sources in a quality tier in stable order
// (highest seeders first), used for the in-player Server selector.
func (p *sourcePlan) CandidatesForQuality(quality string) []sourceCandidate {
	if p == nil || quality == "" {
		return nil
	}
	items := p.Groups[quality]
	if len(items) == 0 {
		return nil
	}
	out := make([]sourceCandidate, 0, len(items))
	for idx, m := range items {
		out = append(out, sourceCandidate{
			Quality: quality,
			Index:   idx,
			Key:     candidateKey(m),
			Magnet:  m,
		})
	}
	return out
}

// ServerNumber returns the 1-based position and total server count for key inside
// quality (e.g. 2, 5 for "Server 2/5"). Returns (0, total) if not found.
func (p *sourcePlan) ServerNumber(quality, key string) (int, int) {
	if p == nil || quality == "" {
		return 0, 0
	}
	items := p.Groups[quality]
	total := len(items)
	for idx, m := range items {
		if candidateKey(m) == key {
			return idx + 1, total
		}
	}
	return 0, total
}

// IsFailed reports whether a candidate key previously failed to connect.
func (p *sourcePlan) IsFailed(key string) bool {
	if p == nil || key == "" {
		return false
	}
	return p.FailedKeys[key]
}

// QueueFromCandidate builds a failover queue for quality starting with
// targetKey (even if previously marked failed, since the user picked it
// explicitly), followed by remaining non-failed candidates in the same quality.
func (p *sourcePlan) QueueFromCandidate(quality, targetKey string) []sourceCandidate {
	if p == nil || quality == "" {
		return nil
	}
	items := p.Groups[quality]
	if len(items) == 0 {
		return nil
	}

	delete(p.FailedKeys, targetKey)

	var queue []sourceCandidate
	targetIdx := -1
	for idx, m := range items {
		if candidateKey(m) == targetKey {
			targetIdx = idx
			queue = append(queue, sourceCandidate{
				Quality: quality,
				Index:   idx,
				Key:     targetKey,
				Magnet:  m,
			})
			break
		}
	}
	if targetIdx < 0 {
		return p.Queue(quality, false)
	}

	// Follow with candidates after targetIdx, wrapping around to earlier ones,
	// skipping already-failed sources.
	for offset := 1; offset < len(items); offset++ {
		idx := (targetIdx + offset) % len(items)
		m := items[idx]
		k := candidateKey(m)
		if p.FailedKeys[k] {
			continue
		}
		queue = append(queue, sourceCandidate{
			Quality: quality,
			Index:   idx,
			Key:     k,
			Magnet:  m,
		})
	}
	return queue
}

// NextCandidateInQuality picks the next server in the same quality tier after
// currentKey, preferring non-failed sources and wrapping around if needed.
func (p *sourcePlan) NextCandidateInQuality(quality, currentKey string) (sourceCandidate, bool) {
	if p == nil || quality == "" {
		return sourceCandidate{}, false
	}
	items := p.Groups[quality]
	if len(items) < 2 {
		return sourceCandidate{}, false
	}
	curIdx := -1
	for idx, m := range items {
		if candidateKey(m) == currentKey {
			curIdx = idx
			break
		}
	}
	if curIdx < 0 {
		curIdx = 0
	}

	// First pass: next non-failed server in the same quality.
	for offset := 1; offset < len(items); offset++ {
		idx := (curIdx + offset) % len(items)
		m := items[idx]
		k := candidateKey(m)
		if !p.FailedKeys[k] {
			return sourceCandidate{Quality: quality, Index: idx, Key: k, Magnet: m}, true
		}
	}
	// Second pass: wrap to the next server even if previously failed so the user
	// can always manually retry another server.
	idx := (curIdx + 1) % len(items)
	m := items[idx]
	return sourceCandidate{Quality: quality, Index: idx, Key: candidateKey(m), Magnet: m}, true
}
