package release

import (
	"regexp"
	"strings"
)

const (
	Quality4K    = "4K"
	Quality1080p = "1080p"
	Quality720p  = "720p"
	QualityHD    = "HD"
	QualitySD    = "SD"
	QualityOther = "Other"
)

var (
	q4kRe    = regexp.MustCompile(`(?i)\b(?:2160p|4k|uhd)\b`)
	q1080Re  = regexp.MustCompile(`(?i)\b(?:1080p|1080i|fhd)\b`)
	q720Re   = regexp.MustCompile(`(?i)\b720p\b`)
	qSDRe    = regexp.MustCompile(`(?i)\b(?:480p|576p|360p|dvdrip|cam|hdcam|hdts|telesync|ts)\b`)
)

// ClassifyQuality returns a normalized video quality bucket ("4K", "1080p",
// "720p", "HD", "SD", or "Other") by checking the release title first and
// falling back to standard Newznab/Torznab category IDs.
func ClassifyQuality(title string, categories []uint) string {
	spaced := strings.NewReplacer(".", " ", "_", " ").Replace(title)

	switch {
	case q4kRe.MatchString(spaced):
		return Quality4K
	case q1080Re.MatchString(spaced):
		return Quality1080p
	case q720Re.MatchString(spaced):
		return Quality720p
	case qSDRe.MatchString(spaced):
		return QualitySD
	}

	// Fallback to Newznab/Torznab quality categories when title omits resolution.
	hasHD := false
	hasSD := false
	for _, cat := range categories {
		switch cat {
		case 2045, 5045: // Movies/UHD, TV/UHD
			return Quality4K
		case 2040, 5040: // Movies/HD, TV/HD
			hasHD = true
		case 2030, 5030: // Movies/SD, TV/SD
			hasSD = true
		}
	}
	if hasHD {
		return QualityHD
	}
	if hasSD {
		return QualitySD
	}
	return QualityOther
}
