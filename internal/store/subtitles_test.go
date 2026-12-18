package store

import (
	"context"
	"testing"
	"time"

	"github.com/unedtamps/orbit/internal/subtitles"
)

func TestStoreSubtitleSearchAndVTTPersistence(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:) error: %v", err)
	}
	defer s.Close()

	ctx := context.Background()

	// Miss before save
	if _, ok, err := s.GetSubtitleSearch(ctx, 27205, 0, 0, "", 24*time.Hour); err != nil || ok {
		t.Fatalf("expected cache miss, got ok=%v err=%v", ok, err)
	}

	tracks := []subtitles.Track{
		{ID: "en-1", URL: "https://sub.wyzie.io/c/1", Label: "English", Language: "en", Display: "English"},
		{ID: "id-1", URL: "https://sub.wyzie.io/c/2", Label: "Indonesian", Language: "id", Display: "Indonesian"},
	}
	if err := s.SaveSubtitleSearch(ctx, 27205, 0, 0, "", tracks); err != nil {
		t.Fatalf("SaveSubtitleSearch error: %v", err)
	}

	got, ok, err := s.GetSubtitleSearch(ctx, 27205, 0, 0, "", 7*24*time.Hour)
	if err != nil || !ok || len(got) != 2 || got[0].Label != "English" {
		t.Fatalf("GetSubtitleSearch = (%+v, %v, %v)", got, ok, err)
	}

	// VTT persistence
	const vtt = "WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nHello\n"
	if err := s.SaveSubtitleVTT(ctx, "en-1", vtt); err != nil {
		t.Fatalf("SaveSubtitleVTT error: %v", err)
	}
	gotVTT, ok, err := s.GetSubtitleVTT(ctx, "en-1")
	if err != nil || !ok || gotVTT != vtt {
		t.Fatalf("GetSubtitleVTT = (%q, %v, %v)", gotVTT, ok, err)
	}
}
