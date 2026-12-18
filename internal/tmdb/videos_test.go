package tmdb

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVideoResponseTrailerPriority(t *testing.T) {
	tests := []struct {
		name    string
		videos  *VideoResponse
		wantKey string
	}{
		{
			name:    "nil videos",
			videos:  nil,
			wantKey: "",
		},
		{
			name: "prefers official youtube trailer over unofficial trailer and teaser",
			videos: &VideoResponse{
				Results: []Video{
					{Key: "vimeo1", Site: "Vimeo", Type: "Trailer", Official: true},
					{Key: "teaser1", Site: "YouTube", Type: "Teaser", Official: true},
					{Key: "unofficial1", Site: "YouTube", Type: "Trailer", Official: false},
					{Key: "official1", Site: "YouTube", Type: "Trailer", Official: true},
				},
			},
			wantKey: "official1",
		},
		{
			name: "falls back to unofficial youtube trailer",
			videos: &VideoResponse{
				Results: []Video{
					{Key: "teaser1", Site: "YouTube", Type: "Teaser", Official: true},
					{Key: "unofficial1", Site: "YouTube", Type: "Trailer", Official: false},
				},
			},
			wantKey: "unofficial1",
		},
		{
			name: "falls back to official teaser when no trailer exists",
			videos: &VideoResponse{
				Results: []Video{
					{Key: "clip1", Site: "YouTube", Type: "Clip", Official: true},
					{Key: "teaserUnofficial", Site: "YouTube", Type: "Teaser", Official: false},
					{Key: "teaserOfficial", Site: "YouTube", Type: "Teaser", Official: true},
				},
			},
			wantKey: "teaserOfficial",
		},
		{
			name: "ignores non-youtube and non-trailer/teaser videos",
			videos: &VideoResponse{
				Results: []Video{
					{Key: "v1", Site: "Vimeo", Type: "Trailer", Official: true},
					{Key: "bts1", Site: "YouTube", Type: "Behind the Scenes", Official: true},
				},
			},
			wantKey: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.videos.Trailer()
			gotKey := ""
			if got != nil {
				gotKey = got.Key
			}
			if gotKey != tc.wantKey {
				t.Errorf("Trailer().Key = %q, want %q", gotKey, tc.wantKey)
			}
		})
	}
}

func TestGetMovieAndTVDetailsIncludeVideos(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		appendParam := r.URL.Query().Get("append_to_response")
		if !strings.Contains(appendParam, "videos") {
			http.Error(w, "missing videos in append_to_response: "+appendParam, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/movie/27205":
			_, _ = w.Write([]byte(`{"id":27205,"title":"Inception","videos":{"results":[{"name":"Official Trailer","key":"YoHD9XEInc0","site":"YouTube","type":"Trailer","official":true}]}}`))
		case "/tv/95396":
			_, _ = w.Write([]byte(`{"id":95396,"name":"Severance","videos":{"results":[{"name":"Official Trailer","key":"xEQP4VVuyrY","site":"YouTube","type":"Trailer","official":true}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClientWithBaseURL("test-key", srv.URL)

	movie, err := client.GetMovieDetails(27205)
	if err != nil {
		t.Fatalf("GetMovieDetails() error: %v", err)
	}
	if movie.TrailerKey() != "YoHD9XEInc0" {
		t.Errorf("movie.TrailerKey() = %q, want YoHD9XEInc0", movie.TrailerKey())
	}
	if movie.TrailerEmbedURL() != "https://www.youtube.com/embed/YoHD9XEInc0" {
		t.Errorf("movie.TrailerEmbedURL() = %q", movie.TrailerEmbedURL())
	}

	tv, err := client.GetTVDetails(95396)
	if err != nil {
		t.Fatalf("GetTVDetails() error: %v", err)
	}
	if tv.TrailerKey() != "xEQP4VVuyrY" {
		t.Errorf("tv.TrailerKey() = %q, want xEQP4VVuyrY", tv.TrailerKey())
	}
	if tv.TrailerURL() != "https://www.youtube.com/watch?v=xEQP4VVuyrY" {
		t.Errorf("tv.TrailerURL() = %q", tv.TrailerURL())
	}
}

func TestVideoResponseShortClipPriority(t *testing.T) {
	tests := []struct {
		name     string
		videos   *VideoResponse
		wantKey  string
		wantType string
	}{
		{
			name:    "nil videos",
			videos:  nil,
			wantKey: "",
		},
		{
			name: "prefers official teaser over clip and ignores full trailer",
			videos: &VideoResponse{
				Results: []Video{
					{Key: "tr1", Site: "YouTube", Type: "Trailer", Official: true},
					{Key: "clip1", Site: "YouTube", Type: "Clip", Official: true},
					{Key: "teaserUnofficial", Site: "YouTube", Type: "Teaser", Official: false},
					{Key: "teaserOfficial", Site: "YouTube", Type: "Teaser", Official: true},
				},
			},
			wantKey:  "teaserOfficial",
			wantType: "Teaser",
		},
		{
			name: "falls back to official clip when no teaser exists",
			videos: &VideoResponse{
				Results: []Video{
					{Key: "tr1", Site: "YouTube", Type: "Trailer", Official: true},
					{Key: "clipUnofficial", Site: "YouTube", Type: "Clip", Official: false},
					{Key: "clipOfficial", Site: "YouTube", Type: "Clip", Official: true},
				},
			},
			wantKey:  "clipOfficial",
			wantType: "Clip",
		},
		{
			name: "returns nil when only full trailer exists",
			videos: &VideoResponse{
				Results: []Video{
					{Key: "tr1", Site: "YouTube", Type: "Trailer", Official: true},
				},
			},
			wantKey: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.videos.ShortClip()
			gotKey, gotType := "", ""
			if got != nil {
				gotKey, gotType = got.Key, got.Type
			}
			if gotKey != tc.wantKey || gotType != tc.wantType {
				t.Errorf("ShortClip() = (%q, %q), want (%q, %q)", gotKey, gotType, tc.wantKey, tc.wantType)
			}
		})
	}

	m := MovieDetails{
		Videos: &VideoResponse{
			Results: []Video{
				{Key: "tr1", Name: "Trailer", Site: "YouTube", Type: "Trailer", Official: true},
				{Key: "ts1", Name: "Official Teaser", Site: "YouTube", Type: "Teaser", Official: true},
				{Key: "cl1", Name: "Scene Clip", Site: "YouTube", Type: "Clip", Official: true},
			},
		},
	}
	if m.ClipKey() != "ts1" || m.ClipType() != "Teaser" {
		t.Errorf("MovieDetails ClipKey/ClipType = (%q, %q), want (ts1, Teaser)", m.ClipKey(), m.ClipType())
	}
	if m.ClipEmbedURL() != "https://www.youtube.com/embed/ts1" {
		t.Errorf("MovieDetails ClipEmbedURL() = %q", m.ClipEmbedURL())
	}
	clips := m.ShortClips()
	if len(clips) != 2 || clips[0].Key != "ts1" || clips[1].Key != "cl1" {
		t.Errorf("ShortClips() = %+v, want [ts1, cl1]", clips)
	}
}

func TestGetVideos(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/movie/27205/videos" {
			_, _ = w.Write([]byte(`{"results":[{"key":"YoHD9XEInc0","site":"YouTube","type":"Trailer","official":true}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := NewClientWithBaseURL("key", srv.URL)
	vids, err := c.GetVideos("movie", 27205)
	if err != nil {
		t.Fatalf("GetVideos() error: %v", err)
	}
	if vids.Trailer() == nil || vids.Trailer().Key != "YoHD9XEInc0" {
		t.Fatalf("unexpected trailer: %+v", vids.Trailer())
	}
	if _, err := c.GetVideos("person", 1); err == nil {
		t.Fatal("expected error for unsupported media type")
	}
}
