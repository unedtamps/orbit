package jacket

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

const sampleTorznabXML = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="1.0" xmlns:atom="http://www.w3.org/2005/Atom" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <title>AggregateSearch</title>
    <item>
      <title>Dune.Part.Two.2024.1080p.BluRay.x264</title>
      <guid>https://yts.mx/movies/dune-part-two-2024</guid>
      <jackettindexer id="yts">YTS</jackettindexer>
      <type>public</type>
      <pubDate>Fri, 15 Mar 2024 12:30:00 +0000</pubDate>
      <size>2450000000</size>
      <grabs>512</grabs>
      <files>1</files>
      <description>Great release</description>
      <link>http://localhost:9117/dl/yts/?jackett_apikey=secret&amp;path=abc&amp;file=dune</link>
      <category>2000</category>
      <category>2040</category>
      <tag>freeleech</tag>
      <torznab:attr name="infohash" value="abcdef1234567890abcdef1234567890abcdef12" />
      <torznab:attr name="seeders" value="150" />
      <torznab:attr name="peers" value="180" />
      <torznab:attr name="magneturl" value="magnet:?xt=urn:btih:abcdef1234567890abcdef1234567890abcdef12" />
      <torznab:attr name="imdbid" value="tt15239678" />
      <torznab:attr name="tmdbid" value="693134" />
      <torznab:attr name="downloadvolumefactor" value="0" />
      <torznab:attr name="uploadvolumefactor" value="1" />
      <torznab:attr name="minimumratio" value="1.5" />
      <torznab:attr name="minimumseedtime" value="3600" />
      <torznab:attr name="language" value="en,id" />
      <torznab:attr name="genres" value="Sci-Fi,Adventure" />
    </item>
    <item>
      <title>Severance.S02E01.1080p.WEB-DL</title>
      <guid>urn:uuid:1234</guid>
      <jackettindexer id="thepiratebay">The Pirate Bay</jackettindexer>
      <type>public</type>
      <pubDate>not-a-valid-date</pubDate>
      <size>1073741824</size>
      <files>2</files>
      <link>magnet:?xt=urn:btih:1111111111111111111111111111111111111111</link>
      <category>5000</category>
      <torznab:attr name="seeders" value="notanumber" />
      <torznab:attr name="peers" value="42" />
      <torznab:attr name="season" value="2" />
      <torznab:attr name="episode" value="1" />
    </item>
  </channel>
</rss>`

func TestParseSearchResponse(t *testing.T) {
	results, err := parseSearchResponse([]byte(sampleTorznabXML))
	if err != nil {
		t.Fatalf("parseSearchResponse() unexpected error: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("len(results) = %d, want 2", len(results))
	}

	first := results[0]
	if first.Title != "Dune.Part.Two.2024.1080p.BluRay.x264" {
		t.Errorf("Title = %q", first.Title)
	}
	if first.ID != "https://yts.mx/movies/dune-part-two-2024" {
		t.Errorf("ID = %q", first.ID)
	}
	if first.Tracker != "YTS" || first.TrackerID != "yts" || first.TrackerType != "public" {
		t.Errorf("Tracker fields = (%q, %q, %q)", first.Tracker, first.TrackerID, first.TrackerType)
	}
	if first.Size != 2450000000 || first.Grabs != 512 || first.Files != 1 {
		t.Errorf("Size/Grabs/Files = (%d, %d, %d)", first.Size, first.Grabs, first.Files)
	}
	if first.Seeders != 150 || first.Peers != 180 {
		t.Errorf("Seeders/Peers = (%d, %d), want (150, 180)", first.Seeders, first.Peers)
	}
	if first.InfoHash != "abcdef1234567890abcdef1234567890abcdef12" {
		t.Errorf("InfoHash = %q", first.InfoHash)
	}
	if first.MagnetURI != "magnet:?xt=urn:btih:abcdef1234567890abcdef1234567890abcdef12" {
		t.Errorf("MagnetURI = %q", first.MagnetURI)
	}
	if first.Link != "http://localhost:9117/dl/yts/?jackett_apikey=secret&path=abc&file=dune" {
		t.Errorf("Link = %q", first.Link)
	}
	if !reflect.DeepEqual(first.Categories, []uint{2000, 2040}) {
		t.Errorf("Categories = %v, want [2000 2040]", first.Categories)
	}
	if !reflect.DeepEqual(first.Tags, []string{"freeleech"}) {
		t.Errorf("Tags = %v, want [freeleech]", first.Tags)
	}
	wantDate := time.Date(2024, 3, 15, 12, 30, 0, 0, time.UTC)
	if !first.PublishDate.Equal(wantDate) {
		t.Errorf("PublishDate = %v, want %v", first.PublishDate, wantDate)
	}
	if first.IMDBID != "tt15239678" || first.TMDBID != 693134 {
		t.Errorf("IMDBID/TMDBID = (%q, %d)", first.IMDBID, first.TMDBID)
	}
	if first.MinimumRatio != 1.5 || first.MinimumSeedTime != time.Hour {
		t.Errorf("MinimumRatio/MinimumSeedTime = (%v, %v)", first.MinimumRatio, first.MinimumSeedTime)
	}
	if !reflect.DeepEqual(first.Languages, []string{"en", "id"}) {
		t.Errorf("Languages = %v", first.Languages)
	}
	if !reflect.DeepEqual(first.Genres, []string{"Sci-Fi", "Adventure"}) {
		t.Errorf("Genres = %v", first.Genres)
	}

	second := results[1]
	if second.Seeders != 0 || second.Peers != 42 {
		t.Errorf("second Seeders/Peers = (%d, %d), want (0, 42)", second.Seeders, second.Peers)
	}
	if !second.PublishDate.IsZero() {
		t.Errorf("expected zero PublishDate for invalid date, got %v", second.PublishDate)
	}
	if second.Season != 2 || second.Episode != 1 {
		t.Errorf("Season/Episode = (%d, %d), want (2, 1)", second.Season, second.Episode)
	}
	if second.Languages != nil || second.Genres != nil || second.Subs != nil {
		t.Errorf("expected nil slices for missing attrs, got lang=%v genres=%v subs=%v", second.Languages, second.Genres, second.Subs)
	}
}

func TestParseSearchResponseErrorsAndEdgeCases(t *testing.T) {
	t.Run("torznab error element", func(t *testing.T) {
		xmlBody := `<?xml version="1.0" encoding="UTF-8"?><error code="100" description="Invalid API Key"/>`
		_, err := parseSearchResponse([]byte(xmlBody))
		if err == nil {
			t.Fatal("expected error for Torznab error XML, got nil")
		}
		if !strings.Contains(err.Error(), "100") || !strings.Contains(err.Error(), "Invalid API Key") {
			t.Errorf("unexpected error message: %v", err)
		}
	})

	t.Run("empty channel", func(t *testing.T) {
		xmlBody := `<?xml version="1.0" encoding="UTF-8"?><rss version="1.0"><channel><title>Empty</title></channel></rss>`
		results, err := parseSearchResponse([]byte(xmlBody))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(results) != 0 {
			t.Fatalf("expected 0 results, got %d", len(results))
		}
	})

	t.Run("malformed xml", func(t *testing.T) {
		_, err := parseSearchResponse([]byte(`<rss><channel><item></rss>`))
		if err == nil {
			t.Fatal("expected error for malformed XML, got nil")
		}
	})
}
