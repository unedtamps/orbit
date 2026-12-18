// Package torrent decodes bencoded .torrent files in pure Go to inspect
// multi-file season packs and produce BEP 53 (&so=<file_index>) per-episode
// magnet links. Single-file complete packs cannot be unpacked and return nil.
package torrent

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/unedtamps/orbit/internal/release"
)

// UnpackedEpisode represents a single episode video file inside a multi-file .torrent pack.
type UnpackedEpisode struct {
	Season    int
	Episode   int
	FileIndex int
	FileName  string
	Size      uint64
	InfoHash  string
	MagnetURI string
}

var (
	videoExts = map[string]bool{
		".mkv": true, ".mp4": true, ".avi": true,
		".mov": true, ".m4v": true, ".webm": true, ".ts": true,
	}
	bareEpRe = regexp.MustCompile(`(?i)(?:\b(?:ep(?:isode)?|e)[.\- ]?0*(\d{1,3})\b|^0*(\d{1,3})\s*[-._ ])`)
)

// UnpackEpisodes parses a bencoded .torrent payload. If it is a multi-file
// torrent containing episode video files, it returns each matched episode with
// its 0-based file index and a BEP 53 magnet link (&so=<file_index>).
// If the torrent is a single-file release, it returns nil, nil.
func UnpackEpisodes(raw []byte, defaultSeason int) ([]UnpackedEpisode, error) {
	if len(raw) == 0 || raw[0] != 'd' {
		return nil, fmt.Errorf("invalid torrent: expected bencoded dict")
	}

	p := &parser{data: raw}
	root, infoRaw, err := p.parseRootDict()
	if err != nil {
		return nil, err
	}
	if len(infoRaw) == 0 {
		return nil, fmt.Errorf("invalid torrent: missing info dictionary")
	}

	info, ok := root["info"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("invalid torrent: info is not a dict")
	}

	rawFiles, ok := info["files"].([]any)
	if !ok || len(rawFiles) == 0 {
		// Single-file torrent (e.g. merged complete pack) — cannot unpack.
		return nil, nil
	}

	sum := sha1.Sum(infoRaw)
	infoHash := hex.EncodeToString(sum[:])
	trackers := extractTrackers(root)

	var unpacked []UnpackedEpisode
	for idx, entry := range rawFiles {
		fm, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		length, _ := fm["length"].(int64)
		pathElems, _ := fm["path"].([]any)
		parts := make([]string, 0, len(pathElems))
		for _, pe := range pathElems {
			if s, ok := pe.(string); ok {
				parts = append(parts, s)
			}
		}
		if len(parts) == 0 {
			continue
		}
		fullPath := strings.Join(parts, "/")
		baseName := parts[len(parts)-1]

		if !isVideoEpisodeFile(fullPath, baseName) {
			continue
		}

		season, ep, ok := detectFileSeasonEpisode(fullPath, baseName, defaultSeason)
		if !ok {
			continue
		}

		var size uint64
		if length > 0 {
			size = uint64(length)
		}

		unpacked = append(unpacked, UnpackedEpisode{
			Season:    season,
			Episode:   ep,
			FileIndex: idx,
			FileName:  baseName,
			Size:      size,
			InfoHash:  infoHash,
			MagnetURI: buildBEP53Magnet(infoHash, baseName, idx, trackers),
		})
	}

	return unpacked, nil
}

func isVideoEpisodeFile(fullPath, baseName string) bool {
	ext := strings.ToLower(filepath.Ext(baseName))
	if !videoExts[ext] {
		return false
	}
	lowerPath := strings.ToLower(fullPath)
	if strings.Contains(lowerPath, "sample") || strings.Contains(lowerPath, "trailer") || strings.Contains(lowerPath, "extra") || strings.Contains(lowerPath, "featurette") {
		return false
	}
	return true
}

func detectFileSeasonEpisode(fullPath, baseName string, defaultSeason int) (season, ep int, ok bool) {
	if tv := release.ParseTV(baseName); tv.Scope == release.TVScopeEpisode {
		return tv.SeasonStart, tv.EpStart, true
	}
	if tv := release.ParseTV(fullPath); tv.Scope == release.TVScopeEpisode {
		return tv.SeasonStart, tv.EpStart, true
	}
	if defaultSeason > 0 {
		noExt := strings.TrimSuffix(baseName, filepath.Ext(baseName))
		if m := bareEpRe.FindStringSubmatch(noExt); m != nil {
			epStr := m[1]
			if epStr == "" {
				epStr = m[2]
			}
			if n, err := strconv.Atoi(epStr); err == nil && n > 0 && n <= 200 {
				return defaultSeason, n, true
			}
		}
	}
	return 0, 0, false
}

func buildBEP53Magnet(infoHash, displayName string, fileIdx int, trackers []string) string {
	var b strings.Builder
	b.WriteString("magnet:?xt=urn:btih:")
	b.WriteString(infoHash)
	if displayName != "" {
		b.WriteString("&dn=")
		b.WriteString(url.QueryEscape(displayName))
	}
	b.WriteString("&so=")
	b.WriteString(strconv.Itoa(fileIdx))
	for i, tr := range trackers {
		if i >= 5 {
			break
		}
		b.WriteString("&tr=")
		b.WriteString(url.QueryEscape(tr))
	}
	return b.String()
}

func extractTrackers(root map[string]any) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	if a, ok := root["announce"].(string); ok {
		add(a)
	}
	if list, ok := root["announce-list"].([]any); ok {
		for _, tier := range list {
			if tierList, ok := tier.([]any); ok {
				for _, item := range tierList {
					if s, ok := item.(string); ok {
						add(s)
					}
				}
			}
		}
	}
	return out
}

// Minimal pure-Go bencode parser that also captures raw byte spans of the "info" dict.
type parser struct {
	data []byte
	pos  int
}

func (p *parser) parseRootDict() (map[string]any, []byte, error) {
	if p.pos >= len(p.data) || p.data[p.pos] != 'd' {
		return nil, nil, fmt.Errorf("expected 'd' at %d", p.pos)
	}
	p.pos++
	m := make(map[string]any)
	var infoRaw []byte
	for p.pos < len(p.data) && p.data[p.pos] != 'e' {
		k, err := p.parseString()
		if err != nil {
			return nil, nil, err
		}
		valStart := p.pos
		v, err := p.parseValue()
		if err != nil {
			return nil, nil, err
		}
		if k == "info" {
			infoRaw = p.data[valStart:p.pos]
		}
		m[k] = v
	}
	if p.pos >= len(p.data) {
		return nil, nil, fmt.Errorf("unterminated dict")
	}
	p.pos++
	return m, infoRaw, nil
}

func (p *parser) parseValue() (any, error) {
	if p.pos >= len(p.data) {
		return nil, fmt.Errorf("unexpected EOF")
	}
	switch p.data[p.pos] {
	case 'i':
		return p.parseInt()
	case 'l':
		return p.parseList()
	case 'd':
		return p.parseDict()
	default:
		return p.parseString()
	}
}

func (p *parser) parseInt() (int64, error) {
	p.pos++ // skip 'i'
	start := p.pos
	for p.pos < len(p.data) && p.data[p.pos] != 'e' {
		p.pos++
	}
	if p.pos >= len(p.data) {
		return 0, fmt.Errorf("unterminated int")
	}
	n, err := strconv.ParseInt(string(p.data[start:p.pos]), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid int: %w", err)
	}
	p.pos++ // skip 'e'
	return n, nil
}

func (p *parser) parseString() (string, error) {
	start := p.pos
	for p.pos < len(p.data) && p.data[p.pos] != ':' {
		p.pos++
	}
	if p.pos >= len(p.data) {
		return "", fmt.Errorf("unterminated string length")
	}
	n, err := strconv.Atoi(string(p.data[start:p.pos]))
	if err != nil || n < 0 {
		return "", fmt.Errorf("invalid string length")
	}
	p.pos++ // skip ':'
	if p.pos+n > len(p.data) {
		return "", fmt.Errorf("string exceeds payload bounds")
	}
	s := string(p.data[p.pos : p.pos+n])
	p.pos += n
	return s, nil
}

func (p *parser) parseList() ([]any, error) {
	p.pos++ // skip 'l'
	var list []any
	for p.pos < len(p.data) && p.data[p.pos] != 'e' {
		v, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	if p.pos >= len(p.data) {
		return nil, fmt.Errorf("unterminated list")
	}
	p.pos++ // skip 'e'
	return list, nil
}

func (p *parser) parseDict() (map[string]any, error) {
	p.pos++ // skip 'd'
	m := make(map[string]any)
	for p.pos < len(p.data) && p.data[p.pos] != 'e' {
		k, err := p.parseString()
		if err != nil {
			return nil, err
		}
		v, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		m[k] = v
	}
	if p.pos >= len(p.data) {
		return nil, fmt.Errorf("unterminated dict")
	}
	p.pos++ // skip 'e'
	return m, nil
}
