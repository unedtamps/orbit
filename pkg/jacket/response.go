package jacket

import (
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Result represents a single torrent or release item returned by Jackett's Torznab API.
type Result struct {
	// Tracker metadata
	ID                   string        `json:"id,omitempty"`
	InfoHash             string        `json:"info_hash,omitempty"`
	Tracker              string        `json:"tracker,omitempty"`
	TrackerID            string        `json:"tracker_id,omitempty"`
	TrackerType          string        `json:"tracker_type,omitempty"`
	Grabs                uint          `json:"grabs,omitempty"`
	Peers                uint          `json:"peers,omitempty"`
	Seeders              uint          `json:"seeders,omitempty"`
	DownloadVolumeFactor float32       `json:"download_volume_factor,omitempty"`
	UploadVolumeFactor   float32       `json:"upload_volume_factor,omitempty"`
	MinimumRatio         float32       `json:"minimum_ratio,omitempty"`
	MinimumSeedTime      time.Duration `json:"minimum_seed_time,omitempty" swaggertype:"integer"`
	Tags                 []string      `json:"tags,omitempty"`

	// Links and release metadata
	Title       string    `json:"title,omitempty"`
	Quality     string    `json:"quality,omitempty"`
	PackType    string    `json:"pack_type,omitempty"`
	Description string    `json:"description,omitempty"`
	Categories  []uint    `json:"categories,omitempty"`
	CoverURL    string    `json:"cover_url,omitempty"`
	BackdropURL string    `json:"backdrop_url,omitempty"`
	Link        string    `json:"link,omitempty"`
	MagnetURI   string    `json:"magnet_uri,omitempty"`
	Size        uint64    `json:"size,omitempty"`
	Files       uint      `json:"files,omitempty"`
	PublishDate time.Time `json:"publish_date"`

	// Movie / TV metadata
	IMDBID    string   `json:"imdb_id,omitempty"`
	TVDBID    string   `json:"tvdb_id,omitempty"`
	TMDBID    uint     `json:"tmdb_id,omitempty"`
	TraktID   uint     `json:"trakt_id,omitempty"`
	DoubanID  uint     `json:"douban_id,omitempty"`
	TVMazeID  uint     `json:"tv_maze_id,omitempty"`
	Season    uint     `json:"season,omitempty"`
	Episode   uint     `json:"episode,omitempty"`
	Languages []string `json:"languages,omitempty"`
	Subs      []string `json:"subs,omitempty"`
	Genres    []string `json:"genres,omitempty"`
}

type torznabRSS struct {
	ErrorCode int    `xml:"code,attr"`
	ErrorDesc string `xml:"description,attr"`
	Channel   struct {
		Items []torznabItem `xml:"item"`
	} `xml:"channel"`
}

type torznabItem struct {
	Title          string `xml:"title"`
	GUID           string `xml:"guid"`
	JackettIndexer struct {
		ID   string `xml:"id,attr"`
		Name string `xml:",chardata"`
	} `xml:"jackettindexer"`
	Tags         []string      `xml:"tag"`
	Type         string        `xml:"type"`
	PubDate      string        `xml:"pubDate"`
	Size         uint64        `xml:"size"`
	Grabs        uint          `xml:"grabs"`
	Files        uint          `xml:"files"`
	Description  string        `xml:"description"`
	Link         string        `xml:"link"`
	Categories   []uint        `xml:"category"`
	TorznabAttrs []torznabAttr `xml:"http://torznab.com/schemas/2015/feed attr"`
}

type torznabAttr struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

func parseSearchResponse(data []byte) ([]Result, error) {
	var rss torznabRSS
	if err := xml.Unmarshal(data, &rss); err != nil {
		return nil, fmt.Errorf("unmarshal torznab xml: %w", err)
	}
	if rss.ErrorCode > 0 || rss.ErrorDesc != "" {
		return nil, fmt.Errorf("torznab error %d: %s", rss.ErrorCode, rss.ErrorDesc)
	}

	results := make([]Result, 0, len(rss.Channel.Items))
	for _, item := range rss.Channel.Items {
		results = append(results, item.toResult())
	}
	return results, nil
}

func (i *torznabItem) toResult() Result {
	return Result{
		ID:                   i.GUID,
		InfoHash:             i.attr("infohash"),
		Tracker:              i.JackettIndexer.Name,
		TrackerID:            i.JackettIndexer.ID,
		TrackerType:          i.Type,
		Grabs:                i.Grabs,
		Peers:                parseUint(i.attr("peers")),
		Seeders:              parseUint(i.attr("seeders")),
		DownloadVolumeFactor: parseFloat32(i.attr("downloadvolumefactor")),
		UploadVolumeFactor:   parseFloat32(i.attr("uploadvolumefactor")),
		MinimumRatio:         parseFloat32(i.attr("minimumratio")),
		MinimumSeedTime:      time.Second * time.Duration(parseUint(i.attr("minimumseedtime"))),
		Tags:                 i.Tags,
		Title:                i.Title,
		Description:          i.Description,
		Categories:           i.Categories,
		CoverURL:             i.attr("coverurl"),
		BackdropURL:          i.attr("backdropurl"),
		Link:                 i.Link,
		MagnetURI:            i.attr("magneturl"),
		Size:                 i.Size,
		Files:                i.Files,
		PublishDate:          parsePubDate(i.PubDate),
		IMDBID:               i.attr("imdbid"),
		TVDBID:               i.attr("tvdbid"),
		TMDBID:               parseUint(i.attr("tmdbid")),
		TraktID:              parseUint(i.attr("traktid")),
		DoubanID:             parseUint(i.attr("doubanid")),
		TVMazeID:             parseUint(i.attr("tvmazeid")),
		Season:               parseUint(i.attr("season")),
		Episode:              parseUint(i.attr("episode")),
		Languages:            splitNonEmpty(i.attr("language"), ","),
		Subs:                 splitNonEmpty(i.attr("subs"), ","),
		Genres:               splitNonEmpty(i.attr("genres"), ","),
	}
}

func (i *torznabItem) attr(name string) string {
	for _, a := range i.TorznabAttrs {
		if strings.EqualFold(a.Name, name) {
			return a.Value
		}
	}
	return ""
}

func parseUint(s string) uint {
	if s == "" {
		return 0
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0
	}
	return uint(n)
}

func parseFloat32(s string) float32 {
	if s == "" {
		return 0
	}
	f, err := strconv.ParseFloat(s, 32)
	if err != nil {
		return 0
	}
	return float32(f)
}

func parsePubDate(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC1123Z, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func splitNonEmpty(s, sep string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, sep)
}
