package tmdb

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestDiscoverAndNowPlaying(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/movie/now_playing":
			_, _ = w.Write([]byte(`{"page":1,"total_pages":3,"results":[{"id":101,"title":"Dune: Part Two","backdrop_path":"/dune.jpg","release_date":"2024-02-27","vote_average":8.3}]}`))
		case "/discover/movie":
			if r.URL.Query().Get("with_genres") != "28" {
				http.Error(w, "missing with_genres=28", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"page":1,"total_pages":5,"results":[{"id":202,"title":"Mad Max: Fury Road","backdrop_path":"/madmax.jpg","release_date":"2015-05-13","vote_average":7.6}]}`))
		case "/discover/tv":
			_, _ = w.Write([]byte(`{"page":1,"total_pages":2,"results":[{"id":303,"name":"Severance","backdrop_path":"/sev.jpg","first_air_date":"2022-02-18","vote_average":8.4}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClientWithBaseURL("key", srv.URL)

	np, err := c.GetNowPlaying(1)
	if err != nil || len(np.Results) != 1 || np.Results[0].Title != "Dune: Part Two" {
		t.Fatalf("GetNowPlaying() = (%+v, %v)", np, err)
	}

	q := url.Values{}
	q.Set("with_genres", "28")
	q.Set("sort_by", "popularity.desc")
	act, err := c.DiscoverMovies(q)
	if err != nil || len(act.Results) != 1 || act.Results[0].Title != "Mad Max: Fury Road" {
		t.Fatalf("DiscoverMovies() = (%+v, %v)", act, err)
	}

	tv, err := c.DiscoverTV(url.Values{"sort_by": {"vote_average.desc"}})
	if err != nil || len(tv.Results) != 1 || tv.Results[0].Name != "Severance" {
		t.Fatalf("DiscoverTV() = (%+v, %v)", tv, err)
	}
}

func TestPersonDetailsAndDirectedCredits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/person/5602":
			_, _ = w.Write([]byte(`{"id":5602,"name":"David Lynch","biography":"American filmmaker.","profile_path":"/lynch.jpg","known_for_department":"Directing"}`))
		case "/person/5602/movie_credits":
			_, _ = w.Write([]byte(`{
				"crew": [
					{"id": 1018, "title": "Mulholland Drive", "job": "Director", "backdrop_path": "/md.jpg", "release_date": "2001-05-16", "vote_average": 7.8, "vote_count": 6000, "popularity": 45.0},
					{"id": 1018, "title": "Mulholland Drive", "job": "Writer", "backdrop_path": "/md.jpg", "release_date": "2001-05-16", "vote_average": 7.8, "vote_count": 6000, "popularity": 45.0},
					{"id": 793, "title": "Blue Velvet", "job": "Director", "backdrop_path": "/bv.jpg", "release_date": "1986-09-19", "vote_average": 7.6, "vote_count": 3200, "popularity": 30.0},
					{"id": 9999, "title": "Some Acting Cameo", "job": "Producer", "backdrop_path": "/x.jpg", "popularity": 99.0}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClientWithBaseURL("key", srv.URL)

	person, err := c.GetPersonDetails(5602)
	if err != nil || person.Name != "David Lynch" || person.ProfilePath != "/lynch.jpg" {
		t.Fatalf("GetPersonDetails() = (%+v, %v)", person, err)
	}

	directed, err := c.GetDirectedMovies(5602)
	if err != nil {
		t.Fatalf("GetDirectedMovies() error: %v", err)
	}
	if len(directed) != 2 {
		t.Fatalf("len(directed) = %d, want 2 (only Director job, deduped); got=%+v", len(directed), directed)
	}
	if directed[0].Title != "Mulholland Drive" || directed[1].Title != "Blue Velvet" {
		t.Errorf("unexpected directed order/titles: %+v", directed)
	}
}
