package tmdb

import "fmt"

type FindResponse struct {
	MovieResults     []SearchResult `json:"movie_results"`
	TVResults        []SearchResult `json:"tv_results"`
	TVEpisodeResults []Episode      `json:"tv_episode_results"`
	TVSeasonResults  []Season       `json:"tv_season_results"`
	PersonResults    []interface{}  `json:"person_results"`
}

func (c *Client) FindByIMDB(imdbID string) (*FindResponse, error) {
	url := fmt.Sprintf("%s/find/%s?external_source=imdb_id&language=en-US", baseURL, imdbID)
	var result FindResponse
	if err := c.doRequest(url, &result); err != nil {
		return nil, err
	}
	return &result, nil
}
