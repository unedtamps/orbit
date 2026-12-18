package jacket

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// FetchRequest represents a Torznab search request.
// Exactly one search field should be populated.
type FetchRequest struct {
	Raw   *RawSearch
	Movie *MovieSearch
	TV    *TVSearch
}

// Validate checks that exactly one search type is specified.
func (fr *FetchRequest) Validate() error {
	if fr == nil {
		return fmt.Errorf("empty request")
	}
	var count int
	if fr.Raw != nil {
		count++
	}
	if fr.Movie != nil {
		count++
	}
	if fr.TV != nil {
		count++
	}
	if count == 0 {
		return fmt.Errorf("at least one search type must be specified")
	}
	if count > 1 {
		return fmt.Errorf("only one search type may be used at a time, got %d", count)
	}
	return nil
}

// Values encodes the FetchRequest into Torznab query parameters.
func (fr *FetchRequest) Values() (url.Values, error) {
	if err := fr.Validate(); err != nil {
		return nil, err
	}

	v := url.Values{}
	switch {
	case fr.Raw != nil:
		v.Set("t", "search")
		fr.Raw.encode(v)
	case fr.Movie != nil:
		v.Set("t", "movie")
		fr.Movie.encode(v)
	case fr.TV != nil:
		v.Set("t", "tvsearch")
		fr.TV.encode(v)
	}
	v.Set("extended", "1")
	return v, nil
}

// Trackers returns the tracker IDs explicitly set on the request.
func (fr *FetchRequest) Trackers() []string {
	if fr == nil {
		return nil
	}
	switch {
	case fr.Raw != nil:
		return fr.Raw.Trackers
	case fr.Movie != nil:
		return fr.Movie.Trackers
	case fr.TV != nil:
		return fr.TV.Trackers
	default:
		return nil
	}
}

// RawSearch configures a generic Torznab search (t=search).
type RawSearch struct {
	Query      string
	Trackers   []string
	Categories []uint
}

func NewRawSearch() *RawSearch {
	return &RawSearch{}
}

func (rs *RawSearch) WithQuery(q string) *RawSearch {
	cp := *rs
	cp.Query = q
	return &cp
}

func (rs *RawSearch) WithTrackers(trackers ...string) *RawSearch {
	cp := *rs
	cp.Trackers = append([]string(nil), trackers...)
	return &cp
}

func (rs *RawSearch) WithCategories(categories ...uint) *RawSearch {
	cp := *rs
	cp.Categories = append([]uint(nil), categories...)
	return &cp
}

func (rs *RawSearch) Build() *FetchRequest {
	return &FetchRequest{Raw: rs}
}

func (rs *RawSearch) encode(v url.Values) {
	if rs.Query != "" {
		v.Set("q", rs.Query)
	}
	if len(rs.Categories) > 0 {
		cats := make([]string, len(rs.Categories))
		for i, c := range rs.Categories {
			cats[i] = strconv.FormatUint(uint64(c), 10)
		}
		v.Set("cat", strings.Join(cats, ","))
	}
}

// MovieSearch configures a movie Torznab search (t=movie).
type MovieSearch struct {
	RawSearch
	Year   uint
	Genre  string
	IMDBID string
}

func NewMovieSearch() *MovieSearch {
	return &MovieSearch{}
}

func (ms *MovieSearch) WithQuery(q string) *MovieSearch {
	cp := *ms
	cp.Query = q
	return &cp
}

func (ms *MovieSearch) WithTrackers(trackers ...string) *MovieSearch {
	cp := *ms
	cp.Trackers = append([]string(nil), trackers...)
	return &cp
}

func (ms *MovieSearch) WithCategories(categories ...uint) *MovieSearch {
	cp := *ms
	cp.Categories = append([]uint(nil), categories...)
	return &cp
}

func (ms *MovieSearch) WithYear(year uint) *MovieSearch {
	cp := *ms
	cp.Year = year
	return &cp
}

func (ms *MovieSearch) WithGenre(genre string) *MovieSearch {
	cp := *ms
	cp.Genre = genre
	return &cp
}

func (ms *MovieSearch) WithIMDBID(imdbID string) *MovieSearch {
	cp := *ms
	cp.IMDBID = imdbID
	return &cp
}

func (ms *MovieSearch) Build() *FetchRequest {
	return &FetchRequest{Movie: ms}
}

func (ms *MovieSearch) encode(v url.Values) {
	ms.RawSearch.encode(v)
	if ms.Year != 0 {
		v.Set("year", strconv.FormatUint(uint64(ms.Year), 10))
	}
	if ms.Genre != "" {
		v.Set("genre", ms.Genre)
	}
	if ms.IMDBID != "" {
		v.Set("imdbid", ms.IMDBID)
	}
}

// TVSearch configures a TV Torznab search (t=tvsearch).
type TVSearch struct {
	MovieSearch
	Season  uint
	Episode uint
	TVDBID  uint
	TMDBID  uint
}

func NewTVSearch() *TVSearch {
	return &TVSearch{}
}

func (ts *TVSearch) WithQuery(q string) *TVSearch {
	cp := *ts
	cp.Query = q
	return &cp
}

func (ts *TVSearch) WithTrackers(trackers ...string) *TVSearch {
	cp := *ts
	cp.Trackers = append([]string(nil), trackers...)
	return &cp
}

func (ts *TVSearch) WithCategories(categories ...uint) *TVSearch {
	cp := *ts
	cp.Categories = append([]uint(nil), categories...)
	return &cp
}

func (ts *TVSearch) WithYear(year uint) *TVSearch {
	cp := *ts
	cp.Year = year
	return &cp
}

func (ts *TVSearch) WithGenre(genre string) *TVSearch {
	cp := *ts
	cp.Genre = genre
	return &cp
}

func (ts *TVSearch) WithIMDBID(imdbID string) *TVSearch {
	cp := *ts
	cp.IMDBID = imdbID
	return &cp
}

func (ts *TVSearch) WithSeason(season uint) *TVSearch {
	cp := *ts
	cp.Season = season
	return &cp
}

func (ts *TVSearch) WithEpisode(episode uint) *TVSearch {
	cp := *ts
	cp.Episode = episode
	return &cp
}

func (ts *TVSearch) WithTVDBID(tvdbID uint) *TVSearch {
	cp := *ts
	cp.TVDBID = tvdbID
	return &cp
}

func (ts *TVSearch) WithTMDBID(tmdbID uint) *TVSearch {
	cp := *ts
	cp.TMDBID = tmdbID
	return &cp
}

func (ts *TVSearch) Build() *FetchRequest {
	return &FetchRequest{TV: ts}
}

func (ts *TVSearch) encode(v url.Values) {
	ts.MovieSearch.encode(v)
	if ts.Season != 0 {
		v.Set("season", strconv.FormatUint(uint64(ts.Season), 10))
	}
	if ts.Episode != 0 {
		v.Set("ep", strconv.FormatUint(uint64(ts.Episode), 10))
	}
	if ts.TVDBID != 0 {
		v.Set("tvdbid", strconv.FormatUint(uint64(ts.TVDBID), 10))
	}
	if ts.TMDBID != 0 {
		v.Set("tmdbid", strconv.FormatUint(uint64(ts.TMDBID), 10))
	}
}
