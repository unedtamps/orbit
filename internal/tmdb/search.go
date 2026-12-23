package tmdb

import (
	"fmt"
	"net/url"
)

func (c *Client) MultiSearch(query string, page int) (*MultiSearchResponse, error) {
	if page < 1 {
		page = 1
	}
	endpoint := fmt.Sprintf("%s/search/multi?query=%s&page=%d&language=en-US", c.baseURL, url.QueryEscape(query), page)

	var result MultiSearchResponse
	if err := c.doRequest(endpoint, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c *Client) SearchMovies(query string, page int) (*MultiSearchResponse, error) {
	if page < 1 {
		page = 1
	}
	endpoint := fmt.Sprintf("%s/search/movie?query=%s&page=%d&language=en-US", c.baseURL, url.QueryEscape(query), page)

	var result MultiSearchResponse
	if err := c.doRequest(endpoint, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c *Client) SearchTV(query string, page int) (*MultiSearchResponse, error) {
	if page < 1 {
		page = 1
	}
	endpoint := fmt.Sprintf("%s/search/tv?query=%s&page=%d&language=en-US", c.baseURL, url.QueryEscape(query), page)

	var result MultiSearchResponse
	if err := c.doRequest(endpoint, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c *Client) SearchPeople(query string, page int) (*MultiSearchResponse, error) {
	if page < 1 {
		page = 1
	}
	endpoint := fmt.Sprintf("%s/search/person?query=%s&page=%d&language=en-US", c.baseURL, url.QueryEscape(query), page)

	var result MultiSearchResponse
	if err := c.doRequest(endpoint, &result); err != nil {
		return nil, err
	}
	return &result, nil
}
