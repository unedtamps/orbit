package tmdb

import "fmt"

// GetVideos fetches lightweight video metadata (trailers, teasers, clips)
// for a movie or TV show without fetching full credits/reviews.
func (c *Client) GetVideos(mediaType string, id int) (*VideoResponse, error) {
	if mediaType != "movie" && mediaType != "tv" {
		return nil, fmt.Errorf("unsupported media type: %s", mediaType)
	}
	endpoint := fmt.Sprintf("%s/%s/%d/videos?language=en-US", c.baseURL, mediaType, id)
	var result VideoResponse
	if err := c.doRequest(endpoint, &result); err != nil {
		return nil, err
	}
	return &result, nil
}
