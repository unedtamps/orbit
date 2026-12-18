// Package release parses raw torrent release names into structured metadata
// (title, year, resolution, TV/extra flags) for deterministic matching.
package release

import (
	"regexp"
	"strconv"
	"strings"
)

// Info holds structured fields extracted from a torrent release title.
type Info struct {
	Title      string
	Year       int
	IsTV       bool
	IsExtra    bool
	Resolution string
}

var (
	leadingBracketRe = regexp.MustCompile(`^\s*(?:\[[^\]]*\]\s*)+`)
	resolutionRe     = regexp.MustCompile(`(?i)\b(2160p|1080p|720p|480p|4k)\b`)
	tvRe             = regexp.MustCompile(`(?i)\b(?:s0*\d{1,2}(?:[.\- ]?e0*\d{1,2})+|s0*\d{1,2}\b|0*\d{1,2}x0*\d{1,2}|season[ .\-]?0*\d{1,2}|complete[ .\-]?series)\b`)
	extraRe          = regexp.MustCompile(`(?i)\b(?:soundtrack|ost|trailer|sample|featurette|making[ .\-]?of)\b`)
	yearTokenRe      = regexp.MustCompile(`\b((?:19|20)\d{2})\b`)
	metaBoundaryRe   = regexp.MustCompile(`(?i)\b(?:2160p|1080p|720p|480p|4k|uhd|bluray|blu-ray|bdrip|brrip|web-dl|webdl|webrip|web|hdrip|dvdrip|hdtv|remux|cam|hdcam|hdts|telesync|x264|x265|h264|h265|hevc|av1|xvid|aac|ac3|ddp|dts|atmos|flac|10bit|hdr|hdr10|dv|yify|yts|rarbg|proper|repack|extended|unrated|imax|ost|soundtrack|trailer|sample)\b`)
)

// Parse extracts structured release metadata from a raw torrent title.
func Parse(raw string) Info {
	cleaned := leadingBracketRe.ReplaceAllString(strings.TrimSpace(raw), "")
	// Replace dots and underscores with spaces so tokens have clean word boundaries.
	spaced := strings.NewReplacer(".", " ", "_", " ").Replace(cleaned)

	var info Info

	if m := resolutionRe.FindStringSubmatch(spaced); len(m) > 1 {
		info.Resolution = strings.ToLower(m[1])
	}

	tvLoc := tvRe.FindStringIndex(spaced)
	if tvLoc != nil {
		info.IsTV = true
	}

	extraLoc := extraRe.FindStringIndex(spaced)
	if extraLoc != nil {
		info.IsExtra = true
	}

	// Earliest non-year boundary (resolution, source, codec, TV marker, etc.).
	metaBoundary := len(spaced)
	if loc := metaBoundaryRe.FindStringIndex(spaced); loc != nil && loc[0] < metaBoundary {
		metaBoundary = loc[0]
	}
	if tvLoc != nil && tvLoc[0] < metaBoundary {
		metaBoundary = tvLoc[0]
	}

	// Find candidate years at or before the metadata boundary.
	// Pick the last year whose start index > 0 so titles starting with a year
	// (e.g. "1917 2019 1080p", "2001 A Space Odyssey 1968", "Blade Runner 2049 2017")
	// keep the title intact and extract the true release year.
	yearMatches := yearTokenRe.FindAllStringSubmatchIndex(spaced[:metaBoundary], -1)
	titleEnd := metaBoundary
	for i := len(yearMatches) - 1; i >= 0; i-- {
		start, end := yearMatches[i][2], yearMatches[i][3]
		if start == 0 {
			continue
		}
		if y, err := strconv.Atoi(spaced[start:end]); err == nil {
			info.Year = y
			titleEnd = start
			break
		}
	}

	titlePart := spaced[:titleEnd]
	titlePart = strings.TrimRight(titlePart, " \t-([:/|")
	info.Title = strings.Join(strings.Fields(titlePart), " ")
	return info
}
