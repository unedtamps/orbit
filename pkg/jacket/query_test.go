package jacket

import (
	"reflect"
	"testing"
)

func TestFetchRequestValidate(t *testing.T) {
	tests := []struct {
		name    string
		req     *FetchRequest
		wantErr bool
	}{
		{
			name:    "nil request",
			req:     nil,
			wantErr: true,
		},
		{
			name:    "empty request",
			req:     &FetchRequest{},
			wantErr: true,
		},
		{
			name: "multiple search types",
			req: &FetchRequest{
				Raw:   NewRawSearch().WithQuery("dune"),
				Movie: NewMovieSearch().WithQuery("dune"),
			},
			wantErr: true,
		},
		{
			name:    "valid raw search",
			req:     NewRawSearch().WithQuery("dune").Build(),
			wantErr: false,
		},
		{
			name:    "valid movie search",
			req:     NewMovieSearch().WithQuery("dune").Build(),
			wantErr: false,
		},
		{
			name:    "valid tv search",
			req:     NewTVSearch().WithQuery("severance").Build(),
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.req.Validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate() error = %v, wantErr = %v", err, tc.wantErr)
			}
		})
	}
}

func TestFetchRequestValues(t *testing.T) {
	tests := []struct {
		name string
		req  *FetchRequest
		want map[string]string
	}{
		{
			name: "raw search with query",
			req:  NewRawSearch().WithQuery("inception").Build(),
			want: map[string]string{
				"t":        "search",
				"q":        "inception",
				"extended": "1",
			},
		},
		{
			name: "movie search with categories and query",
			req: NewMovieSearch().
				WithCategories(2000, 2030, 2040).
				WithQuery("interstellar").
				Build(),
			want: map[string]string{
				"t":        "movie",
				"q":        "interstellar",
				"cat":      "2000,2030,2040",
				"extended": "1",
			},
		},
		{
			name: "movie search with optional metadata",
			req: NewMovieSearch().
				WithQuery("dune").
				WithYear(2021).
				WithIMDBID("tt1160419").
				Build(),
			want: map[string]string{
				"t":        "movie",
				"q":        "dune",
				"year":     "2021",
				"imdbid":   "tt1160419",
				"extended": "1",
			},
		},
		{
			name: "tv search with season and episode",
			req: NewTVSearch().
				WithCategories(5000, 5070).
				WithQuery("breaking bad").
				WithSeason(1).
				WithEpisode(5).
				Build(),
			want: map[string]string{
				"t":        "tvsearch",
				"q":        "breaking bad",
				"cat":      "5000,5070",
				"season":   "1",
				"ep":       "5",
				"extended": "1",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vals, err := tc.req.Values()
			if err != nil {
				t.Fatalf("Values() unexpected error: %v", err)
			}
			if len(vals) != len(tc.want) {
				t.Fatalf("Values() got %v, want %v", vals, tc.want)
			}
			for k, wantV := range tc.want {
				if gotV := vals.Get(k); gotV != wantV {
					t.Errorf("Values().Get(%q) = %q, want %q", k, gotV, wantV)
				}
			}
		})
	}
}

func TestBuilderImmutabilityAndTrackers(t *testing.T) {
	base := NewMovieSearch().WithQuery("matrix")
	withTracker := base.WithTrackers("rutor", "yts").WithCategories(8000)

	if len(base.Build().Trackers()) != 0 {
		t.Fatalf("expected base builder trackers to remain empty, got %v", base.Build().Trackers())
	}
	wantTrackers := []string{"rutor", "yts"}
	if got := withTracker.Build().Trackers(); !reflect.DeepEqual(got, wantTrackers) {
		t.Fatalf("Trackers() = %v, want %v", got, wantTrackers)
	}
}
