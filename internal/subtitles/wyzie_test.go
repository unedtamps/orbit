package subtitles

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizeTracksOrderAndCap(t *testing.T) {
	raw := []Track{
		{URL: "https://sub.wyzie.io/fr1", Display: "French", Language: "fr", FileName: "fr.vtt"},
		{URL: "https://sub.wyzie.io/en-hi", Display: "English", Language: "en", IsHearingImpaired: true, FileName: "en_hi.vtt"},
		{URL: "https://sub.wyzie.io/id1", Display: "Indonesian", Language: "id", FileName: "id.vtt"},
		{URL: "https://sub.wyzie.io/en1", Display: "English", Language: "en", FileName: "en1.vtt"},
		{URL: "https://sub.wyzie.io/en2", Display: "English", Language: "en", FileName: "en2.vtt"},
		{URL: "https://sub.wyzie.io/en3", Display: "English", Language: "en", FileName: "en3.vtt"},
	}

	got := normalizeTracks(raw)
	// English capped at 3 (non-HI first), then Indonesian, then French -> total 5
	if len(got) != 5 {
		t.Fatalf("expected 5 tracks, got %d: %+v", len(got), got)
	}
	if got[0].Language != "en" || got[0].IsHearingImpaired || got[0].Label != "English" {
		t.Fatalf("expected non-HI English first, got %+v", got[0])
	}
	if got[1].Label != "English #2" {
		t.Fatalf("expected English #2, got %q", got[1].Label)
	}
	if got[3].Language != "id" || got[3].Label != "Indonesian" {
		t.Fatalf("expected Indonesian after English, got %+v", got[3])
	}
	if got[4].Language != "fr" {
		t.Fatalf("expected French last, got %+v", got[4])
	}
}

func TestShiftVTT(t *testing.T) {
	in := `WEBVTT

1
00:00:05.000 --> 00:00:09.000
Too early

2
00:00:08.500 --> 00:00:12.500
Straddles boundary

3
00:01:10.000 --> 00:01:15.250
Normal later cue
`
	shifted := ShiftVTT(in, 10.0)
	if strings.Contains(shifted, "Too early") {
		t.Fatalf("expected cue ending before offset to be dropped: %s", shifted)
	}
	if !strings.Contains(shifted, "00:00:00.000 --> 00:00:02.500\nStraddles boundary") {
		t.Fatalf("expected straddling cue clamped to 0: %s", shifted)
	}
	if !strings.Contains(shifted, "00:01:00.000 --> 00:01:05.250\nNormal later cue") {
		t.Fatalf("expected later cue shifted by 10s: %s", shifted)
	}
}

func TestVTTToSRT(t *testing.T) {
	in := "WEBVTT\n\n00:05.500 --> 00:09.125 align:middle\nHello there\n\n2\n00:01:10.000 --> 00:01:15.250\nSecond line\n"
	srt := VTTToSRT(in)
	want1 := "1\n00:00:05,500 --> 00:00:09,125\nHello there"
	want2 := "2\n00:01:10,000 --> 00:01:15,250\nSecond line"
	if !strings.Contains(srt, want1) || !strings.Contains(srt, want2) {
		t.Fatalf("unexpected SRT output:\n%s", srt)
	}
	if strings.Contains(srt, "WEBVTT") || strings.Contains(srt, "align:middle") {
		t.Fatalf("expected WebVTT header and cue settings stripped:\n%s", srt)
	}
}

func TestClientSearchAndHostValidation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			if r.URL.Query().Get("key") != "test-key" || r.URL.Query().Get("id") != "27205" {
				http.Error(w, "bad query", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`[{"id":"1","url":"` + "http://" + r.Host + `/sub.vtt","display":"English","language":"en","format":"vtt"}]`))
		case "/sub.vtt":
			_, _ = w.Write([]byte("1\n00:00:01,000 --> 00:00:03,000\nHello world"))
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "test-key")
	tracks, err := c.Search(context.Background(), Query{TMDBID: 27205})
	if err != nil || len(tracks) != 1 {
		t.Fatalf("Search failed: tracks=%+v err=%v", tracks, err)
	}

	vtt, err := c.FetchVTT(context.Background(), tracks[0].URL)
	if err != nil {
		t.Fatalf("FetchVTT failed: %v", err)
	}
	if !strings.HasPrefix(vtt, "WEBVTT") || !strings.Contains(vtt, "00:00:01.000 --> 00:00:03.000") {
		t.Fatalf("expected normalized WebVTT, got %q", vtt)
	}

	if _, err := c.FetchVTT(context.Background(), "https://evil.example.com/pwn.vtt"); err == nil {
		t.Fatalf("expected foreign host to be rejected")
	}
}
