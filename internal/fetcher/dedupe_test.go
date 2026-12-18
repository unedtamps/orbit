package fetcher

import (
	"encoding/base32"
	"encoding/hex"
	"testing"

	"github.com/unedtamps/orbit/pkg/jacket"
)

func TestExtractInfoHash(t *testing.T) {
	rawHex := "224bf45881252643dfc2e71abc7b2660a21c68c4"
	rawBytes, err := hex.DecodeString(rawHex)
	if err != nil {
		t.Fatalf("hex decode: %v", err)
	}
	b32Hash := base32.StdEncoding.EncodeToString(rawBytes)

	tests := []struct {
		name   string
		result jacket.Result
		want   string
	}{
		{
			name:   "uppercase hex in InfoHash",
			result: jacket.Result{InfoHash: "224BF45881252643DFC2E71ABC7B2660A21C68C4"},
			want:   rawHex,
		},
		{
			name:   "base32 in InfoHash normalized to hex",
			result: jacket.Result{InfoHash: b32Hash},
			want:   rawHex,
		},
		{
			name:   "hex btih in MagnetURI",
			result: jacket.Result{MagnetURI: "magnet:?xt=urn:btih:224BF45881252643DFC2E71ABC7B2660A21C68C4&dn=Inception"},
			want:   rawHex,
		},
		{
			name:   "base32 btih in MagnetURI",
			result: jacket.Result{MagnetURI: "magnet:?xt=urn:btih:" + b32Hash + "&dn=Inception"},
			want:   rawHex,
		},
		{
			name:   "magnet in Link",
			result: jacket.Result{Link: "magnet:?xt=urn:btih:224BF45881252643DFC2E71ABC7B2660A21C68C4"},
			want:   rawHex,
		},
		{
			name:   "magnet in ID",
			result: jacket.Result{ID: "magnet:?xt=urn:btih:224BF45881252643DFC2E71ABC7B2660A21C68C4&dn=Test"},
			want:   rawHex,
		},
		{
			name:   "40-char hex path segment in ID URL (TorrentDownload)",
			result: jacket.Result{ID: "https://www.torrentdownload.info/224BF45881252643DFC2E71ABC7B2660A21C68C4/Inception-2010"},
			want:   rawHex,
		},
		{
			name:   "no hash available",
			result: jacket.Result{Title: "Some Movie", ID: "https://example.com/torrent/12345", Link: "/dl/tracker?path=abc"},
			want:   "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractInfoHash(tc.result); got != tc.want {
				t.Errorf("ExtractInfoHash() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDedupeResultsByHashAndMergeMetadata(t *testing.T) {
	rawHex := "2b4fba86244a317b5e607fbff1755cb4d8599281"
	rawBytes, _ := hex.DecodeString(rawHex)
	b32Hash := base32.StdEncoding.EncodeToString(rawBytes)

	input := []jacket.Result{
		{
			Title:     "Inception 2010 1080p BluRay HEVC BONE",
			Tracker:   "TorrentDownload",
			ID:        "https://www.torrentdownload.info/2B4FBA86244A317B5E607FBFF1755CB4D8599281/Inception",
			Link:      "/dl/torrentdownload?path=xyz",
			Seeders:   388,
			Peers:     425,
		},
		{
			Title:     "Inception.2010.1080p.BluRay.HEVC.BONE",
			Tracker:   "The Pirate Bay",
			InfoHash:  "2B4FBA86244A317B5E607FBFF1755CB4D8599281",
			MagnetURI: "magnet:?xt=urn:btih:2B4FBA86244A317B5E607FBFF1755CB4D8599281&dn=Inception",
			Link:      "magnet:?xt=urn:btih:2B4FBA86244A317B5E607FBFF1755CB4D8599281&dn=Inception",
			IMDBID:    "tt1375666",
			Seeders:   210,
			Peers:     240,
		},
		{
			Title:     "Inception 2010 BONE (base32 mirror)",
			Tracker:   "OtherTracker",
			MagnetURI: "magnet:?xt=urn:btih:" + b32Hash,
			Seeders:   100,
			Peers:     120,
		},
		{
			Title:   "No Hash A",
			Link:    "/dl/rutor?path=same",
			Seeders: 10,
		},
		{
			Title:   "No Hash A duplicate link",
			Link:    "/dl/rutor?path=same",
			Seeders: 25,
		},
		{
			Title:   "No Hash B distinct link",
			Link:    "/dl/rutor?path=other",
			Seeders: 15,
		},
	}

	got := DedupeResults(input)
	if len(got) != 3 {
		t.Fatalf("len(got) = %d, want 3; got=%+v", len(got), got)
	}

	// Winner for the 3-way hash collision should keep TorrentDownload's higher seeders (388),
	// populate normalized lowercase InfoHash, and inherit MagnetURI & IMDBID from TPB.
	first := got[0]
	if first.InfoHash != rawHex {
		t.Errorf("first.InfoHash = %q, want %q", first.InfoHash, rawHex)
	}
	if first.Seeders != 388 {
		t.Errorf("first.Seeders = %d, want 388", first.Seeders)
	}
	if first.MagnetURI == "" {
		t.Error("expected winner to inherit MagnetURI from duplicate")
	}
	if first.IMDBID != "tt1375666" {
		t.Errorf("first.IMDBID = %q, want tt1375666", first.IMDBID)
	}

	// Duplicate no-hash link should keep the higher-seeder entry (25).
	if got[1].Seeders != 25 {
		t.Errorf("expected no-hash duplicate link to keep seeders=25, got %d", got[1].Seeders)
	}
}
