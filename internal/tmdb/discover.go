package tmdb

import (
	"fmt"
	"net/url"
)

func (c *Client) GetNowPlaying(page int) (*MultiSearchResponse, error) {
	if page < 1 {
		page = 1
	}
	endpoint := fmt.Sprintf("%s/movie/now_playing?language=en-US&page=%d", c.baseURL, page)
	var result MultiSearchResponse
	if err := c.doRequest(endpoint, &result); err != nil {
		return nil, err
	}
	for i := range result.Results {
		result.Results[i].MediaType = "movie"
	}
	return &result, nil
}

func (c *Client) DiscoverMovies(params url.Values) (*MultiSearchResponse, error) {
	q := url.Values{}
	for k, vals := range params {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	if q.Get("language") == "" {
		q.Set("language", "en-US")
	}
	if q.Get("include_adult") == "" {
		q.Set("include_adult", "false")
	}
	endpoint := fmt.Sprintf("%s/discover/movie?%s", c.baseURL, q.Encode())
	var result MultiSearchResponse
	if err := c.doRequest(endpoint, &result); err != nil {
		return nil, err
	}
	for i := range result.Results {
		result.Results[i].MediaType = "movie"
	}
	return &result, nil
}

func (c *Client) DiscoverTV(params url.Values) (*MultiSearchResponse, error) {
	q := url.Values{}
	for k, vals := range params {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	if q.Get("language") == "" {
		q.Set("language", "en-US")
	}
	if q.Get("include_adult") == "" {
		q.Set("include_adult", "false")
	}
	endpoint := fmt.Sprintf("%s/discover/tv?%s", c.baseURL, q.Encode())
	var result MultiSearchResponse
	if err := c.doRequest(endpoint, &result); err != nil {
		return nil, err
	}
	for i := range result.Results {
		result.Results[i].MediaType = "tv"
	}
	return &result, nil
}
