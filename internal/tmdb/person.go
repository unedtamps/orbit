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

// PersonCredit represents a single movie or TV credit in a person's filmography.
type PersonCredit struct {
	ID           int     `json:"id"`
	MediaType    string  `json:"media_type"` // "movie" or "tv"
	Title        string  `json:"title"`
	Overview     string  `json:"overview,omitempty"`
	PosterPath   string  `json:"poster_path,omitempty"`
	BackdropPath string  `json:"backdrop_path,omitempty"`
	ReleaseDate  string  `json:"release_date,omitempty"`
	VoteAverage  float64 `json:"vote_average,omitempty"`
	VoteCount    int     `json:"vote_count,omitempty"`
	Popularity   float64 `json:"popularity,omitempty"`
	Character    string  `json:"character,omitempty"`
	Job          string  `json:"job,omitempty"`
	Department   string  `json:"department,omitempty"`
	EpisodeCount int     `json:"episode_count,omitempty"`
}

// PersonFilmography groups a person's credits into acting, directing and other crew work.
type PersonFilmography struct {
	Acting    []PersonCredit `json:"acting"`
	Directing []PersonCredit `json:"directing"`
	Crew      []PersonCredit `json:"crew"`
}

type combinedCredit struct {
	ID           int     `json:"id"`
	MediaType    string  `json:"media_type"`
	Title        string  `json:"title"`
	Name         string  `json:"name"`
	Overview     string  `json:"overview"`
	PosterPath   string  `json:"poster_path"`
	BackdropPath string  `json:"backdrop_path"`
	ReleaseDate  string  `json:"release_date"`
	FirstAirDate string  `json:"first_air_date"`
	VoteAverage  float64 `json:"vote_average"`
	VoteCount    int     `json:"vote_count"`
	Popularity   float64 `json:"popularity"`
	Character    string  `json:"character"`
	Job          string  `json:"job"`
	Department   string  `json:"department"`
	EpisodeCount int     `json:"episode_count"`
}

type combinedCreditsResponse struct {
	Cast []combinedCredit `json:"cast"`
	Crew []combinedCredit `json:"crew"`
}

// toPersonCredit normalizes a raw combined credit into a PersonCredit, reporting
// whether the entry is usable (has a title and at least one image).
func (cr combinedCredit) toPersonCredit() (PersonCredit, bool) {
	mediaType := cr.MediaType
	if mediaType == "" {
		if cr.Title != "" {
			mediaType = "movie"
		} else if cr.Name != "" {
			mediaType = "tv"
		}
	}

	title := cr.Title
	releaseDate := cr.ReleaseDate
	if mediaType == "tv" {
		title = cr.Name
		releaseDate = cr.FirstAirDate
	} else if title == "" && cr.Name != "" {
		title = cr.Name
		releaseDate = cr.FirstAirDate
		mediaType = "tv"
	}

	if title == "" {
		return PersonCredit{}, false
	}
	if cr.PosterPath == "" && cr.BackdropPath == "" {
		return PersonCredit{}, false
	}

	return PersonCredit{
		ID:           cr.ID,
		MediaType:    mediaType,
		Title:        title,
		Overview:     cr.Overview,
		PosterPath:   cr.PosterPath,
		BackdropPath: cr.BackdropPath,
		ReleaseDate:  releaseDate,
		VoteAverage:  cr.VoteAverage,
		VoteCount:    cr.VoteCount,
		Popularity:   cr.Popularity,
		Character:    cr.Character,
		Job:          cr.Job,
		Department:   cr.Department,
		EpisodeCount: cr.EpisodeCount,
	}, true
}

func sortPersonCredits(items []PersonCredit) {
	sort.SliceStable(items, func(i, j int) bool {
		iHasVotes := items[i].VoteCount > 0
		jHasVotes := items[j].VoteCount > 0
		if iHasVotes != jHasVotes {
			return iHasVotes
		}
		return items[i].Popularity > items[j].Popularity
	})
}

func creditKey(mediaType string, id int) string {
	return fmt.Sprintf("%s:%d", mediaType, id)
}

// GetCombinedCredits returns a person's full filmography (acting, directing and
// other crew work) from TMDB's combined_credits endpoint.
func (c *Client) GetCombinedCredits(personID int) (*PersonFilmography, error) {
	endpoint := fmt.Sprintf("%s/person/%d/combined_credits?language=en-US", c.baseURL, personID)
	var raw combinedCreditsResponse
	if err := c.doRequest(endpoint, &raw); err != nil {
		return nil, err
	}

	acting := make([]PersonCredit, 0)
	directing := make([]PersonCredit, 0)
	crew := make([]PersonCredit, 0)

	actingIndex := make(map[string]int)
	for _, cr := range raw.Cast {
		pc, ok := cr.toPersonCredit()
		if !ok {
			continue
		}
		key := creditKey(pc.MediaType, pc.ID)
		if idx, exists := actingIndex[key]; exists {
			if acting[idx].Character == "" && pc.Character != "" {
				acting[idx].Character = pc.Character
			}
			if pc.EpisodeCount > acting[idx].EpisodeCount {
				acting[idx].EpisodeCount = pc.EpisodeCount
			}
			continue
		}
		actingIndex[key] = len(acting)
		acting = append(acting, pc)
	}

	directingIndex := make(map[string]int)
	for _, cr := range raw.Crew {
		if !strings.EqualFold(cr.Job, "Director") {
			continue
		}
		pc, ok := cr.toPersonCredit()
		if !ok {
			continue
		}
		key := creditKey(pc.MediaType, pc.ID)
		if _, exists := directingIndex[key]; exists {
			continue
		}
		directingIndex[key] = len(directing)
		directing = append(directing, pc)
	}

	crewIndex := make(map[string]int)
	crewJobs := make(map[string]map[string]struct{})
	for _, cr := range raw.Crew {
		if strings.EqualFold(cr.Job, "Director") {
			continue
		}
		pc, ok := cr.toPersonCredit()
		if !ok {
			continue
		}
		key := creditKey(pc.MediaType, pc.ID)
		if idx, exists := crewIndex[key]; exists {
			if pc.Job != "" {
				if _, seen := crewJobs[key][pc.Job]; !seen {
					crewJobs[key][pc.Job] = struct{}{}
					if crew[idx].Job == "" {
						crew[idx].Job = pc.Job
					} else {
						crew[idx].Job += ", " + pc.Job
					}
				}
			}
			continue
		}
		crewIndex[key] = len(crew)
		jobs := make(map[string]struct{})
		if pc.Job != "" {
			jobs[pc.Job] = struct{}{}
		}
		crewJobs[key] = jobs
		crew = append(crew, pc)
	}

	sortPersonCredits(acting)
	sortPersonCredits(directing)
	sortPersonCredits(crew)

	return &PersonFilmography{
		Acting:    acting,
		Directing: directing,
		Crew:      crew,
	}, nil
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
