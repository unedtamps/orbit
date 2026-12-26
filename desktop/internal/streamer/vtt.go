package streamer

import (
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxSubtitleFileBytes = 20 << 20 // 20 MiB

// Cue represents a single subtitle cue window and its cleaned plain text.
type Cue struct {
	Start time.Duration
	End   time.Duration
	Text  string
}

// Track holds parsed subtitle cues sorted by start time.
type Track struct {
	Cues   []Cue
	maxEnd []time.Duration // prefix maximum of Cues[0..i].End for fast overlap lookup
}

var (
	htmlTagRe      = regexp.MustCompile(`<[^>]+>`)
	assOverrideRe  = regexp.MustCompile(`\{[^}]*\}`)
	blankLinesRe   = regexp.MustCompile(`\n{2,}`)
	defaultASSCols = []string{"layer", "start", "end", "style", "name", "marginl", "marginr", "marginv", "effect", "text"}
)

// IsSubtitleFile reports whether path has a supported subtitle extension
// (.vtt, .srt, .ass, or .ssa, case-insensitive).
func IsSubtitleFile(path string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(path))) {
	case ".vtt", ".srt", ".ass", ".ssa":
		return true
	default:
		return false
	}
}

// ParseSubtitle parses a subtitle file's contents in ASS/SSA, WebVTT, or SRT
// format based on filename extension or content sniffing.
func ParseSubtitle(filename, content string) *Track {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	if ext == ".ass" || ext == ".ssa" || looksLikeASS(content) {
		return parseASS(content)
	}
	return ParseVTT(content)
}

// ParseSubtitleFile reads a subtitle file from disk (rejecting files larger
// than 20 MiB) and parses it with ParseSubtitle.
func ParseSubtitleFile(path string) (*Track, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, fmt.Errorf("subtitle path is a directory: %s", path)
	}
	if st.Size() > maxSubtitleFileBytes {
		return nil, fmt.Errorf("subtitle file exceeds %d bytes limit: %d", maxSubtitleFileBytes, st.Size())
	}

	data, err := io.ReadAll(io.LimitReader(f, maxSubtitleFileBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxSubtitleFileBytes {
		return nil, fmt.Errorf("subtitle file exceeds %d bytes limit", maxSubtitleFileBytes)
	}

	return ParseSubtitle(path, string(data)), nil
}

func looksLikeASS(content string) bool {
	normalized := strings.TrimPrefix(content, "\uFEFF")
	trimmed := strings.TrimLeft(normalized, " \t\r\n")
	if len(trimmed) >= len("[script info]") && strings.EqualFold(trimmed[:len("[script info]")], "[script info]") {
		return true
	}
	if strings.Contains(normalized, "-->") {
		return false
	}
	return strings.Contains(normalized, "\nDialogue:") || strings.HasPrefix(trimmed, "Dialogue:")
}

func parseASS(content string) *Track {
	content = strings.TrimPrefix(content, "\uFEFF")
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")

	lines := strings.Split(content, "\n")
	cols := defaultASSCols
	inEvents := true // allow bare Format/Dialogue snippets when no section header precedes them
	sawSection := false
	var cues []Cue

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}

		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			sawSection = true
			inEvents = strings.EqualFold(sec, "Events")
			if inEvents {
				cols = defaultASSCols
			}
			continue
		}

		if sawSection && !inEvents {
			continue
		}

		if len(line) >= 7 && strings.EqualFold(line[:7], "Format:") {
			rawCols := strings.Split(line[7:], ",")
			parsed := make([]string, 0, len(rawCols))
			for _, c := range rawCols {
				parsed = append(parsed, strings.ToLower(strings.TrimSpace(c)))
			}
			if len(parsed) > 0 {
				cols = parsed
			}
			continue
		}

		if len(line) < 9 || !strings.EqualFold(line[:9], "Dialogue:") {
			continue
		}

		startIdx, endIdx, textIdx := -1, -1, -1
		for i, c := range cols {
			switch c {
			case "start":
				startIdx = i
			case "end":
				endIdx = i
			case "text":
				textIdx = i
			}
		}
		if startIdx < 0 || endIdx < 0 || textIdx < 0 {
			continue
		}

		payload := strings.TrimLeft(line[9:], " \t")
		fields := strings.SplitN(payload, ",", len(cols))
		maxIdx := max(startIdx, max(endIdx, textIdx))
		if len(fields) <= maxIdx {
			continue
		}

		start, ok := parseASSTimestamp(strings.TrimSpace(fields[startIdx]))
		if !ok {
			continue
		}
		end, ok := parseASSTimestamp(strings.TrimSpace(fields[endIdx]))
		if !ok || end <= start {
			continue
		}

		text := cleanASSText(fields[textIdx])
		if text == "" {
			continue
		}

		cues = append(cues, Cue{
			Start: start,
			End:   end,
			Text:  text,
		})
	}

	return buildTrack(cues)
}

func parseASSTimestamp(s string) (time.Duration, bool) {
	var fracDur time.Duration
	if dot := strings.LastIndexByte(s, '.'); dot >= 0 {
		frac := s[dot+1:]
		s = s[:dot]
		switch len(frac) {
		case 0:
		case 1:
			v, err := strconv.ParseInt(frac, 10, 64)
			if err != nil || v < 0 {
				return 0, false
			}
			fracDur = time.Duration(v) * 100 * time.Millisecond
		case 2:
			v, err := strconv.ParseInt(frac, 10, 64)
			if err != nil || v < 0 {
				return 0, false
			}
			fracDur = time.Duration(v) * 10 * time.Millisecond
		default:
			if len(frac) > 3 {
				frac = frac[:3]
			}
			v, err := strconv.ParseInt(frac, 10, 64)
			if err != nil || v < 0 {
				return 0, false
			}
			fracDur = time.Duration(v) * time.Millisecond
		}
	}

	segs := strings.Split(s, ":")
	if len(segs) != 3 {
		return 0, false
	}
	h, err := strconv.ParseInt(segs[0], 10, 64)
	if err != nil || h < 0 {
		return 0, false
	}
	m, err := strconv.ParseInt(segs[1], 10, 64)
	if err != nil || m < 0 {
		return 0, false
	}
	sec, err := strconv.ParseInt(segs[2], 10, 64)
	if err != nil || sec < 0 {
		return 0, false
	}

	return time.Duration(h)*time.Hour +
		time.Duration(m)*time.Minute +
		time.Duration(sec)*time.Second +
		fracDur, true
}

func cleanASSText(raw string) string {
	s := assOverrideRe.ReplaceAllString(raw, "")
	s = strings.ReplaceAll(s, `\N`, "\n")
	s = strings.ReplaceAll(s, `\n`, "\n")
	s = strings.ReplaceAll(s, `\h`, " ")
	s = strings.ReplaceAll(s, "\u00a0", " ")

	parts := strings.Split(s, "\n")
	cleaned := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			cleaned = append(cleaned, t)
		}
	}
	return strings.Join(cleaned, "\n")
}

// ParseVTT parses standard WebVTT and gracefully accepts SRT comma timestamps,
// strips HTML/WebVTT formatting tags, unescapes HTML entities, and collapses
// blank lines inside cues.
func ParseVTT(content string) *Track {
	content = strings.TrimPrefix(content, "\uFEFF")
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")

	lines := strings.Split(content, "\n")
	var cues []Cue

	for i := 0; i < len(lines); {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			i++
			continue
		}

		// Skip WebVTT header and metadata blocks.
		if strings.HasPrefix(line, "WEBVTT") ||
			strings.HasPrefix(line, "STYLE") ||
			strings.HasPrefix(line, "REGION") ||
			strings.HasPrefix(line, "NOTE") {
			i++
			for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
				i++
			}
			continue
		}

		// If this line isn't a timestamp line, it may be a cue identifier (or SRT index).
		if !strings.Contains(line, "-->") {
			if i+1 < len(lines) && strings.Contains(lines[i+1], "-->") {
				i++
				line = strings.TrimSpace(lines[i])
			} else {
				i++
				continue
			}
		}

		start, end, ok := parseTimestampRange(line)
		i++
		if !ok {
			for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
				i++
			}
			continue
		}

		var textLines []string
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
			cleaned := cleanCueLine(lines[i])
			if cleaned != "" {
				textLines = append(textLines, cleaned)
			}
			i++
		}

		if len(textLines) == 0 || end <= start {
			continue
		}

		text := strings.Join(textLines, "\n")
		text = blankLinesRe.ReplaceAllString(text, "\n")
		cues = append(cues, Cue{
			Start: start,
			End:   end,
			Text:  strings.TrimSpace(text),
		})
	}

	return buildTrack(cues)
}

func buildTrack(cues []Cue) *Track {
	sort.SliceStable(cues, func(i, j int) bool {
		if cues[i].Start != cues[j].Start {
			return cues[i].Start < cues[j].Start
		}
		return cues[i].End < cues[j].End
	})

	maxEnd := make([]time.Duration, len(cues))
	var running time.Duration
	for i, c := range cues {
		if c.End > running {
			running = c.End
		}
		maxEnd[i] = running
	}

	return &Track{
		Cues:   cues,
		maxEnd: maxEnd,
	}
}

// CueAt returns the text of all cues active at pos (Start <= pos < End),
// joined with '\n', or "" if none are active.
func (t *Track) CueAt(pos time.Duration) string {
	if t == nil || len(t.Cues) == 0 {
		return ""
	}

	// Binary search for the first cue with Start > pos.
	idx := sort.Search(len(t.Cues), func(i int) bool {
		return t.Cues[i].Start > pos
	}) - 1
	if idx < 0 {
		return ""
	}

	usePrefixMax := len(t.maxEnd) == len(t.Cues)
	var matches []string
	for i := idx; i >= 0; i-- {
		if usePrefixMax && t.maxEnd[i] <= pos {
			break
		}
		c := t.Cues[i]
		if pos >= c.Start && pos < c.End {
			matches = append(matches, c.Text)
		}
	}
	if len(matches) == 0 {
		return ""
	}
	if len(matches) == 1 {
		return matches[0]
	}

	// Reverse so overlapping cues appear in original chronological order.
	for i, j := 0, len(matches)-1; i < j; i, j = i+1, j-1 {
		matches[i], matches[j] = matches[j], matches[i]
	}
	return strings.Join(matches, "\n")
}

func parseTimestampRange(line string) (time.Duration, time.Duration, bool) {
	parts := strings.SplitN(line, "-->", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	startStr := strings.TrimSpace(parts[0])
	// Discard trailing WebVTT cue settings after the end timestamp.
	endFields := strings.Fields(parts[1])
	if len(endFields) == 0 {
		return 0, 0, false
	}
	endStr := endFields[0]

	start, ok := parseTimestamp(startStr)
	if !ok {
		return 0, 0, false
	}
	end, ok := parseTimestamp(endStr)
	if !ok {
		return 0, 0, false
	}
	return start, end, true
}

func parseTimestamp(s string) (time.Duration, bool) {
	s = strings.ReplaceAll(s, ",", ".")
	var ms int64
	if dot := strings.LastIndexByte(s, '.'); dot >= 0 {
		frac := s[dot+1:]
		s = s[:dot]
		if len(frac) > 3 {
			frac = frac[:3]
		}
		for len(frac) < 3 {
			frac += "0"
		}
		v, err := strconv.ParseInt(frac, 10, 64)
		if err != nil || v < 0 {
			return 0, false
		}
		ms = v
	}

	segs := strings.Split(s, ":")
	var h, m, sec int64
	var err error
	switch len(segs) {
	case 2:
		m, err = strconv.ParseInt(segs[0], 10, 64)
		if err != nil || m < 0 {
			return 0, false
		}
		sec, err = strconv.ParseInt(segs[1], 10, 64)
		if err != nil || sec < 0 {
			return 0, false
		}
	case 3:
		h, err = strconv.ParseInt(segs[0], 10, 64)
		if err != nil || h < 0 {
			return 0, false
		}
		m, err = strconv.ParseInt(segs[1], 10, 64)
		if err != nil || m < 0 {
			return 0, false
		}
		sec, err = strconv.ParseInt(segs[2], 10, 64)
		if err != nil || sec < 0 {
			return 0, false
		}
	default:
		return 0, false
	}

	return time.Duration(h)*time.Hour +
		time.Duration(m)*time.Minute +
		time.Duration(sec)*time.Second +
		time.Duration(ms)*time.Millisecond, true
}

func cleanCueLine(line string) string {
	noTags := htmlTagRe.ReplaceAllString(line, "")
	unescaped := html.UnescapeString(noTags)
	// Replace non-breaking spaces with regular spaces before trimming.
	unescaped = strings.ReplaceAll(unescaped, "\u00a0", " ")
	return strings.TrimSpace(unescaped)
}
