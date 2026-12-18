package release

import "testing"

func TestParseTV(t *testing.T) {
	tests := []struct {
		name        string
		raw         string
		wantScope   TVScope
		wantSStart  int
		wantSEnd    int
		wantEpStart int
		wantEpEnd   int
	}{
		{
			name:        "single episode S01E05",
			raw:         "Severance.S01E05.1080p.WEB-DL",
			wantScope:   TVScopeEpisode,
			wantSStart:  1,
			wantSEnd:    1,
			wantEpStart: 5,
			wantEpEnd:   5,
		},
		{
			name:        "single episode 1x05",
			raw:         "Severance 1x05 720p",
			wantScope:   TVScopeEpisode,
			wantSStart:  1,
			wantSEnd:    1,
			wantEpStart: 5,
			wantEpEnd:   5,
		},
		{
			name:        "single episode Season 1 Episode 5",
			raw:         "Severance Season 1 Episode 5 1080p",
			wantScope:   TVScopeEpisode,
			wantSStart:  1,
			wantSEnd:    1,
			wantEpStart: 5,
			wantEpEnd:   5,
		},
		{
			name:        "episode range S01E01-E08",
			raw:         "Severance.S01E01-E08.1080p.WEB-DL",
			wantScope:   TVScopeBatch,
			wantSStart:  1,
			wantSEnd:    1,
			wantEpStart: 1,
			wantEpEnd:   8,
		},
		{
			name:        "episode range S01E01-08",
			raw:         "Severance.S01E01-08.720p",
			wantScope:   TVScopeBatch,
			wantSStart:  1,
			wantSEnd:    1,
			wantEpStart: 1,
			wantEpEnd:   8,
		},
		{
			name:        "double episode S01E04E05",
			raw:         "Severance.S01E04E05.1080p.WEB-DL",
			wantScope:   TVScopeBatch,
			wantSStart:  1,
			wantSEnd:    1,
			wantEpStart: 4,
			wantEpEnd:   5,
		},
		{
			name:       "season pack S01",
			raw:        "Severance.S01.1080p.WEB-DL.DDP5.1",
			wantScope:  TVScopeSeason,
			wantSStart: 1,
			wantSEnd:   1,
		},
		{
			name:       "season pack Season 2 Complete",
			raw:        "Severance Season 2 Complete 1080p",
			wantScope:  TVScopeSeason,
			wantSStart: 2,
			wantSEnd:   2,
		},
		{
			name:       "multi-season pack S01-S03",
			raw:        "Breaking.Bad.S01-S03.1080p.BluRay",
			wantScope:  TVScopeSeries,
			wantSStart: 1,
			wantSEnd:   3,
		},
		{
			name:       "multi-season pack Seasons 1-5",
			raw:        "Breaking Bad Seasons 1-5 Complete 1080p",
			wantScope:  TVScopeSeries,
			wantSStart: 1,
			wantSEnd:   5,
		},
		{
			name:      "complete series without explicit season numbers",
			raw:       "Breaking.Bad.Complete.Series.1080p.BluRay",
			wantScope: TVScopeSeries,
		},
		{
			name:      "movie title has no tv scope",
			raw:       "Se7en.1995.1080p.BluRay",
			wantScope: TVScopeNone,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseTV(tc.raw)
			if got.Scope != tc.wantScope {
				t.Errorf("Scope = %q, want %q", got.Scope, tc.wantScope)
			}
			if got.SeasonStart != tc.wantSStart || got.SeasonEnd != tc.wantSEnd {
				t.Errorf("Season = (%d..%d), want (%d..%d)", got.SeasonStart, got.SeasonEnd, tc.wantSStart, tc.wantSEnd)
			}
			if got.EpStart != tc.wantEpStart || got.EpEnd != tc.wantEpEnd {
				t.Errorf("Episode = (%d..%d), want (%d..%d)", got.EpStart, got.EpEnd, tc.wantEpStart, tc.wantEpEnd)
			}
		})
	}
}

func TestTVInfoMatching(t *testing.T) {
	if !ParseTV("Severance.S01E01-E08.1080p").MatchesEpisode(1, 5) {
		t.Error("expected batch S01E01-E08 to match S1E5")
	}
	if ParseTV("Severance.S01E01-E04.1080p").MatchesEpisode(1, 5) {
		t.Error("expected batch S01E01-E04 NOT to match S1E5")
	}
	if !ParseTV("Severance.S01.Complete.1080p").MatchesEpisode(1, 9) {
		t.Error("expected season pack S01 to match S1E9")
	}
	if ParseTV("Severance.S02.Complete.1080p").MatchesEpisode(1, 9) {
		t.Error("expected season pack S02 NOT to match S1E9")
	}
	if !ParseTV("Breaking.Bad.S01-S05.1080p").MatchesEpisode(3, 7) {
		t.Error("expected multi-season S01-S05 to match S3E7")
	}
	if !ParseTV("Breaking.Bad.Complete.Series.1080p").MatchesSeason(4) {
		t.Error("expected complete series to match season 4")
	}
	if ParseTV("Severance.S01E05.1080p").MatchesEpisode(1, 6) {
		t.Error("expected single episode S01E05 NOT to match S1E6")
	}
}
