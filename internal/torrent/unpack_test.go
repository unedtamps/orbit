package torrent

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

func bstr(s string) string { return fmt.Sprintf("%d:%s", len(s), s) }
func bint(n int64) string  { return fmt.Sprintf("i%de", n) }

func TestUnpackMultiFileSeasonPack(t *testing.T) {
	// Build a valid multi-file .torrent with 4 files:
	//   idx 0: readme.txt (ignored)
	//   idx 1: Severance.S01E01.1080p.mkv (1.2GB)
	//   idx 2: Sample/Severance.S01E01.sample.mkv (ignored)
	//   idx 3: Severance.S01E02.1080p.mkv (1.4GB)
	file0 := "d" + bstr("length") + bint(512) + bstr("path") + "l" + bstr("readme.txt") + "ee"
	file1 := "d" + bstr("length") + bint(1200000000) + bstr("path") + "l" + bstr("Severance.S01E01.1080p.mkv") + "ee"
	file2 := "d" + bstr("length") + bint(10000000) + bstr("path") + "l" + bstr("Sample") + bstr("Severance.S01E01.sample.mkv") + "ee"
	file3 := "d" + bstr("length") + bint(1400000000) + bstr("path") + "l" + bstr("Severance.S01E02.1080p.mkv") + "ee"

	infoDict := "d" +
		bstr("files") + "l" + file0 + file1 + file2 + file3 + "e" +
		bstr("name") + bstr("Severance.S01.1080p.WEB-DL") +
		bstr("piece length") + bint(262144) +
		bstr("pieces") + bstr(strings.Repeat("x", 20)) +
		"e"

	sum := sha1.Sum([]byte(infoDict))
	wantHash := hex.EncodeToString(sum[:])

	rawTorrent := []byte("d" +
		bstr("announce") + bstr("udp://tracker.opentrackr.org:1337/announce") +
		bstr("info") + infoDict +
		"e")

	episodes, err := UnpackEpisodes(rawTorrent, 1)
	if err != nil {
		t.Fatalf("UnpackEpisodes() error: %v", err)
	}
	if len(episodes) != 2 {
		t.Fatalf("len(episodes) = %d, want 2; got=%+v", len(episodes), episodes)
	}

	ep1 := episodes[0]
	if ep1.Season != 1 || ep1.Episode != 1 || ep1.FileIndex != 1 || ep1.Size != 1200000000 {
		t.Errorf("unexpected ep1: %+v", ep1)
	}
	if ep1.InfoHash != wantHash {
		t.Errorf("ep1.InfoHash = %q, want %q", ep1.InfoHash, wantHash)
	}
	if !strings.Contains(ep1.MagnetURI, "xt=urn:btih:"+wantHash) || !strings.Contains(ep1.MagnetURI, "&so=1") {
		t.Errorf("ep1.MagnetURI missing hash or BEP 53 so=1: %q", ep1.MagnetURI)
	}

	ep2 := episodes[1]
	if ep2.Season != 1 || ep2.Episode != 2 || ep2.FileIndex != 3 || ep2.Size != 1400000000 {
		t.Errorf("unexpected ep2: %+v", ep2)
	}
	if !strings.Contains(ep2.MagnetURI, "&so=3") {
		t.Errorf("ep2.MagnetURI missing BEP 53 so=3: %q", ep2.MagnetURI)
	}
}

func TestUnpackSingleFileCompletePackReturnsNil(t *testing.T) {
	// Single-file torrent (no "files" key, only "length") cannot be unpacked.
	infoDict := "d" +
		bstr("length") + bint(12000000000) +
		bstr("name") + bstr("Severance.S01.Complete.SingleFile.mkv") +
		bstr("piece length") + bint(262144) +
		bstr("pieces") + bstr(strings.Repeat("y", 20)) +
		"e"
	rawTorrent := []byte("d" + bstr("info") + infoDict + "e")

	episodes, err := UnpackEpisodes(rawTorrent, 1)
	if err != nil {
		t.Fatalf("UnpackEpisodes() unexpected error: %v", err)
	}
	if len(episodes) != 0 {
		t.Fatalf("expected 0 unpacked episodes for single-file pack, got %d", len(episodes))
	}
}

func TestUnpackInvalidDataReturnsError(t *testing.T) {
	if _, err := UnpackEpisodes([]byte("<html>not a torrent</html>"), 1); err == nil {
		t.Fatal("expected error for non-bencode payload")
	}
}
