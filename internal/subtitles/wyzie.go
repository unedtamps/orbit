package subtitles

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Query describes a subtitle lookup by TMDB ID (movie or TV episode).
type Query struct {
	TMDBID    int
	Season    int
	Episode   int
	Languages string // optional comma-separated ISO-639-1 codes, e.g. "en,id"
}

// Track represents a normalized subtitle track returned by Wyzie Subs.
type Track struct {
	ID                string `json:"id"`
	URL               string `json:"url"`
	Format            string `json:"format"`
	Display           string `json:"display"`
	Language          string `json:"language"`
	Label             string `json:"label"`
	FileName          string `json:"fileName"`
	Source            string `json:"source"`
	IsHearingImpaired bool   `json:"isHearingImpaired"`
}

// Client talks to a Wyzie Subs API instance (default https://sub.wyzie.io).
type Client struct {
	baseURL    string
	allowedHost string
	apiKey     string
	httpClient *http.Client
}

// NewClient constructs a Wyzie Subs client.
func NewClient(baseURL, apiKey string) *Client {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://sub.wyzie.io"
	}
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	host := ""
	if u, err := url.Parse(baseURL); err == nil {
		host = strings.ToLower(u.Host)
	}
	return &Client{
		baseURL:     baseURL,
		allowedHost: host,
		apiKey:      strings.TrimSpace(apiKey),
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
		},
	}
}

// Enabled reports whether an API key is configured.
func (c *Client) Enabled() bool {
	return c != nil && c.apiKey != "" && c.baseURL != ""
}

// Search queries Wyzie Subs for WebVTT tracks matching the given TMDB movie or TV episode.
func (c *Client) Search(ctx context.Context, q Query) ([]Track, error) {
	if !c.Enabled() {
		return nil, fmt.Errorf("wyzie subtitles API key is not configured")
	}
	if q.TMDBID <= 0 {
		return nil, fmt.Errorf("valid tmdb id is required")
	}

	params := url.Values{}
	params.Set("id", strconv.Itoa(q.TMDBID))
	params.Set("key", c.apiKey)
	if q.Season > 0 && q.Episode > 0 {
		params.Set("season", strconv.Itoa(q.Season))
		params.Set("episode", strconv.Itoa(q.Episode))
	}
	if strings.TrimSpace(q.Languages) != "" {
		params.Set("language", strings.TrimSpace(q.Languages))
	}

	endpoint := c.baseURL + "/search?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Orbit/1.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return []Track{}, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("wyzie search returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var raw []Track
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode wyzie response: %w", err)
	}
	return normalizeTracks(raw), nil
}

// FetchVTT downloads and normalizes a WebVTT subtitle from Wyzie, rejecting any foreign host.
func (c *Client) FetchVTT(ctx context.Context, rawURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("invalid subtitle url")
	}
	if c.allowedHost != "" && strings.ToLower(u.Host) != c.allowedHost {
		return "", fmt.Errorf("subtitle host %q is not allowed", u.Host)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Orbit/1.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("subtitle download returned %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return "", err
	}
	return NormalizeVTT(string(data)), nil
}

// normalizeTracks sorts popular languages first (English, Indonesian, then alphabetical),
// prefers non-HI tracks first, caps duplicates to 3 per language, and builds crisp labels.
func normalizeTracks(raw []Track) []Track {
	valid := make([]Track, 0, len(raw))
	seenURL := make(map[string]bool, len(raw))
	for _, t := range raw {
		if strings.TrimSpace(t.URL) == "" {
			continue
		}
		if seenURL[t.URL] {
			continue
		}
		seenURL[t.URL] = true
		t.Language = strings.ToLower(strings.TrimSpace(t.Language))
		if strings.TrimSpace(t.Display) == "" {
			t.Display = strings.ToUpper(t.Language)
		}
		valid = append(valid, t)
	}

	langRank := func(code string) int {
		switch code {
		case "en":
			return 0
		case "id":
			return 1
		default:
			return 2
		}
	}

	releaseScore := func(t Track) int {
		score := 0
		if strings.EqualFold(t.Source, "xray") {
			score -= 10
		}
		fn := strings.ToLower(t.FileName)
		if strings.Contains(fn, "bluray") || strings.Contains(fn, "brrip") || strings.Contains(fn, "web-dl") || strings.Contains(fn, "webrip") {
			score += 5
		}
		if strings.Contains(fn, "cam") || strings.Contains(fn, ".ts.") || strings.Contains(fn, "hdts") {
			score -= 8
		}
		return score
	}

	sort.SliceStable(valid, func(i, j int) bool {
		ri, rj := langRank(valid[i].Language), langRank(valid[j].Language)
		if ri != rj {
			return ri < rj
		}
		if valid[i].Display != valid[j].Display {
			return valid[i].Display < valid[j].Display
		}
		if valid[i].IsHearingImpaired != valid[j].IsHearingImpaired {
			return !valid[i].IsHearingImpaired
		}
		si, sj := releaseScore(valid[i]), releaseScore(valid[j])
		if si != sj {
			return si > sj
		}
		return valid[i].FileName < valid[j].FileName
	})

	const maxPerLang = 3
	langCounts := make(map[string]int)
	out := make([]Track, 0, len(valid))
	for _, t := range valid {
		key := t.Language
		if key == "" {
			key = strings.ToLower(t.Display)
		}
		if langCounts[key] >= maxPerLang {
			continue
		}
		langCounts[key]++
		n := langCounts[key]

		label := t.Display
		if t.IsHearingImpaired {
			label += " (HI)"
		}
		if n > 1 {
			label += fmt.Sprintf(" #%d", n)
		}
		t.Label = label
		out = append(out, t)
	}
	return out
}

var srtTimeRe = regexp.MustCompile(`(\d{2}:\d{2}:\d{2}),(\d{3})`)

// NormalizeVTT ensures valid UTF-8 WebVTT output (stripping UTF-8 BOM and converting SRT timestamps if needed).
func NormalizeVTT(raw string) string {
	s := strings.TrimPrefix(raw, "\uFEFF")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "WEBVTT") {
		s = srtTimeRe.ReplaceAllString(s, "$1.$2")
		s = "WEBVTT\n\n" + s
	}
	return s + "\n"
}

var cueTimeLineRe = regexp.MustCompile(`^((?:\d{2}:)?\d{2}:\d{2}\.\d{3})\s*-->\s*((?:\d{2}:)?\d{2}:\d{2}\.\d{3})(.*)$`)

// ShiftVTT subtracts offsetSeconds from every WebVTT cue timestamp (dropping cues that end before 0),
// keeping subtitles synchronized when FFmpeg seeks a remuxed stream to ?t=<offsetSeconds>.
func ShiftVTT(vtt string, offsetSeconds float64) string {
	vtt = NormalizeVTT(vtt)
	if offsetSeconds <= 0 {
		return vtt
	}

	blocks := strings.Split(vtt, "\n\n")
	var out []string
	out = append(out, "WEBVTT")

	for i, blk := range blocks {
		trimmed := strings.TrimSpace(blk)
		if trimmed == "" || (i == 0 && strings.HasPrefix(trimmed, "WEBVTT")) {
			continue
		}
		lines := strings.Split(trimmed, "\n")
		timeIdx := -1
		var m []string
		for idx, line := range lines {
			if match := cueTimeLineRe.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
				timeIdx = idx
				m = match
				break
			}
		}
		if timeIdx == -1 {
			// Keep STYLE / NOTE blocks if present
			if strings.HasPrefix(trimmed, "STYLE") {
				out = append(out, trimmed)
			}
			continue
		}

		startSec := parseVTTTimestamp(m[1]) - offsetSeconds
		endSec := parseVTTTimestamp(m[2]) - offsetSeconds
		if endSec <= 0 {
			continue
		}
		if startSec < 0 {
			startSec = 0
		}

		newLines := make([]string, 0, len(lines)-timeIdx)
		newLines = append(newLines, fmt.Sprintf("%s --> %s%s", formatVTTTimestamp(startSec), formatVTTTimestamp(endSec), m[3]))
		newLines = append(newLines, lines[timeIdx+1:]...)
		out = append(out, strings.Join(newLines, "\n"))
	}

	return strings.Join(out, "\n\n") + "\n"
}

func parseVTTTimestamp(ts string) float64 {
	parts := strings.Split(ts, ":")
	var h, m int
	var s float64
	if len(parts) == 3 {
		h, _ = strconv.Atoi(parts[0])
		m, _ = strconv.Atoi(parts[1])
		s, _ = strconv.ParseFloat(parts[2], 64)
	} else if len(parts) == 2 {
		m, _ = strconv.Atoi(parts[0])
		s, _ = strconv.ParseFloat(parts[1], 64)
	}
	return float64(h*3600+m*60) + s
}

func formatVTTTimestamp(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	totalMS := int64(sec*1000 + 0.5)
	ms := totalMS % 1000
	totalSec := totalMS / 1000
	s := totalSec % 60
	totalMin := totalSec / 60
	m := totalMin % 60
	h := totalMin / 60
	return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, ms)
}

// VTTToSRT converts a WebVTT subtitle string into standard SubRip (.srt) format
// for maximum compatibility with desktop/TV players (VLC, MPV, Kodi, Infuse, etc.).
func VTTToSRT(vtt string) string {
	vtt = NormalizeVTT(vtt)
	blocks := strings.Split(vtt, "\n\n")
	var out []string
	cueNum := 0

	for i, blk := range blocks {
		trimmed := strings.TrimSpace(blk)
		if trimmed == "" || (i == 0 && strings.HasPrefix(trimmed, "WEBVTT")) {
			continue
		}
		lines := strings.Split(trimmed, "\n")
		timeIdx := -1
		var m []string
		for idx, line := range lines {
			if match := cueTimeLineRe.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
				timeIdx = idx
				m = match
				break
			}
		}
		if timeIdx == -1 {
			continue
		}
		cueNum++
		start := toSRTTimestamp(m[1])
		end := toSRTTimestamp(m[2])
		body := lines[timeIdx+1:]
		entry := make([]string, 0, len(body)+2)
		entry = append(entry, strconv.Itoa(cueNum), start+" --> "+end)
		entry = append(entry, body...)
		out = append(out, strings.Join(entry, "\n"))
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n\n") + "\n"
}

func toSRTTimestamp(ts string) string {
	if strings.Count(ts, ":") == 1 {
		ts = "00:" + ts
	}
	return strings.Replace(ts, ".", ",", 1)
}
