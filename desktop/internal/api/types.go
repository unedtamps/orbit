package api

import (
	"fmt"
	"strings"
)

// TMDBImageBase is the base URL for TMDB image assets.
const TMDBImageBase = "https://image.tmdb.org/t/p"

// Config holds persisted desktop client configuration.
// CacheMaxGB == 0 selects RAM-only 0-disk mode; CacheMaxGB > 0 caps disk cache in GiB.
type Config struct {
	BaseURL             string  `json:"base_url"`
	RingBufferMB        int     `json:"ring_buffer_mb"`
	CacheMaxGB          int     `json:"cache_max_gb"`
	CacheDir            string  `json:"cache_dir,omitempty"`
	PreferRemux         bool    `json:"prefer_remux"`
	PrefetchNextEpisode bool    `json:"prefetch_next_episode"`
	SeedEnabled         bool    `json:"seed_enabled"`     // default false (opt-in)
	MaxUploadKBps       int     `json:"max_upload_kbps"`  // default 1024 (1 MB/s); 0 = unlimited
	MaxSeedRatio        float64 `json:"max_seed_ratio"`   // default 2.0; 0 = unlimited
	MaxActiveSeeds      int     `json:"max_active_seeds"` // default 3
	HardwareDecode      bool    `json:"hardware_decode,omitempty"`
}

func buildTMDBImageURL(path, size, defaultSize string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if size == "" {
		size = defaultSize
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return TMDBImageBase + "/" + size + path
}

// PosterURL builds a full TMDB poster URL. Defaults to size "w342".
func PosterURL(path, size string) string {
	return buildTMDBImageURL(path, size, "w342")
}

// BackdropURL builds a full TMDB backdrop URL. Defaults to size "w1280".
func BackdropURL(path, size string) string {
	return buildTMDBImageURL(path, size, "w1280")
}

// ProfileURL builds a full TMDB profile URL. Defaults to size "w185".
func ProfileURL(path, size string) string {
	return buildTMDBImageURL(path, size, "w185")
}

func extractYear(date string) string {
	date = strings.TrimSpace(date)
	if len(date) >= 4 {
		return date[:4]
	}
	return date
}

// SpotlightItem represents a featured hero item from GET /api/catalog/home.
type SpotlightItem struct {
	ID           int     `json:"id"`
	MediaType    string  `json:"media_type"`
	Title        string  `json:"title"`
	Overview     string  `json:"overview"`
	BackdropPath string  `json:"backdrop_path"`
	ReleaseDate  string  `json:"release_date"`
	VoteAverage  float64 `json:"vote_average"`
	TrailerKey   string  `json:"trailer_key,omitempty"`
}

// SearchResult represents a movie, TV show, or person returned by search and catalog shelves.
type SearchResult struct {
	ID                 int            `json:"id"`
	MediaType          string         `json:"media_type"`
	Title              string         `json:"title"`
	Name               string         `json:"name"`
	Overview           string         `json:"overview"`
	PosterPath         string         `json:"poster_path"`
	BackdropPath       string         `json:"backdrop_path"`
	ProfilePath        string         `json:"profile_path,omitempty"`
	KnownForDepartment string         `json:"known_for_department,omitempty"`
	KnownFor           []SearchResult `json:"known_for,omitempty"`
	ReleaseDate        string         `json:"release_date"`
	FirstAirDate       string         `json:"first_air_date"`
	VoteAverage        float64        `json:"vote_average"`
	VoteCount          int            `json:"vote_count"`
	Popularity         float64        `json:"popularity"`
}

// DisplayTitle returns the movie title or TV/person name.
func (s SearchResult) DisplayTitle() string {
	if s.Title != "" {
		return s.Title
	}
	return s.Name
}

// DisplayYear returns the 4-digit release or first-air year.
func (s SearchResult) DisplayYear() string {
	if s.ReleaseDate != "" {
		return extractYear(s.ReleaseDate)
	}
	return extractYear(s.FirstAirDate)
}

// ShelfPayload represents a curated catalog shelf and its paginated items.
type ShelfPayload struct {
	Slug       string         `json:"slug"`
	Title      string         `json:"title"`
	MediaType  string         `json:"media_type"`
	Page       int            `json:"page"`
	TotalPages int            `json:"total_pages"`
	Items      []SearchResult `json:"items"`
}

// DirectorCard represents a featured auteur card on the home catalog.
type DirectorCard struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	KnownFor     string `json:"known_for"`
	ProfilePath  string `json:"profile_path"`
	BackdropPath string `json:"backdrop_path"`
	FilmCount    int    `json:"film_count"`
	Era          string `json:"era,omitempty"`
}

// HomeCatalogResponse is returned by GET /api/catalog/home.
type HomeCatalogResponse struct {
	Spotlight []SpotlightItem `json:"spotlight"`
	Shelves   []ShelfPayload  `json:"shelves"`
	Directors []DirectorCard  `json:"directors"`
}

// MultiSearchResponse is returned by GET /api/search.
type MultiSearchResponse struct {
	Page         int            `json:"page"`
	TotalPages   int            `json:"total_pages"`
	TotalResults int            `json:"total_results"`
	Results      []SearchResult `json:"results"`
}

// Genre represents a TMDB genre tag.
type Genre struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// CastMember represents a billed cast member in credits.
type CastMember struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Character   string `json:"character"`
	ProfilePath string `json:"profile_path"`
	Order       int    `json:"order"`
}

// CrewMember represents a crew member in credits.
type CrewMember struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Job         string `json:"job"`
	Department  string `json:"department"`
	ProfilePath string `json:"profile_path"`
}

// Credits groups cast and crew lists for a movie or TV series.
type Credits struct {
	Cast []CastMember `json:"cast"`
	Crew []CrewMember `json:"crew"`
}

// MovieDetails is returned by GET /api/movie/{id}.
type MovieDetails struct {
	ID            int      `json:"id"`
	Title         string   `json:"title"`
	OriginalTitle string   `json:"original_title"`
	Tagline       string   `json:"tagline"`
	Overview      string   `json:"overview"`
	PosterPath    string   `json:"poster_path"`
	BackdropPath  string   `json:"backdrop_path"`
	ReleaseDate   string   `json:"release_date"`
	IMDbID        string   `json:"imdb_id"`
	Status        string   `json:"status"`
	Runtime       int      `json:"runtime"`
	VoteAverage   float64  `json:"vote_average"`
	VoteCount     int      `json:"vote_count"`
	Genres        []Genre  `json:"genres"`
	Credits       *Credits `json:"credits,omitempty"`
}

// Director returns the first crew member credited as Director, or nil if unavailable.
func (m MovieDetails) Director() *CrewMember {
	if m.Credits == nil {
		return nil
	}
	for i := range m.Credits.Crew {
		if strings.EqualFold(m.Credits.Crew[i].Job, "Director") {
			return &m.Credits.Crew[i]
		}
	}
	return nil
}

// SeasonSummary represents a brief TV season entry on TVDetails.
type SeasonSummary struct {
	ID           int    `json:"id"`
	SeasonNumber int    `json:"season_number"`
	EpisodeCount int    `json:"episode_count"`
	Name         string `json:"name"`
	Overview     string `json:"overview"`
	PosterPath   string `json:"poster_path"`
	AirDate      string `json:"air_date"`
}

// TVDetails is returned by GET /api/tv/{id}.
type TVDetails struct {
	ID               int             `json:"id"`
	Name             string          `json:"name"`
	OriginalName     string          `json:"original_name"`
	Tagline          string          `json:"tagline"`
	Overview         string          `json:"overview"`
	PosterPath       string          `json:"poster_path"`
	BackdropPath     string          `json:"backdrop_path"`
	FirstAirDate     string          `json:"first_air_date"`
	Status           string          `json:"status"`
	NumberOfSeasons  int             `json:"number_of_seasons"`
	NumberOfEpisodes int             `json:"number_of_episodes"`
	VoteAverage      float64         `json:"vote_average"`
	VoteCount        int             `json:"vote_count"`
	Genres           []Genre         `json:"genres"`
	Seasons          []SeasonSummary `json:"seasons"`
	Credits          *Credits        `json:"credits,omitempty"`
}

// Episode represents a single TV episode returned in SeasonDetails.
type Episode struct {
	ID            int     `json:"id"`
	EpisodeNumber int     `json:"episode_number"`
	SeasonNumber  int     `json:"season_number"`
	Runtime       int     `json:"runtime"`
	Name          string  `json:"name"`
	Overview      string  `json:"overview"`
	StillPath     string  `json:"still_path"`
	AirDate       string  `json:"air_date"`
	VoteAverage   float64 `json:"vote_average"`
}

// SeasonDetails is returned by GET /api/tv/{id}/season/{season}.
type SeasonDetails struct {
	ID           int       `json:"id"`
	SeasonNumber int       `json:"season_number"`
	Name         string    `json:"name"`
	Overview     string    `json:"overview"`
	PosterPath   string    `json:"poster_path"`
	AirDate      string    `json:"air_date"`
	Episodes     []Episode `json:"episodes"`
}

// PersonDetails represents biographical metadata for a cast or crew member.
type PersonDetails struct {
	ID                 int    `json:"id"`
	Name               string `json:"name"`
	Biography          string `json:"biography"`
	Birthday           string `json:"birthday"`
	Deathday           string `json:"deathday,omitempty"`
	PlaceOfBirth       string `json:"place_of_birth"`
	KnownForDepartment string `json:"known_for_department"`
	ProfilePath        string `json:"profile_path"`
}

// PersonCredit represents a single movie or TV credit in a person's filmography.
type PersonCredit struct {
	ID           int     `json:"id"`
	MediaType    string  `json:"media_type"`
	Title        string  `json:"title"`
	Name         string  `json:"name"`
	Character    string  `json:"character,omitempty"`
	Job          string  `json:"job,omitempty"`
	PosterPath   string  `json:"poster_path,omitempty"`
	BackdropPath string  `json:"backdrop_path,omitempty"`
	ReleaseDate  string  `json:"release_date,omitempty"`
	FirstAirDate string  `json:"first_air_date,omitempty"`
	VoteAverage  float64 `json:"vote_average,omitempty"`
	EpisodeCount int     `json:"episode_count,omitempty"`
}

// DisplayTitle returns the credit title or name.
func (p PersonCredit) DisplayTitle() string {
	if p.Title != "" {
		return p.Title
	}
	return p.Name
}

// DisplayYear returns the 4-digit release or first-air year.
func (p PersonCredit) DisplayYear() string {
	if p.ReleaseDate != "" {
		return extractYear(p.ReleaseDate)
	}
	return extractYear(p.FirstAirDate)
}

// PersonResponse is returned by GET /api/person/{id}.
type PersonResponse struct {
	Person    *PersonDetails `json:"person"`
	Acting    []PersonCredit `json:"acting"`
	Directing []PersonCredit `json:"directing"`
	Crew      []PersonCredit `json:"crew"`
}

// DirectorResponse is returned by GET /api/director/{id}.
type DirectorResponse struct {
	Person *PersonDetails `json:"person"`
	Films  []SearchResult `json:"films"`
}

// MagnetResult represents a torrent/magnet release returned by Orbit's magnet endpoints.
type MagnetResult struct {
	ID        string `json:"id,omitempty"`
	InfoHash  string `json:"info_hash,omitempty"`
	Tracker   string `json:"tracker,omitempty"`
	Title     string `json:"title,omitempty"`
	Quality   string `json:"quality,omitempty"`
	PackType  string `json:"pack_type,omitempty"`
	Link      string `json:"link,omitempty"`
	MagnetURI string `json:"magnet_uri,omitempty"`
	Seeders   uint   `json:"seeders,omitempty"`
	Peers     uint   `json:"peers,omitempty"`
	Size      uint64 `json:"size,omitempty"`
}

// FormatSize formats Size in human-readable binary units.
func (m MagnetResult) FormatSize() string {
	if m.Size == 0 {
		return ""
	}
	const (
		kb = 1024.0
		mb = kb * 1024.0
		gb = mb * 1024.0
		tb = gb * 1024.0
	)
	size := float64(m.Size)
	switch {
	case size >= tb:
		return fmt.Sprintf("%.2f TB", size/tb)
	case size >= gb:
		return fmt.Sprintf("%.2f GB", size/gb)
	case size >= mb:
		return fmt.Sprintf("%.1f MB", size/mb)
	case size >= kb:
		return fmt.Sprintf("%.0f KB", size/kb)
	default:
		return fmt.Sprintf("%d B", m.Size)
	}
}

// HasDirectMagnet reports whether the result already carries a magnet URI.
func (m MagnetResult) HasDirectMagnet() bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(m.MagnetURI)), "magnet:?") ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(m.Link)), "magnet:?")
}

// SubtitleItem represents a subtitle track returned by Orbit's subtitle search endpoints.
type SubtitleItem struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Language string `json:"language"`
	Display  string `json:"display"`
	FileName string `json:"file_name,omitempty"`
	VTTURL   string `json:"vtt_url"`
	IsHI     bool   `json:"is_hi"`
}

// SubtitleSearchResponse is returned by movie and episode subtitle search endpoints.
type SubtitleSearchResponse struct {
	Enabled   bool           `json:"enabled"`
	Subtitles []SubtitleItem `json:"subtitles"`
}
