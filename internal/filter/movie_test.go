package filter

import (
	"testing"

	"github.com/unedtamps/orbit/pkg/jacket"
)

func TestMatchMoviesByIMDbID(t *testing.T) {
	results := []jacket.Result{
		{Title: "Дюна Часть вторая 2024 1080p", IMDBID: "tt15239678", Seeders: 80},
		{Title: "Dune.Part.Two.2024.720p", IMDBID: "15239678", Seeders: 40},
		{Title: "Dune.Part.Two.2024.OST.FLAC", IMDBID: "tt15239678", Seeders: 20},
		{Title: "Dune.Prophecy.S01E01.1080p", IMDBID: "tt15239678", Seeders: 100},
		{Title: "Unrelated Movie 2024 1080p", IMDBID: "tt99999999", Seeders: 200},
	}

	got := titles(MatchMovies(results, MovieQuery{
		Title:  "Dune: Part Two",
		Year:   2024,
		IMDbID: "tt15239678",
	}))
	want := []string{
		"Дюна Часть вторая 2024 1080p",
		"Dune.Part.Two.2024.720p",
	}
	if !eq(got, want) {
		t.Fatalf("MatchMovies(IMDbID) = %v, want %v", got, want)
	}
}

func TestMatchMoviesParsedTitleAndNoSequelBleed(t *testing.T) {
	results := []jacket.Result{
		{Title: "Dune.2021.1080p.BluRay", Seeders: 50},
		{Title: "Dune.Part.Two.2021.1080p.BluRay", Seeders: 90},
		{Title: "Dune.2024.1080p.BluRay", Seeders: 70},
		{Title: "Dune.2021.OST.MP3", Seeders: 30},
	}

	got := titles(MatchMovies(results, MovieQuery{
		Title: "Dune",
		Year:  2021,
	}))
	want := []string{"Dune.2021.1080p.BluRay"}
	if !eq(got, want) {
		t.Fatalf("MatchMovies(Dune 2021) = %v, want %v", got, want)
	}
}

func TestMatchMoviesNormalizationAndOriginalTitle(t *testing.T) {
	t.Run("roman numerals and ampersand", func(t *testing.T) {
		results := []jacket.Result{
			{Title: "Fast.and.Furious.II.2003.1080p.BluRay", Seeders: 10},
			{Title: "Fast.&.Furious.2.2003.1080p.WEB-DL", Seeders: 20},
		}
		got := titles(MatchMovies(results, MovieQuery{
			Title: "Fast & Furious II",
			Year:  2003,
		}))
		want := []string{
			"Fast.&.Furious.2.2003.1080p.WEB-DL",
			"Fast.and.Furious.II.2003.1080p.BluRay",
		}
		if !eq(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("original title fallback", func(t *testing.T) {
		results := []jacket.Result{
			{Title: "Gisaengchung.2019.1080p.BluRay", Seeders: 60},
			{Title: "Parasite.2019.1080p.BluRay", Seeders: 100},
			{Title: "Parasite.Eve.1997.1080p", Seeders: 50},
		}
		got := titles(MatchMovies(results, MovieQuery{
			Title:         "Parasite",
			OriginalTitle: "Gisaengchung",
			Year:          2019,
		}))
		want := []string{
			"Parasite.2019.1080p.BluRay",
			"Gisaengchung.2019.1080p.BluRay",
		}
		if !eq(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestMatchMoviesYearToleranceAndRanking(t *testing.T) {
	results := []jacket.Result{
		{Title: "Poor.Things.2024.1080p.WEB-DL", Seeders: 120}, // +1 year (theatrical vs festival)
		{Title: "Poor.Things.2023.1080p.BluRay", Seeders: 40},  // exact year
		{Title: "Poor.Things.2019.1080p.BluRay", Seeders: 500}, // wrong year (>1 diff)
	}

	got := titles(MatchMovies(results, MovieQuery{
		Title: "Poor Things",
		Year:  2023,
	}))
	want := []string{
		"Poor.Things.2023.1080p.BluRay",
		"Poor.Things.2024.1080p.WEB-DL",
	}
	if !eq(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
