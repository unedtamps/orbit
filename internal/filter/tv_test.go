package filter

import (
	"testing"

	"github.com/unedtamps/orbit/pkg/jacket"
)

func TestMatchEpisodesIncludesBatchesAndSeasonPacksRankedByTier(t *testing.T) {
	results := []jacket.Result{
		{Title: "Severance.S01-S02.Complete.1080p", Seeders: 500},
		{Title: "Severance.S01.1080p.WEB-DL", Seeders: 400},
		{Title: "Severance.S01E01-E08.1080p.WEB-DL", Seeders: 300},
		{Title: "Severance.S01E05.1080p.WEB-DL", Seeders: 80},
		{Title: "Severance.S01E01-E04.1080p.WEB-DL", Seeders: 250}, // does not include ep 5
		{Title: "Severance.S01E06.1080p.WEB-DL", Seeders: 200},     // wrong episode
		{Title: "Severance.S02.1080p.WEB-DL", Seeders: 350},        // wrong season
		{Title: "Other.Show.S01E05.1080p", Seeders: 900},           // wrong show
	}

	got := MatchEpisodes(results, "Severance", 1, 5)
	wantTitles := []string{
		"Severance.S01E05.1080p.WEB-DL",
		"Severance.S01E01-E08.1080p.WEB-DL",
		"Severance.S01.1080p.WEB-DL",
		"Severance.S01-S02.Complete.1080p",
	}
	wantPackTypes := []string{"episode", "batch", "season", "series"}

	if !eq(titles(got), wantTitles) {
		t.Fatalf("MatchEpisodes titles = %v, want %v", titles(got), wantTitles)
	}
	for i, wantType := range wantPackTypes {
		if got[i].PackType != wantType {
			t.Errorf("got[%d].PackType = %q, want %q", i, got[i].PackType, wantType)
		}
	}
}

func TestMatchEpisodesSingleWordShowNameStrict(t *testing.T) {
	results := []jacket.Result{
		{Title: "From.S01.1080p.WEB-DL", Seeders: 100},
		{Title: "From.2022.S01E01.1080p", Seeders: 50},
		{Title: "From Overshadowed to Overpowered S01E01 1080p", Seeders: 300},
		{Title: "From Hell S01 1080p", Seeders: 200},
	}

	got := titles(MatchEpisodes(results, "From", 1, 1))
	want := []string{"From.2022.S01E01.1080p", "From.S01.1080p.WEB-DL"}
	if !eq(got, want) {
		t.Fatalf("single-word show MatchEpisodes = %v, want %v", got, want)
	}
}

func TestMatchSeasonPacks(t *testing.T) {
	results := []jacket.Result{
		{Title: "Severance.S01E05.1080p.WEB-DL", Seeders: 900},     // single episode -> excluded
		{Title: "Severance.S01-S02.Complete.1080p", Seeders: 300},  // series
		{Title: "Severance.S01E01-E08.1080p.WEB-DL", Seeders: 250}, // batch
		{Title: "Severance.S01.1080p.WEB-DL", Seeders: 120},        // season pack
		{Title: "Severance.S02.1080p.WEB-DL", Seeders: 400},        // wrong season
	}

	got := MatchSeasonPacks(results, "Severance", 1)
	wantTitles := []string{
		"Severance.S01.1080p.WEB-DL",
		"Severance.S01E01-E08.1080p.WEB-DL",
		"Severance.S01-S02.Complete.1080p",
	}
	if !eq(titles(got), wantTitles) {
		t.Fatalf("MatchSeasonPacks = %v, want %v", titles(got), wantTitles)
	}
}

func TestMatchEpisodesOnlyExcludesAllPacksAndBatches(t *testing.T) {
	results := []jacket.Result{
		{Title: "Severance.S01E05.1080p.WEB-DL", Seeders: 80},
		{Title: "Severance.S01E05.2160p.WEB-DL", Seeders: 200},
		{Title: "Severance.S01E01-E08.1080p.WEB-DL", Seeders: 500}, // batch -> excluded
		{Title: "Severance.S01.1080p.WEB-DL", Seeders: 600},        // season pack -> excluded
		{Title: "Severance.S01-S02.Complete.1080p", Seeders: 700},  // series pack -> excluded
		{Title: "Severance.S01E06.1080p.WEB-DL", Seeders: 900},     // wrong episode -> excluded
		{Title: "Other.Show.S01E05.1080p", Seeders: 900},           // wrong show -> excluded
	}

	got := MatchEpisodesOnly(results, "Severance", 1, 5)
	wantTitles := []string{
		"Severance.S01E05.2160p.WEB-DL",
		"Severance.S01E05.1080p.WEB-DL",
	}
	if !eq(titles(got), wantTitles) {
		t.Fatalf("MatchEpisodesOnly = %v, want %v", titles(got), wantTitles)
	}
	for i, r := range got {
		if r.PackType != "episode" {
			t.Errorf("got[%d].PackType = %q, want episode", i, r.PackType)
		}
	}
}

func TestMatchSingleSeasonPacksExcludesMultiSeasonAndBatches(t *testing.T) {
	results := []jacket.Result{
		{Title: "Severance.S01.1080p.WEB-DL", Seeders: 120},
		{Title: "Severance.Season.1.Complete.2160p", Seeders: 300},
		{Title: "Severance.S01E01-E08.1080p.WEB-DL", Seeders: 400}, // batch -> excluded
		{Title: "Severance.S01-S02.Complete.1080p", Seeders: 500},  // multi-season -> excluded
		{Title: "Severance.Complete.Series.1080p", Seeders: 600},   // complete series -> excluded
		{Title: "Severance.S01E05.1080p.WEB-DL", Seeders: 700},     // single episode -> excluded
		{Title: "Severance.S02.1080p.WEB-DL", Seeders: 800},        // wrong season -> excluded
	}

	got := MatchSingleSeasonPacks(results, "Severance", 1)
	wantTitles := []string{
		"Severance.Season.1.Complete.2160p",
		"Severance.S01.1080p.WEB-DL",
	}
	if !eq(titles(got), wantTitles) {
		t.Fatalf("MatchSingleSeasonPacks = %v, want %v", titles(got), wantTitles)
	}
	for i, r := range got {
		if r.PackType != "season" {
			t.Errorf("got[%d].PackType = %q, want season", i, r.PackType)
		}
	}
}
