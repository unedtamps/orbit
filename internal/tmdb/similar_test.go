package tmdb

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGetMovieDetailsIncludesRelated(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/movie/100" {
			http.NotFound(w, r)
			return
		}
		appendParam := r.URL.Query().Get("append_to_response")
		if !strings.Contains(appendParam, "recommendations") || !strings.Contains(appendParam, "similar") {
			http.Error(w, "missing recommendations/similar in append_to_response: "+appendParam, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": 100,
			"title": "Base Movie",
			"poster_path": "/base.jpg",
			"genres": [{"id": 28, "name": "Action"}, {"id": 878, "name": "Sci-Fi"}],
			"recommendations": {
				"page": 1,
				"results": [
					{"id": 201, "title": "Recommended", "poster_path": "/r.jpg", "genre_ids": [28, 878], "vote_average": 8.0, "vote_count": 500},
					{"id": 202, "title": "No Poster", "poster_path": "", "genre_ids": [28], "vote_average": 8.0, "vote_count": 500}
				]
			},
			"similar": {
				"page": 1,
				"results": [
					{"id": 301, "title": "Similar One", "poster_path": "/s.jpg", "genre_ids": [28], "vote_average": 7.0, "vote_count": 300},
					{"id": 100, "title": "Self", "poster_path": "/self.jpg", "genre_ids": [28], "vote_average": 9.0, "vote_count": 900}
				]
			}
		}`))
	}))
	defer srv.Close()

	client := NewClientWithBaseURL("test-key", srv.URL)
	movie, err := client.GetMovieDetails(100)
	if err != nil {
		t.Fatalf("GetMovieDetails() error: %v", err)
	}
	if requests != 1 {
		t.Errorf("requests = %d, want 1 (no extra TMDB round-trips)", requests)
	}
	if len(movie.Related) != 2 {
		t.Fatalf("len(movie.Related) = %d, want 2: %+v", len(movie.Related), movie.Related)
	}
	if movie.Related[0].ID != 201 || movie.Related[0].MediaType != "movie" {
		t.Errorf("Related[0] = %+v, want ID 201 with media_type movie", movie.Related[0])
	}
	if movie.Related[1].ID != 301 || movie.Related[1].MediaType != "movie" {
		t.Errorf("Related[1] = %+v, want ID 301 with media_type movie", movie.Related[1])
	}
}

func TestBuildRelatedMoviesRankingFilteringAndDedup(t *testing.T) {
	movie := &MovieDetails{
		ID:     100,
		Genres: []Genre{{ID: 28}, {ID: 878}},
		Recommendations: &MultiSearchResponse{
			Results: []SearchResult{
				{ID: 201, Title: "Rec 201", PosterPath: "/201.jpg", GenreIDs: []int{28, 878}, VoteAverage: 6.5, VoteCount: 500},
				{ID: 202, Title: "Rec 202", PosterPath: "/202.jpg", GenreIDs: []int{28}, VoteAverage: 5.0, VoteCount: 100},
				{ID: 203, Title: "Rec 203", PosterPath: "/203.jpg", GenreIDs: []int{35}, VoteAverage: 9.5, VoteCount: 1000},
				{ID: 100, Title: "Self", PosterPath: "/self.jpg", GenreIDs: []int{28, 878}, VoteAverage: 9.0, VoteCount: 1000},
				{ID: 204, Title: "Adult", PosterPath: "/adult.jpg", Adult: true, GenreIDs: []int{28}},
				{ID: 205, Title: "No Poster", PosterPath: "", GenreIDs: []int{28}},
				{ID: 206, Title: "", Name: "", PosterPath: "/untitled.jpg", GenreIDs: []int{28}},
				{ID: 0, Title: "Invalid ID", PosterPath: "/zero.jpg", GenreIDs: []int{28}},
			},
		},
		Similar: &MultiSearchResponse{
			Results: []SearchResult{
				{ID: 201, Title: "Sim 201 duplicate", PosterPath: "/201-dup.jpg", GenreIDs: []int{35}, VoteAverage: 1.0, VoteCount: 1},
				{ID: 301, Title: "Sim 301", PosterPath: "/301.jpg", GenreIDs: []int{28}, VoteAverage: 9.0, VoteCount: 1000},
				{ID: 302, Title: "Sim 302", PosterPath: "/302.jpg", GenreIDs: []int{28, 878}, VoteAverage: 9.0, VoteCount: 1000, Popularity: 50},
			},
		},
	}

	got := BuildRelatedMovies(movie, 10)
	wantIDs := []int{201, 302, 202, 301, 203}
	if len(got) != len(wantIDs) {
		t.Fatalf("len(got) = %d, want %d: %+v", len(got), len(wantIDs), got)
	}
	for i, wantID := range wantIDs {
		if got[i].ID != wantID {
			t.Errorf("got[%d].ID = %d, want %d (full order: %+v)", i, got[i].ID, wantID, got)
		}
		if got[i].MediaType != "movie" {
			t.Errorf("got[%d].MediaType = %q, want movie", i, got[i].MediaType)
		}
	}
	if got[0].Title != "Rec 201" || got[0].PosterPath != "/201.jpg" {
		t.Errorf("duplicate kept %+v, want recommendation record Rec 201", got[0])
	}
	for _, r := range got {
		if r.ID == 100 || r.ID == 204 || r.ID == 205 || r.ID == 206 || r.ID <= 0 || r.Adult || r.PosterPath == "" || r.DisplayTitle() == "" {
			t.Errorf("filtered candidate leaked into related: %+v", r)
		}
	}
}

func TestBuildRelatedMoviesQualityAndLimits(t *testing.T) {
	movie := &MovieDetails{
		ID:     100,
		Genres: []Genre{{ID: 28}},
		Recommendations: &MultiSearchResponse{
			Results: []SearchResult{
				{ID: 1, Title: "Low Votes", PosterPath: "/1.jpg", GenreIDs: []int{28}, VoteAverage: 9.0, VoteCount: 5, Popularity: 100},
				{ID: 2, Title: "Solid", PosterPath: "/2.jpg", GenreIDs: []int{28}, VoteAverage: 7.5, VoteCount: 500, Popularity: 10},
				{ID: 3, Title: "Tie Low Pop", PosterPath: "/3.jpg", GenreIDs: []int{28}, VoteAverage: 8.0, VoteCount: 500, Popularity: 50},
				{ID: 4, Title: "Tie High Pop", PosterPath: "/4.jpg", GenreIDs: []int{28}, VoteAverage: 8.0, VoteCount: 500, Popularity: 80},
			},
		},
	}

	got := BuildRelatedMovies(movie, 0)
	wantIDs := []int{4, 3, 2, 1}
	if len(got) != len(wantIDs) {
		t.Fatalf("len(got) = %d, want %d: %+v", len(got), len(wantIDs), got)
	}
	for i, wantID := range wantIDs {
		if got[i].ID != wantID {
			t.Errorf("got[%d].ID = %d, want %d (full: %+v)", i, got[i].ID, wantID, got)
		}
	}

	limited := BuildRelatedMovies(movie, 2)
	if len(limited) != 2 || limited[0].ID != 4 || limited[1].ID != 3 {
		t.Errorf("limit=2 got %+v, want IDs [4 3]", limited)
	}

	if got := BuildRelatedMovies(nil, 10); got != nil {
		t.Errorf("BuildRelatedMovies(nil) = %+v, want nil", got)
	}
	empty := &MovieDetails{ID: 100, Recommendations: nil, Similar: nil}
	if got := BuildRelatedMovies(empty, 10); got != nil {
		t.Errorf("BuildRelatedMovies(empty) = %+v, want nil", got)
	}
}

func TestGetMovieSimilar(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/movie/27205/similar" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("page") != "1" {
			http.Error(w, "page not clamped to 1: "+r.URL.Query().Get("page"), http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("language") != "en-US" {
			http.Error(w, "unexpected language: "+r.URL.Query().Get("language"), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"page":1,"results":[{"id":301,"title":"Similar","poster_path":"/s.jpg"}]}`))
	}))
	defer srv.Close()

	client := NewClientWithBaseURL("key", srv.URL)
	resp, err := client.GetMovieSimilar(27205, 0)
	if err != nil {
		t.Fatalf("GetMovieSimilar() error: %v", err)
	}
	if len(resp.Results) != 1 || resp.Results[0].ID != 301 {
		t.Fatalf("GetMovieSimilar() = %+v", resp)
	}
}
