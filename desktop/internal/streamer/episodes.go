package streamer

import (
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// BatchEpisode describes a single video episode identified inside a multi-file
// torrent pack along with its live download completion state.
type BatchEpisode struct {
	FileIndex      int     `json:"file_index"`
	FileName       string  `json:"file_name"`
	FilePath       string  `json:"file_path"`
	Season         int     `json:"season"`
	Episode        int     `json:"episode"`
	Length         int64   `json:"length"`
	BytesCompleted int64   `json:"bytes_completed"`
	Percent        float64 `json:"percent"`
}

// Complete reports whether this episode file has finished downloading.
func (b BatchEpisode) Complete() bool {
	return b.Length > 0 && b.BytesCompleted >= b.Length
}

var (
	nonEpisodeClipRe = regexp.MustCompile(`(?i)(?:^|[/._\s\-\[\(])(?:sample|trailer|featurette|promo|deleted[\s._-]+scene)(?:$|[/._\s\-\]\)])`)
	extrasDirRe      = regexp.MustCompile(`(?i)(?:^|/)extras/`)

	// Pattern 1: S01E05 / S1E5 / S01.E05 / S01_E05 / S01 - E05
	sePatternRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,2})[\s._-]*e(\d{1,3})(?:v\d+|[^0-9]|$)`)
	// Pattern 2: 1x05 / 01x05
	nxPatternRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(\d{1,2})x(\d{1,3})(?:v\d+|[^a-z0-9]|$)`)
	// Pattern 3a: Season 1 Episode 5
	seasonEpRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])season[\s._-]*(\d{1,2})[\s._-]*(?:episode|ep\.?|e)[\s._-]*(\d{1,3})(?:v\d+|[^0-9]|$)`)
	// Pattern 3b: Episode 05 / Ep 05 / Ep.05 / E05
	epOnlyRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:episode|ep\.?|e)[\s._-]*(\d{1,3})(?:v\d+|[^a-z0-9]|$)`)
	// Parent folder season hint (e.g. "Season 2/Episode 05.mkv" or "S02/05.mkv")
	dirSeasonRe = regexp.MustCompile(`(?i)(?:^|[/._\s\-])(?:season[\s._-]*|s)(\d{1,2})(?:$|[/._\s\-])`)
	// Pattern 4: Anime dash or bracket episode numbers (boundaries checked in code so adjacent matches like " - 2024 - 04 " don't overlap-skip)
	animeDashRe    = regexp.MustCompile(`-\s*(\d{1,4})(?:v\d+)?`)
	animeBracketRe = regexp.MustCompile(`\[(\d{1,4})(?:v\d+)?\]`)
)

func isSampleOrExtraPath(filename string) bool {
	norm := strings.ReplaceAll(filename, "\\", "/")
	if extrasDirRe.MatchString(norm) {
		return true
	}
	return nonEpisodeClipRe.MatchString(norm)
}

func isIgnoredAnimeNumber(n int) bool {
	switch n {
	case 264, 265, 720, 1080:
		return true
	}
	return n >= 2020 && n <= 2035
}

func isDashLeadingBoundary(b byte) bool {
	return b == ' ' || b == '\t' || b == '_'
}

func isDashTrailingBoundary(b byte) bool {
	return b == ' ' || b == '\t' || b == '[' || b == '(' || b == '.' || b == '_' || b == '-'
}

func parseDirSeason(dir string) int {
	if dir == "" || dir == "." || dir == "/" {
		return 0
	}
	matches := dirSeasonRe.FindAllStringSubmatch(dir, -1)
	for i := len(matches) - 1; i >= 0; i-- {
		s, err := strconv.Atoi(matches[i][1])
		if err == nil && s > 0 && s <= 50 {
			return s
		}
	}
	return 0
}

// ParseSeasonEpisode extracts season and episode numbers from a filename or
// torrent file path. It rejects samples, trailers, featurettes, promos,
// deleted scenes, extras directories, and video resolutions like 1920x1080.
func ParseSeasonEpisode(filename string) (season, episode int, ok bool) {
	norm := strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/")
	if norm == "" || isSampleOrExtraPath(norm) {
		return 0, 0, false
	}

	base := path.Base(norm)
	dir := path.Dir(norm)
	baseNoExt := strings.TrimSuffix(base, path.Ext(base))
	if baseNoExt == "" {
		baseNoExt = base
	}

	// 1. S01E05 / S1E5 / S01.E05 / S01_E05 / S01 - E05
	if m := sePatternRe.FindStringSubmatch(baseNoExt); m != nil {
		s, errS := strconv.Atoi(m[1])
		e, errE := strconv.Atoi(m[2])
		if errS == nil && errE == nil && s >= 0 && s <= 50 && e > 0 && e <= 999 {
			return s, e, true
		}
	}

	// 2. 1x05 / 01x05 (rejecting resolutions such as 1920x1080, 1280x720, 3840x2160)
	for _, loc := range nxPatternRe.FindAllStringSubmatchIndex(baseNoExt, -1) {
		if loc[2] > 0 {
			prefix := baseNoExt[:loc[2]]
			if strings.HasSuffix(prefix, "1920") || strings.HasSuffix(prefix, "1280") || strings.HasSuffix(prefix, "3840") {
				continue
			}
		}
		s, errS := strconv.Atoi(baseNoExt[loc[2]:loc[3]])
		e, errE := strconv.Atoi(baseNoExt[loc[4]:loc[5]])
		if errS == nil && errE == nil && s >= 0 && s <= 50 && e > 0 && e <= 999 {
			return s, e, true
		}
	}

	// 3. Season 1 Episode 5 / Episode 05 / Ep 05 / Ep.05 / E05
	if m := seasonEpRe.FindStringSubmatch(baseNoExt); m != nil {
		s, errS := strconv.Atoi(m[1])
		e, errE := strconv.Atoi(m[2])
		if errS == nil && errE == nil && s >= 0 && s <= 50 && e > 0 && e <= 999 {
			return s, e, true
		}
	}
	if m := epOnlyRe.FindStringSubmatch(baseNoExt); m != nil {
		e, errE := strconv.Atoi(m[1])
		if errE == nil && e > 0 && e <= 999 {
			return parseDirSeason(dir), e, true
		}
	}

	// 4. Standalone anime numbering: " - 05 " / "[05]"
	for _, loc := range animeDashRe.FindAllStringSubmatchIndex(baseNoExt, -1) {
		if loc[0] > 0 && !isDashLeadingBoundary(baseNoExt[loc[0]-1]) {
			continue
		}
		if loc[1] < len(baseNoExt) && !isDashTrailingBoundary(baseNoExt[loc[1]]) {
			continue
		}
		e, errE := strconv.Atoi(baseNoExt[loc[2]:loc[3]])
		if errE != nil || e <= 0 || e > 999 || isIgnoredAnimeNumber(e) {
			continue
		}
		return parseDirSeason(dir), e, true
	}
	for _, loc := range animeBracketRe.FindAllStringSubmatchIndex(baseNoExt, -1) {
		e, errE := strconv.Atoi(baseNoExt[loc[2]:loc[3]])
		if errE != nil || e <= 0 || e > 999 || isIgnoredAnimeNumber(e) {
			continue
		}
		return parseDirSeason(dir), e, true
	}

	return 0, 0, false
}

// ExtractBatchEpisodes filters video files from a torrent file list, excludes
// sample/extra clips and tiny outlier clips (< 5% of median length when at
// least 3 video files are present), parses episode numbering, optionally scopes
// to targetSeason, and returns entries sorted by (Season, Episode, FilePath).
func ExtractBatchEpisodes(files []FileInfo, targetSeason int) []BatchEpisode {
	candidates := make([]FileInfo, 0, len(files))
	for _, f := range files {
		if !f.IsVideo {
			continue
		}
		if isSampleOrExtraPath(f.Path) || isSampleOrExtraPath(f.Name) {
			continue
		}
		candidates = append(candidates, f)
	}
	if len(candidates) == 0 {
		return nil
	}

	if len(candidates) >= 3 {
		var lengths []int64
		for _, f := range candidates {
			if f.Length > 0 {
				lengths = append(lengths, f.Length)
			}
		}
		if len(lengths) >= 3 {
			sort.Slice(lengths, func(i, j int) bool { return lengths[i] < lengths[j] })
			median := lengths[len(lengths)/2]
			if median > 0 {
				filtered := candidates[:0]
				for _, f := range candidates {
					// Keep entries with unknown length (0) or >= 5% of median.
					if f.Length > 0 && f.Length*20 < median {
						continue
					}
					filtered = append(filtered, f)
				}
				candidates = filtered
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	parsed := make([]BatchEpisode, 0, len(candidates))
	hasTargetSeason := false
	for _, f := range candidates {
		source := f.Path
		if source == "" {
			source = f.Name
		}
		s, e, ok := ParseSeasonEpisode(source)
		if !ok && f.Name != "" && f.Name != source {
			s, e, ok = ParseSeasonEpisode(f.Name)
		}
		if !ok {
			continue
		}
		if targetSeason > 0 && s == targetSeason {
			hasTargetSeason = true
		}
		parsed = append(parsed, BatchEpisode{
			FileIndex: f.Index,
			FileName:  f.Name,
			FilePath:  f.Path,
			Season:    s,
			Episode:   e,
			Length:    f.Length,
		})
	}

	var out []BatchEpisode
	if len(parsed) == 0 {
		sort.SliceStable(candidates, func(i, j int) bool {
			return candidates[i].Path < candidates[j].Path
		})
		out = make([]BatchEpisode, len(candidates))
		for i, f := range candidates {
			out[i] = BatchEpisode{
				FileIndex: f.Index,
				FileName:  f.Name,
				FilePath:  f.Path,
				Season:    targetSeason,
				Episode:   i + 1,
				Length:    f.Length,
			}
		}
		return out
	}

	if targetSeason > 0 && hasTargetSeason {
		out = make([]BatchEpisode, 0, len(parsed))
		for _, ep := range parsed {
			if ep.Season == targetSeason || ep.Season == 0 {
				out = append(out, ep)
			}
		}
	} else {
		out = parsed
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Season != out[j].Season {
			return out[i].Season < out[j].Season
		}
		if out[i].Episode != out[j].Episode {
			return out[i].Episode < out[j].Episode
		}
		return out[i].FilePath < out[j].FilePath
	})

	return out
}
