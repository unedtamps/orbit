package filter

import (
	"testing"

	jackett "github.com/webtor-io/go-jackett"
)

func result(title string) jackett.Result {
	return jackett.Result{Title: title}
}

func titles(results []jackett.Result) []string {
	ts := make([]string, 0, len(results))
	for _, r := range results {
		ts = append(ts, r.Title)
	}
	return ts
}

func eq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSlugify(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"The Dark Knight", "the-dark-knight"},
		{"Avengers: Endgame (2019)", "avengers-endgame-2019"},
		{"Straße", "strasse"},
		{"München 2008", "munchen-2008"},
		{"Show   Name__S01", "show-name-s01"},
		{"  --trim--  ", "trim"},
	}
	for _, c := range cases {
		if got := Slugify(c.in); got != c.want {
			t.Errorf("Slugify(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestTokenize(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"The Dark Knight", []string{"dark", "knight"}},
		{"It", nil},
		{"Avengers: Endgame (2019)", []string{"avengers", "endgame", "2019"}},
		{"Harry Potter and the Deathly Hallows", []string{"harry", "potter", "deathly", "hallows"}},
	}
	for _, c := range cases {
		got := Tokenize(c.in)
		if !eq(got, c.want) {
			t.Errorf("Tokenize(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestFilterMovieResults(t *testing.T) {
	results := []jackett.Result{
		result("The Dark Knight 2008 1080p BluRay"),
		result("The Dark Knight 1080p"),
		result("The Dark Knight Rises 2012 1080p"),
		result("Batman Begins 2005 720p"),
		result("THE.DARK.KNIGHT.2008.REMUX"),
	}

	cases := []struct {
		name  string
		title string
		year  string
		want  []string
	}{
		{
			name:  "strict year keeps matches, drops missing/wrong year and unrelated",
			title: "The Dark Knight",
			year:  "2008",
			want:  []string{"The Dark Knight 2008 1080p BluRay", "THE.DARK.KNIGHT.2008.REMUX"},
		},
		{
			name:  "no year only token filter",
			title: "The Dark Knight",
			year:  "",
			want: []string{
				"The Dark Knight 2008 1080p BluRay",
				"The Dark Knight 1080p",
				"The Dark Knight Rises 2012 1080p",
				"THE.DARK.KNIGHT.2008.REMUX",
			},
		},
	}
	for _, c := range cases {
		got := titles(FilterMovieResults(results, c.title, c.year))
		if !eq(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestFilterMovieResultsNoTokens(t *testing.T) {
	results := []jackett.Result{
		result("It 2017 1080p"),
		result("It Chapter Two 2019 1080p"),
	}
	got := titles(FilterMovieResults(results, "It", "2017"))
	want := []string{"It 2017 1080p"}
	if !eq(got, want) {
		t.Errorf("year check should apply even without tokens, got %v", got)
	}
}

func TestFilterMovieResultsSingleWordName(t *testing.T) {
	results := []jackett.Result{
		result("From 2022 1080p BluRay"),
		result("From Overshadowed to Overpowered 2022 1080p"),
		result("From 2017 1080p"),
		result("From 2022 S01E01 1080p CATCHPLAY"),
		result("From.2022.720p.WEB"),
	}
	got := titles(FilterMovieResults(results, "From", "2022"))
	want := []string{"From 2022 1080p BluRay", "From.2022.720p.WEB"}
	if !eq(got, want) {
		t.Errorf("single-word movie name: got %v, want %v", got, want)
	}
}

func TestFilterMovieResultsTVLeak(t *testing.T) {
	results := []jackett.Result{
		result("The Dark Knight 2008 1080p BluRay"),
		result("The Dark Knight 2008 S01E01 1080p"),
		result("The Dark Knight 2008 1x01 720p"),
	}
	got := titles(FilterMovieResults(results, "The Dark Knight", "2008"))
	want := []string{"The Dark Knight 2008 1080p BluRay"}
	if !eq(got, want) {
		t.Errorf("TV-marked titles should be dropped, got %v", got)
	}
}

func TestFilterMovieResultsNoTVFalsePositive(t *testing.T) {
	results := []jackett.Result{
		result("Se7en 1995 1080p BluRay"),
	}
	got := titles(FilterMovieResults(results, "Se7en", "1995"))
	want := []string{"Se7en 1995 1080p BluRay"}
	if !eq(got, want) {
		t.Errorf("S/E pattern should not match Se7en, got %v", got)
	}
}

func TestFilterEpisodeResults(t *testing.T) {
	results := []jackett.Result{
		result("Show Name S01E12 720p"),
		result("Show.Name.S01E12.WEB-DL"),
		result("Show Name S01.E12"),
		result("Show Name S1E12"),
		result("Show Name 1x12"),
		result("Show Name 1X12 1080p"),
		result("Show Name Season 1 Episode 12"),
		result("Show Name S01E12-13"),
		result("Show Name S01E11 720p"),
		result("Show Name S02E12 720p"),
		result("Show Name S01E120"),
		result("Show Name S01E112"),
		result("Show Name Season 1 Complete"),
		result("Show Name 720p WEBRip"),
		result("Show Name S01E1"),
	}

	cases := []struct {
		name       string
		show       string
		season, ep string
		want       []string
	}{
		{
			name:   "exact S/E variants kept",
			show:   "Show Name",
			season: "01",
			ep:     "12",
			want: []string{
				"Show Name S01E12 720p",
				"Show.Name.S01E12.WEB-DL",
				"Show Name S01.E12",
				"Show Name S1E12",
				"Show Name 1x12",
				"Show Name 1X12 1080p",
				"Show Name Season 1 Episode 12",
				"Show Name S01E12-13",
			},
		},
	}
	for _, c := range cases {
		got := titles(FilterEpisodeResults(results, c.show, c.season, c.ep))
		if !eq(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestFilterEpisodeResultsZeroPadded(t *testing.T) {
	results := []jackett.Result{
		result("Show S1E2"),
		result("Show S01E02"),
		result("Show S01E12"),
		result("Show S2E1"),
	}
	got := titles(FilterEpisodeResults(results, "Show", "1", "2"))
	want := []string{"Show S1E2", "Show S01E02"}
	if !eq(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestFilterEpisodeResultsShowName(t *testing.T) {
	results := []jackett.Result{
		result("Breaking.Bad.S01E01.1080p"),
		result("Breaking Bad S01E01 720p"),
		result("The Bad Guys Breaking In S01E01 1080p HEVC x265 MeGusta EZTV"),
		result("The Office US S01E02 Diversity Day"),
		result("Mr Bates vs The Post Office S01E02 720p"),
		result("Murder at the Post Office S01E01"),
		result("The.Office.S01E01.720p"),
	}

	got := titles(FilterEpisodeResults(results, "Breaking Bad", "01", "01"))
	want := []string{"Breaking.Bad.S01E01.1080p", "Breaking Bad S01E01 720p"}
	if !eq(got, want) {
		t.Errorf("Breaking Bad: got %v, want %v", got, want)
	}

	got = titles(FilterEpisodeResults(results, "The Office", "01", "02"))
	want = []string{"The Office US S01E02 Diversity Day"}
	if !eq(got, want) {
		t.Errorf("The Office: got %v, want %v", got, want)
	}

	got = titles(FilterEpisodeResults(results, "The Office", "01", "01"))
	want = []string{"The.Office.S01E01.720p"}
	if !eq(got, want) {
		t.Errorf("The Office E01: got %v, want %v", got, want)
	}
}

func TestFilterEpisodeResultsFallback(t *testing.T) {
	results := []jackett.Result{
		result("Agents.of.S.H.I.E.L.D.S01E01.720p"),
		result("Agents of S.H.I.E.L.D S01E01 1080p"),
	}
	got := titles(FilterEpisodeResults(results, "Marvel's Agents of S.H.I.E.L.D.", "01", "01"))
	want := []string{"Agents.of.S.H.I.E.L.D.S01E01.720p", "Agents of S.H.I.E.L.D S01E01 1080p"}
	if !eq(got, want) {
		t.Errorf("fallback should keep S/E-only results, got %v", got)
	}
}

func TestFilterEpisodeResultsShortName(t *testing.T) {
	results := []jackett.Result{
		result("It Chapter Two S01E01 1080p"),
		result("It S01E01 720p"),
	}
	got := titles(FilterEpisodeResults(results, "It", "01", "01"))
	want := []string{"It Chapter Two S01E01 1080p", "It S01E01 720p"}
	if !eq(got, want) {
		t.Errorf("short show name should skip phrase check, got %v", got)
	}
}

func TestFilterEpisodeResultsSingleWordName(t *testing.T) {
	results := []jackett.Result{
		result("From 2022 S01E01 1080p CATCHPLAY WEB-DL H 264 AAC-UBWEB"),
		result("From S01E01 Long Days Journey Into Night 1080p WEBRip 10Bit DDP5 1 HEVC d3g"),
		result("From-S01E01-Long-Days-Journey-Into-Night-720p-AMZN-WEB-DL-DDP5-1-H-264-TEPES"),
		result("FROM-2022-S01E01-Long-Days-Journey-Into-Night-2160p-MGMP-WEB-DL"),
		result("From - S01E01 1080p"),
		result("[TGx] From.S01E01.1080p.WEB"),
		result("From Overshadowed to Overpowered Second Reincarnation of a Talentless Sage S01E01 1080p CR WEB-DL AAC2.0 H 264-VARYG (Rakudai Kenja no Gakuin Musou: Nidome no Tensei, S-Rank Cheat Majutsushi Boukenroku, Multi-Subs)"),
		result("[ToonsHub] From Overshadowed to Overpowered Second Reincarnation of a Talentless Sage S01E01 1080p CR WEB-DL AAC2.0 H.264"),
		result("From Old Country Bumpkin to Master Swordsman S01E01 MULTi 1080p WEB H.264 E-AC-3"),
		result("Tomb Raider King S01E01 Once Again from the End 1080p CR WEB-DL"),
		result("How to Get to Heaven From Belfast S01E01 1080p HEVC x265"),
		result("Stranger Things Tales from 85 S01E01 1080p WEB h264"),
		result("Notes from the Last Row S01E01 1080p WEB h264"),
	}
	got := titles(FilterEpisodeResults(results, "From", "01", "01"))
	want := []string{
		"From 2022 S01E01 1080p CATCHPLAY WEB-DL H 264 AAC-UBWEB",
		"From S01E01 Long Days Journey Into Night 1080p WEBRip 10Bit DDP5 1 HEVC d3g",
		"From-S01E01-Long-Days-Journey-Into-Night-720p-AMZN-WEB-DL-DDP5-1-H-264-TEPES",
		"FROM-2022-S01E01-Long-Days-Journey-Into-Night-2160p-MGMP-WEB-DL",
		"From - S01E01 1080p",
		"[TGx] From.S01E01.1080p.WEB",
	}
	if !eq(got, want) {
		t.Errorf("single-word show name: got %v, want %v", got, want)
	}
}

func TestFilterEpisodeResultsSingleWordNameOrdinary(t *testing.T) {
	results := []jackett.Result{
		result("Severance S01E01 1080p WEB-DL"),
		result("Severance.Pay.S01E01.1080p"),
	}
	got := titles(FilterEpisodeResults(results, "Severance", "01", "01"))
	want := []string{"Severance S01E01 1080p WEB-DL"}
	if !eq(got, want) {
		t.Errorf("single-word show name: got %v, want %v", got, want)
	}
}
