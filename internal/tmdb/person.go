package tmdb

import (
	"fmt"
	"sort"
	"strings"
)

type PersonDetails struct {
	ID                 int    `json:"id"`
	Name               string `json:"name"`
	Biography          string `json:"biography"`
	Birthday           string `json:"birthday"`
	Deathday           string `json:"deathday,omitempty"`
	PlaceOfBirth       string `json:"place_of_birth"`
	ProfilePath        string `json:"profile_path"`
	KnownForDepartment string `json:"known_for_department"`
}

func (p PersonDetails) ProfileURL(size string) string {
	if p.ProfilePath == "" {
		return ""
	}
	if size == "" {
		size = "w500"
	}
	return ImageBaseURL + "/" + size + p.ProfilePath
}

type crewMovieCredit struct {
	ID           int     `json:"id"`
	Title        string  `json:"title"`
	Overview     string  `json:"overview"`
	PosterPath   string  `json:"poster_path"`
	BackdropPath string  `json:"backdrop_path"`
	ReleaseDate  string  `json:"release_date"`
	VoteAverage  float64 `json:"vote_average"`
	VoteCount    int     `json:"vote_count"`
	Popularity   float64 `json:"popularity"`
	Job          string  `json:"job"`
}

type personMovieCreditsResponse struct {
	Crew []crewMovieCredit `json:"crew"`
}

func (c *Client) GetPersonDetails(id int) (*PersonDetails, error) {
	endpoint := fmt.Sprintf("%s/person/%d?language=en-US", c.baseURL, id)
	var result PersonDetails
	if err := c.doRequest(endpoint, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// GetDirectedMovies returns movies where the person is credited as Director,
// deduplicated and sorted by popularity descending.
func (c *Client) GetDirectedMovies(personID int) ([]SearchResult, error) {
	endpoint := fmt.Sprintf("%s/person/%d/movie_credits?language=en-US", c.baseURL, personID)
	var raw personMovieCreditsResponse
	if err := c.doRequest(endpoint, &raw); err != nil {
		return nil, err
	}

	seen := make(map[int]struct{})
	var directed []SearchResult
	for _, cr := range raw.Crew {
		if !strings.EqualFold(cr.Job, "Director") {
			continue
		}
		if _, dup := seen[cr.ID]; dup {
			continue
		}
		if cr.BackdropPath == "" && cr.PosterPath == "" {
			continue
		}
		seen[cr.ID] = struct{}{}
		directed = append(directed, SearchResult{
			ID:           cr.ID,
			MediaType:    "movie",
			Title:        cr.Title,
			Overview:     cr.Overview,
			PosterPath:   cr.PosterPath,
			BackdropPath: cr.BackdropPath,
			ReleaseDate:  cr.ReleaseDate,
			VoteAverage:  cr.VoteAverage,
			VoteCount:    cr.VoteCount,
			Popularity:   cr.Popularity,
		})
	}

	sort.Slice(directed, func(i, j int) bool {
		if directed[i].VoteCount != directed[j].VoteCount && (directed[i].VoteCount == 0 || directed[j].VoteCount == 0) {
			return directed[i].VoteCount > directed[j].VoteCount
		}
		return directed[i].Popularity > directed[j].Popularity
	})

	return directed, nil
}
