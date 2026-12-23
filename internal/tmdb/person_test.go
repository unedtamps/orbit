package tmdb

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetCombinedCredits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/person/9002/combined_credits":
			_, _ = w.Write([]byte(`{
				"cast": [
					{"id": 1, "media_type": "movie", "title": "Movie A", "character": "Lead", "poster_path": "/a.jpg", "release_date": "2020-01-01", "vote_average": 7.5, "vote_count": 100, "popularity": 10},
					{"id": 2, "media_type": "tv", "name": "Show B", "character": "Hero", "poster_path": "/b.jpg", "first_air_date": "2019-01-01", "episode_count": 10, "vote_count": 50, "popularity": 20},
					{"id": 2, "media_type": "tv", "name": "Show B", "poster_path": "/b.jpg", "first_air_date": "2019-01-01", "episode_count": 20, "vote_count": 50, "popularity": 20},
					{"id": 3, "title": "No MediaType Movie", "poster_path": "/c.jpg", "vote_count": 0, "popularity": 100},
					{"id": 4, "name": "No MediaType TV", "poster_path": "/d.jpg", "vote_count": 0, "popularity": 5},
					{"id": 5, "media_type": "movie", "title": "Imageless", "vote_count": 999, "popularity": 999},
					{"id": 6, "media_type": "movie", "title": "", "name": "", "poster_path": "/e.jpg"}
				],
				"crew": [
					{"id": 10, "media_type": "movie", "title": "Directed Film", "job": "Director", "poster_path": "/f.jpg", "vote_count": 200, "popularity": 30},
					{"id": 10, "media_type": "movie", "title": "Directed Film", "job": "Director", "poster_path": "/f.jpg", "vote_count": 200, "popularity": 30},
					{"id": 11, "media_type": "movie", "title": "Crew Film", "job": "Writer", "poster_path": "/g.jpg", "vote_count": 0, "popularity": 60},
					{"id": 11, "media_type": "movie", "title": "Crew Film", "job": "Producer", "poster_path": "/g.jpg", "vote_count": 0, "popularity": 60},
					{"id": 11, "media_type": "movie", "title": "Crew Film", "job": "Writer", "poster_path": "/g.jpg", "vote_count": 0, "popularity": 60},
					{"id": 12, "media_type": "tv", "name": "TV Crew Show", "job": "Director", "poster_path": "/h.jpg", "vote_count": 10, "popularity": 15},
					{"id": 13, "media_type": "movie", "title": "Imageless Crew", "job": "Editor", "vote_count": 5, "popularity": 5},
					{"id": 14, "media_type": "movie", "title": "No Job Film", "poster_path": "/i.jpg", "vote_count": 0, "popularity": 1}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClientWithBaseURL("key", srv.URL)
	filmography, err := c.GetCombinedCredits(9002)
	if err != nil {
		t.Fatalf("GetCombinedCredits() error: %v", err)
	}

	// Acting: media_type defaulting, dedup (character kept, higher episode count),
	// imageless/titleless filtering, and vote-count/popularity sorting.
	if len(filmography.Acting) != 4 {
		t.Fatalf("len(Acting) = %d, want 4; got %+v", len(filmography.Acting), filmography.Acting)
	}
	wantActingOrder := []int{2, 1, 3, 4}
	for i, wantID := range wantActingOrder {
		if filmography.Acting[i].ID != wantID {
			t.Errorf("Acting[%d].ID = %d, want %d (order %+v)", i, filmography.Acting[i].ID, wantID, filmography.Acting)
		}
	}
	tvShow := filmography.Acting[0]
	if tvShow.MediaType != "tv" || tvShow.Title != "Show B" || tvShow.ReleaseDate != "2019-01-01" {
		t.Errorf("TV acting entry malformed: %+v", tvShow)
	}
	if tvShow.Character != "Hero" {
		t.Errorf("TV acting character = %q, want Hero (dedup keeps non-empty character)", tvShow.Character)
	}
	if tvShow.EpisodeCount != 20 {
		t.Errorf("TV acting episode_count = %d, want 20 (dedup keeps higher)", tvShow.EpisodeCount)
	}
	if filmography.Acting[2].MediaType != "movie" || filmography.Acting[3].MediaType != "tv" {
		t.Errorf("default media types wrong: %+v", filmography.Acting)
	}

	// Directing: only Director job (case-insensitive), deduped, movies + TV.
	if len(filmography.Directing) != 2 {
		t.Fatalf("len(Directing) = %d, want 2; got %+v", len(filmography.Directing), filmography.Directing)
	}
	if filmography.Directing[0].ID != 10 || filmography.Directing[1].ID != 12 {
		t.Errorf("unexpected Directing order/ids: %+v", filmography.Directing)
	}
	if filmography.Directing[1].MediaType != "tv" {
		t.Errorf("TV directing media type = %q, want tv", filmography.Directing[1].MediaType)
	}

	// Crew: other jobs, deduped, unique jobs merged with ", ".
	if len(filmography.Crew) != 2 {
		t.Fatalf("len(Crew) = %d, want 2; got %+v", len(filmography.Crew), filmography.Crew)
	}
	if filmography.Crew[0].ID != 11 {
		t.Errorf("Crew[0].ID = %d, want 11", filmography.Crew[0].ID)
	}
	if filmography.Crew[0].Job != "Writer, Producer" {
		t.Errorf("Crew[0].Job = %q, want %q", filmography.Crew[0].Job, "Writer, Producer")
	}
	if filmography.Crew[1].ID != 14 || filmography.Crew[1].Job != "" {
		t.Errorf("unexpected Crew[1]: %+v", filmography.Crew[1])
	}
}

func TestGetCombinedCreditsEmptySlicesNonNil(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := NewClientWithBaseURL("key", srv.URL)
	filmography, err := c.GetCombinedCredits(1)
	if err != nil {
		t.Fatalf("GetCombinedCredits() error: %v", err)
	}

	encoded, err := json.Marshal(filmography)
	if err != nil {
		t.Fatalf("marshal filmography: %v", err)
	}
	want := `{"acting":[],"directing":[],"crew":[]}`
	if string(encoded) != want {
		t.Errorf("marshaled filmography = %s, want %s", encoded, want)
	}
}

func TestSearchResultPersonUnmarshalAndProfileURL(t *testing.T) {
	raw := `{
		"id": 525,
		"name": "Christopher Nolan",
		"media_type": "person",
		"profile_path": "/nolan.jpg",
		"known_for_department": "Directing",
		"known_for": [
			{"id": 27205, "title": "Inception", "media_type": "movie", "poster_path": "/inception.jpg"}
		]
	}`

	var s SearchResult
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatalf("unmarshal person search result: %v", err)
	}
	if s.ProfilePath != "/nolan.jpg" {
		t.Errorf("ProfilePath = %q, want /nolan.jpg", s.ProfilePath)
	}
	if s.KnownForDepartment != "Directing" {
		t.Errorf("KnownForDepartment = %q, want Directing", s.KnownForDepartment)
	}
	if len(s.KnownFor) != 1 || s.KnownFor[0].Title != "Inception" {
		t.Fatalf("KnownFor = %+v, want one Inception entry", s.KnownFor)
	}

	if got, want := s.ProfileURL(""), ImageBaseURL+"/w185/nolan.jpg"; got != want {
		t.Errorf("ProfileURL(\"\") = %q, want %q", got, want)
	}
	if got, want := s.ProfileURL("w300"), ImageBaseURL+"/w300/nolan.jpg"; got != want {
		t.Errorf("ProfileURL(\"w300\") = %q, want %q", got, want)
	}

	var empty SearchResult
	if got := empty.ProfileURL(""); got != "" {
		t.Errorf("empty ProfileURL = %q, want empty", got)
	}
}
