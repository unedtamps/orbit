package release

import "testing"

func TestParse(t *testing.T) {
	tests := []struct {
		name           string
		raw            string
		wantTitle      string
		wantYear       int
		wantIsTV       bool
		wantIsExtra    bool
		wantResolution string
	}{
		{
			name:           "standard dot movie",
			raw:            "Dune.Part.Two.2024.1080p.BluRay.x264-GROUP",
			wantTitle:      "Dune Part Two",
			wantYear:       2024,
			wantResolution: "1080p",
		},
		{
			name:           "parenthesized year and yify style",
			raw:            "Inception (2010) 1080p BrRip x264 - 1.85GB - YIFY",
			wantTitle:      "Inception",
			wantYear:       2010,
			wantResolution: "1080p",
		},
		{
			name:           "title is a year itself",
			raw:            "1917.2019.1080p.BluRay.x264",
			wantTitle:      "1917",
			wantYear:       2019,
			wantResolution: "1080p",
		},
		{
			name:           "title starts with a year",
			raw:            "2001.A.Space.Odyssey.1968.2160p.UHD.BluRay",
			wantTitle:      "2001 A Space Odyssey",
			wantYear:       1968,
			wantResolution: "2160p",
		},
		{
			name:           "title ends with a future year",
			raw:            "Blade.Runner.2049.2017.1080p.BluRay.x265",
			wantTitle:      "Blade Runner 2049",
			wantYear:       2017,
			wantResolution: "1080p",
		},
		{
			name:           "missing year stops at resolution",
			raw:            "The Dark Knight 1080p",
			wantTitle:      "The Dark Knight",
			wantYear:       0,
			wantResolution: "1080p",
		},
		{
			name:           "se7en does not trigger tv false positive",
			raw:            "Se7en 1995 1080p BluRay",
			wantTitle:      "Se7en",
			wantYear:       1995,
			wantIsTV:       false,
			wantResolution: "1080p",
		},
		{
			name:           "tv episode SxxExx",
			raw:            "From 2022 S01E01 1080p CATCHPLAY",
			wantTitle:      "From",
			wantYear:       2022,
			wantIsTV:       true,
			wantResolution: "1080p",
		},
		{
			name:           "tv episode 1x01",
			raw:            "The Dark Knight 2008 1x01 720p",
			wantTitle:      "The Dark Knight",
			wantYear:       2008,
			wantIsTV:       true,
			wantResolution: "720p",
		},
		{
			name:           "tv season pack",
			raw:            "Severance.S02.1080p.WEB-DL",
			wantTitle:      "Severance",
			wantIsTV:       true,
			wantResolution: "1080p",
		},
		{
			name:        "soundtrack extra",
			raw:         "Dune.2021.OST.FLAC",
			wantTitle:   "Dune",
			wantYear:    2021,
			wantIsExtra: true,
		},
		{
			name:           "leading bracket group tag stripped",
			raw:            "[YTS.MX] Inception 2010 1080p",
			wantTitle:      "Inception",
			wantYear:       2010,
			wantResolution: "1080p",
		},
		{
			name:      "remux without resolution",
			raw:       "THE.DARK.KNIGHT.2008.REMUX",
			wantTitle: "THE DARK KNIGHT",
			wantYear:  2008,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Parse(tc.raw)
			if got.Title != tc.wantTitle {
				t.Errorf("Title = %q, want %q", got.Title, tc.wantTitle)
			}
			if got.Year != tc.wantYear {
				t.Errorf("Year = %d, want %d", got.Year, tc.wantYear)
			}
			if got.IsTV != tc.wantIsTV {
				t.Errorf("IsTV = %v, want %v", got.IsTV, tc.wantIsTV)
			}
			if got.IsExtra != tc.wantIsExtra {
				t.Errorf("IsExtra = %v, want %v", got.IsExtra, tc.wantIsExtra)
			}
			if got.Resolution != tc.wantResolution {
				t.Errorf("Resolution = %q, want %q", got.Resolution, tc.wantResolution)
			}
		})
	}
}
