package release

import "testing"

func TestClassifyQuality(t *testing.T) {
	tests := []struct {
		name       string
		title      string
		categories []uint
		want       string
	}{
		{
			name:  "2160p in title",
			title: "Inception.2010.2160p.UHD.BluRay.x265",
			want:  Quality4K,
		},
		{
			name:  "4K in title",
			title: "Dune Part Two 2024 4K HDR10",
			want:  Quality4K,
		},
		{
			name:  "UHD without 2160p in title",
			title: "Interstellar.2014.UHD.REMUX",
			want:  Quality4K,
		},
		{
			name:  "1080p in title",
			title: "Inception (2010) 1080p BrRip x264 - YIFY",
			want:  Quality1080p,
		},
		{
			name:  "1080i in title",
			title: "Concert.2020.1080i.HDTV",
			want:  Quality1080p,
		},
		{
			name:  "FHD in title",
			title: "Movie.2023.FHD.WEB-DL",
			want:  Quality1080p,
		},
		{
			name:       "720p in title overrides HD category",
			title:      "The.Matrix.1999.720p.BluRay",
			categories: []uint{2000, 2040},
			want:       Quality720p,
		},
		{
			name:  "480p in title",
			title: "Old.Movie.1995.480p.WEB-DL",
			want:  QualitySD,
		},
		{
			name:  "DVDRip in title",
			title: "Classic.1994.DVDRip.XviD",
			want:  QualitySD,
		},
		{
			name:  "HDCAM in title",
			title: "New.Movie.2025.HDCAM.x264",
			want:  QualitySD,
		},
		{
			name:       "category fallback UHD 2045",
			title:      "Inception 2010 REMUX",
			categories: []uint{2000, 2045},
			want:       Quality4K,
		},
		{
			name:       "category fallback TV UHD 5045",
			title:      "Severance S01E01",
			categories: []uint{5000, 5045},
			want:       Quality4K,
		},
		{
			name:       "category fallback HD 2040",
			title:      "Inception 2010 BluRay",
			categories: []uint{2000, 2040},
			want:       QualityHD,
		},
		{
			name:       "category fallback SD 2030",
			title:      "Inception 2010",
			categories: []uint{2000, 2030},
			want:       QualitySD,
		},
		{
			name:       "no resolution and generic category",
			title:      "Inception 2010",
			categories: []uint{2000, 8000},
			want:       QualityOther,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyQuality(tc.title, tc.categories); got != tc.want {
				t.Errorf("ClassifyQuality(%q, %v) = %q, want %q", tc.title, tc.categories, got, tc.want)
			}
		})
	}
}
