package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/netimage"
	"github.com/unedtamps/orbit-desktop/internal/api"
)

// Criterion Channel monochrome cinema + archival ivory palette.
var (
	bgTrueBlack     = ui.RGB(0, 0, 0)       // #000000 (hero editorial matte)
	bgObsidian      = ui.RGB(10, 10, 10)    // #0a0a0a
	bgSurface       = ui.RGB(20, 20, 20)    // #141414
	bgSurfaceHover  = ui.RGB(28, 28, 28)    // #1c1c1c
	bgSurfaceRaised = ui.RGB(34, 34, 34)    // #222222
	borderHairline  = ui.RGB(38, 38, 38)    // #262626
	borderNav       = ui.RGB(27, 27, 27)    // #1b1b1b
	borderStrong    = ui.RGB(62, 62, 62)    // #3e3e3e
	inkPrimary      = ui.RGB(245, 245, 245) // #f5f5f5
	inkSecondary    = ui.RGB(162, 162, 162) // #a2a2a2
	inkMuted        = ui.RGB(128, 128, 128) // #808080
	ctaBg           = ui.RGB(255, 255, 255) // #ffffff
	ctaHoverBg      = ui.RGB(234, 230, 222) // #eae6de (warm alabaster hover)
	ctaPressBg      = ui.RGB(212, 208, 200) // #d4d0c8
	ctaInk          = ui.RGB(10, 10, 10)    // #0a0a0a

	// Archival Ivory contrast band ("The Collection")
	ivoryBg    = ui.RGB(244, 242, 236) // #f4f2ec
	ivoryInk   = ui.RGB(15, 15, 15)    // #0f0f0f
	ivoryMuted = ui.RGB(87, 84, 77)    // #57544d
	ivoryRule  = ui.RGBA(15, 15, 15, 0.16)

	// Editorial accents (zero purple)
	accentGold  = ui.RGB(216, 163, 40) // #d8a328 Criterion warm amber-gold
	accentGreen = ui.RGB(82, 201, 122) // #52c97a
	accentRed   = ui.RGB(224, 90, 90)  // #e05a5a
)

// Shared quiet cinema animation presets.
var (
	animHover = ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut, Oklab: true}
	animFast  = ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut, Oklab: true}
	animSlide = ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseInOut}

	animRouteEnter = ui.ElementTransition{
		Duration: 180 * time.Millisecond,
		Ease:     ui.EaseOut,
		Enter:    &ui.Motion{Opacity: 0, Y: 4},
	}
	animHeroSwap = ui.ElementTransition{
		Duration: 260 * time.Millisecond,
		Ease:     ui.EaseOut,
		Enter:    &ui.Motion{Opacity: 0, Y: 8},
		Exit:     &ui.Motion{Opacity: 0},
	}
	animBackdropSwap = ui.ElementTransition{
		Duration: 360 * time.Millisecond,
		Ease:     ui.EaseInOut,
		Enter:    &ui.Motion{Opacity: 0},
		Exit:     &ui.Motion{Opacity: 0},
	}
	animModalEnter = ui.ElementTransition{
		Duration: 180 * time.Millisecond,
		Ease:     ui.EaseOut,
		Enter:    &ui.Motion{Opacity: 0, Y: 8, Scale: 0.985},
	}
)

const (
	navHeight  float32 = 56
	edgeGutter float32 = 36
	cardRadius float32 = 2
)

// Exact Orbit Criterion Ring mark from static/favicon.svg plus minimal icons.
var orbitMarkSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100">
  <rect x="2" y="2" width="96" height="96" rx="20" fill="#0a0a0a" stroke="#262626" stroke-width="2"/>
  <circle cx="50" cy="50" r="25" fill="none" stroke="#f5f5f5" stroke-width="9.5" stroke-dasharray="131 26.1" stroke-linecap="butt" transform="rotate(29.9 50 50)"/>
  <circle cx="75" cy="50" r="5" fill="#f5f5f5"/>
</svg>`))

// Minimal razor-thin Criterion Channel broken-circle loader arc for frameless cinema buffering.
var criterionLoaderRingSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 48 48" fill="none">
  <circle cx="24" cy="24" r="19" stroke="currentColor" stroke-opacity="0.16" stroke-width="1.8"/>
  <path d="M24 5a19 19 0 1 1-16.45 9.5" stroke="currentColor" stroke-width="1.8" stroke-linecap="butt"/>
</svg>`))

var (
	iconSearchSVG       = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><circle cx="11" cy="11" r="7"/><path d="m20 20-3.8-3.8"/></svg>`))
	iconBackSVG         = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><path d="M19 12H5"/><path d="m11 6-6 6 6 6"/></svg>`))
	iconPlaySVG         = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="currentColor"><path d="M6 4l15 8-15 8z"/></svg>`))
	iconPauseSVG        = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="currentColor"><rect x="6" y="4" width="4" height="16"/><rect x="14" y="4" width="4" height="16"/></svg>`))
	iconVolumeSVG       = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><path d="M11 5L6 9H3v6h3l5 4V5z"/><path d="M15.5 8.5a5 5 0 0 1 0 7"/><path d="M18.5 5.5a9 9 0 0 1 0 13"/></svg>`))
	iconMuteSVG         = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><path d="M11 5L6 9H3v6h3l5 4V5z"/><path d="m16 9 6 6"/><path d="m22 9-6 6"/></svg>`))
	iconFullSVG         = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><path d="M4 9V4h5"/><path d="M20 9V4h-5"/><path d="M4 15v5h5"/><path d="M20 15v5h-5"/></svg>`))
	iconCloseSVG        = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><path d="M6 6l12 12"/><path d="M18 6 6 18"/></svg>`))
	iconSettingsSVG     = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><circle cx="12" cy="12" r="3"/><path d="M12 2v3m0 14v3M2 12h3m14 0h3M4.9 4.9l2.1 2.1m10 10 2.1 2.1M19.1 4.9 17 7M7 17l-2.1 2.1"/></svg>`))
	iconRefreshSVG      = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><path d="M21 12a9 9 0 1 1-2.64-6.36"/><path d="M21 3v6h-6"/></svg>`))
	iconStarSVG         = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="currentColor"><path d="M12 2.5l2.9 6 6.6.9-4.8 4.6 1.2 6.5L12 17.4 6.1 20.5l1.2-6.5-4.8-4.6 6.6-.9z"/></svg>`))
	iconMagnetSVG       = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><path d="M6 3v7a6 6 0 0 0 12 0V3"/><path d="M6 7h4"/><path d="M14 7h4"/></svg>`))
	iconSubtitlesSVG    = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><rect x="3" y="5" width="18" height="14"/><path d="M7 11h4"/><path d="M13 11h4"/><path d="M7 15h6"/><path d="M15 15h2"/></svg>`))
	iconFilesSVG        = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><path d="M4 6h16"/><path d="M4 12h16"/><path d="M4 18h10"/></svg>`))
	iconSeekBackSVG     = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M3 12a9 9 0 1 0 3-6.7L3 8"/><path d="M3 3v5h5"/><path d="M10.5 10.5v5"/><path d="M15 10.5c1.1 0 1.8.8 1.8 2.5s-.7 2.5-1.8 2.5-1.8-.8-1.8-2.5.7-2.5 1.8-2.5z"/></svg>`))
	iconSeekFwdSVG      = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12a9 9 0 1 1-3-6.7L21 8"/><path d="M21 3v5h-5"/><path d="M8.5 10.5v5"/><path d="M13 10.5c1.1 0 1.8.8 1.8 2.5s-.7 2.5-1.8 2.5-1.8-.8-1.8-2.5.7-2.5 1.8-2.5z"/></svg>`))
	iconChevronLeftSVG  = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><path d="m15 6-6 6 6 6"/></svg>`))
	iconChevronRightSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="square"><path d="m9 6 6 6-6 6"/></svg>`))
)

var cachedTheme = buildCriterionTheme()

func buildCriterionTheme() *ui.Theme {
	return &ui.Theme{
		Dark:            true,
		Background:      bgObsidian,
		Surface:         bgSurface,
		SurfaceHover:    bgSurfaceHover,
		SurfacePressed:  bgSurfaceRaised,
		Border:          borderHairline,
		Text:            inkPrimary,
		TextMuted:       inkMuted,
		Accent:          ctaBg,
		AccentHover:     ctaHoverBg,
		AccentPressed:   ctaPressBg,
		AccentText:      ctaInk,
		InactiveAccent:  ui.RGB(180, 180, 180),
		Danger:          accentRed,
		Warning:         accentGold,
		Success:         accentGreen,
		Selection:       ui.RGBA(245, 245, 245, 0.25),
		Focus:           ui.RGBA(245, 245, 245, 0.72),
		FocusRingWidth:  1.5,
		FocusRingOffset: 1,
		Inverse:         inkPrimary,
		InverseText:     bgObsidian,
		Scrollbar:       ui.RGBA(255, 255, 255, 0.22),
		ScrollbarWidth:  6,
		Radius:          cardRadius,
		Spacing:         4,
		FontSize:        13,
	}
}

func eyebrowText(c *ui.Context, label string, onIvory bool) ui.Element {
	col := inkMuted
	if onIvory {
		col = ivoryMuted
	}
	return ui.Text(c, strings.ToUpper(label)).
		FontSize(10).
		FontWeight(700).
		LetterSpacing(2.0).
		TextColor(col).
		SingleLine()
}

func editorialBtn(c *ui.Context, key, label string, primary bool) bool {
	b := ui.ButtonBase(c.Key(key)).
		Padding(9, 18).
		Radius(cardRadius).
		Cursor(ui.CursorPointer).
		Shrink(0)
	if primary {
		targetBg := ctaBg
		if b.Pressed() {
			targetBg = ctaPressBg
		} else if b.Hovered() {
			targetBg = ctaHoverBg
		}
		bg := b.AnimateColor("bg", targetBg, animHover)
		b.Background(bg).Border(1, bg).Children(func() {
			ui.Text(c, strings.ToUpper(label)).
				FontSize(11).
				FontWeight(700).
				LetterSpacing(1.6).
				TextColor(ctaInk).
				SingleLine()
		})
	} else {
		targetBg := ui.Transparent
		targetBorder := borderStrong
		targetFg := inkSecondary
		if b.Pressed() {
			targetBg = bgSurfaceRaised
			targetBorder = inkPrimary
			targetFg = inkPrimary
		} else if b.Hovered() {
			targetBg = ui.RGBA(245, 245, 245, 0.08)
			targetBorder = inkPrimary
			targetFg = inkPrimary
		}
		bg := b.AnimateColor("bg", targetBg, animHover)
		border := b.AnimateColor("border", targetBorder, animHover)
		fg := b.AnimateColor("fg", targetFg, animHover)
		b.Background(bg).Border(1, border).Children(func() {
			ui.Text(c, strings.ToUpper(label)).
				FontSize(11).
				FontWeight(700).
				LetterSpacing(1.5).
				TextColor(fg).
				SingleLine()
		})
	}
	return b.Clicked()
}

func playPrimaryBtn(c *ui.Context, key, label string) bool {
	b := ui.ButtonBase(c.Key(key)).
		Padding(10, 22).
		Gap(8).
		Radius(cardRadius).
		AlignItems(ui.Center).
		Cursor(ui.CursorPointer).
		Shrink(0)
	targetBg := ctaBg
	if b.Pressed() {
		targetBg = ctaPressBg
	} else if b.Hovered() {
		targetBg = ctaHoverBg
	}
	bg := b.AnimateColor("bg", targetBg, animHover)
	b.Background(bg).Border(1, bg).Children(func() {
		ui.Icon(c, iconPlaySVG).FontSize(11.5).TextColor(ctaInk)
		ui.Text(c, strings.ToUpper(label)).
			FontSize(11).
			FontWeight(700).
			LetterSpacing(1.7).
			TextColor(ctaInk).
			SingleLine()
	})
	return b.Clicked()
}

func compactGhostBtn(c *ui.Context, key, label string, active bool) bool {
	b := ui.ButtonBase(c.Key(key)).
		Padding(5, 10).
		Radius(cardRadius).
		Cursor(ui.CursorPointer).
		Shrink(0)
	targetBg := ui.Transparent
	targetBorder := borderHairline
	targetFg := inkSecondary
	if active {
		targetBg = ctaBg
		targetBorder = ctaBg
		targetFg = ctaInk
	} else if b.Hovered() {
		targetBg = ui.RGBA(245, 245, 245, 0.08)
		targetBorder = borderStrong
		targetFg = inkPrimary
	}
	bg := b.AnimateColor("bg", targetBg, animHover)
	border := b.AnimateColor("border", targetBorder, animHover)
	fg := b.AnimateColor("fg", targetFg, animHover)
	b.Background(bg).Border(1, border).Children(func() {
		ui.Text(c, strings.ToUpper(label)).
			FontSize(10).
			FontWeight(700).
			LetterSpacing(1.4).
			TextColor(fg).
			SingleLine()
	})
	return b.Clicked()
}

func seeAllLink(c *ui.Context, key, label string) bool {
	b := ui.ButtonBase(c.Key(key)).
		Padding(4, 2).
		Gap(4).
		AlignItems(ui.Center).
		Cursor(ui.CursorPointer).
		Shrink(0)
	targetFg := inkMuted
	if b.Hovered() {
		targetFg = inkPrimary
	}
	fg := b.AnimateColor("fg", targetFg, animHover)
	shiftX := b.AnimateTo("chevX", func() float32 {
		if b.Hovered() {
			return 2.5
		}
		return 0
	}(), animHover)
	b.Children(func() {
		ui.Text(c, strings.ToUpper(label)).
			FontSize(10).
			FontWeight(700).
			LetterSpacing(1.7).
			TextColor(fg).
			SingleLine()
		ui.Icon(c, iconChevronRightSVG).
			FontSize(11).
			TextColor(fg).
			Translate(shiftX, 0)
	})
	return b.Clicked()
}

func tagBadge(c *ui.Context, label string, bg, fg, border ui.Color) ui.Element {
	return ui.Row(c).
		Padding(2, 7).
		Radius(cardRadius).
		Background(bg).
		Border(1, border).
		Shrink(0).
		AlignItems(ui.Center).
		Children(func() {
			ui.Text(c, strings.ToUpper(label)).
				FontSize(9.5).
				FontWeight(700).
				LetterSpacing(1.1).
				TextColor(fg).
				FontFeatures("tnum").
				SingleLine()
		})
}

// posterCard renders a clean Criterion portrait poster card with unobstructed
// artwork, smooth hover zoom, animated border highlight, and quiet metadata below.
func posterCard(c *ui.Context, key, title, year, mediaTag, imgURL string, rating float64, width float32) bool {
	height := width * 1.5
	card := ui.ButtonBase(c.Key(key)).
		Column().
		Justify(ui.Start).
		AlignItems(ui.Stretch).
		Width(width).
		Gap(8).
		Shrink(0).
		Cursor(ui.CursorPointer).
		FocusRing(true).
		FocusRingColor(inkPrimary)
	hovered := card.Hovered()

	targetBorder := borderHairline
	targetTitle := inkPrimary
	targetScale := float32(1.0)
	if hovered {
		targetBorder = ui.RGB(215, 215, 215)
		targetTitle = ctaBg
		targetScale = 1.035
	}
	border := card.AnimateColor("border", targetBorder, animHover)
	titleCol := card.AnimateColor("title", targetTitle, animHover)
	scale := card.AnimateTo("zoom", targetScale, animHover)

	card.Children(func() {
		ui.Box(c).
			Size(width, height).
			Background(bgSurface).
			Border(1, border).
			Radius(cardRadius).
			Clip().
			Children(func() {
				if imgURL != "" {
					netimage.Image(c, imgURL, netimage.Options{
						Placeholder: bgSurface,
						Fit:         ui.Cover,
						MaxSide:     540,
					}).Fill().TransformOrigin(0.5, 0.5).Scale(scale, scale)
				} else {
					ui.Box(c).Fill().Center().Padding(10).Children(func() {
						ui.Text(c, title).
							FontSize(12).
							FontWeight(600).
							TextColor(inkMuted).
							TextAlign(ui.Center).
							MaxLines(3)
					})
				}
			})
		ui.Column(c).Gap(2).Children(func() {
			ui.Text(c, title).
				FontSize(12.5).
				FontWeight(600).
				TextColor(titleCol).
				SingleLine().
				Ellipsis("…")
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				if year != "" {
					ui.Text(c, year).
						FontSize(11).
						TextColor(inkMuted).
						FontFeatures("tnum").
						SingleLine()
				}
				if mediaTag != "" {
					if year != "" {
						ui.Text(c, "·").FontSize(11).TextColor(inkMuted)
					}
					ui.Text(c, strings.ToUpper(mediaTag)).
						FontSize(9.5).
						FontWeight(700).
						LetterSpacing(1.1).
						TextColor(inkMuted).
						SingleLine()
				}
				if rating > 0 {
					if year != "" || mediaTag != "" {
						ui.Text(c, "·").FontSize(11).TextColor(inkMuted)
					}
					ui.Row(c).Gap(2).AlignItems(ui.Center).Children(func() {
						ui.Icon(c, iconStarSVG).FontSize(8.5).TextColor(accentGold)
						ui.Textf(c, "%.1f", rating).
							FontSize(10.5).
							FontWeight(600).
							TextColor(inkMuted).
							FontFeatures("tnum").
							SingleLine()
					})
				}
			})
		})
	})
	return card.Clicked()
}

// landscapeCard renders a 16:9 editorial Criterion Channel widescreen card with
// zero badge clutter over the frame, smooth hover zoom, and crisp metadata underneath.
func landscapeCard(c *ui.Context, key, title, year, mediaTag, imgURL string, rating float64, width float32) bool {
	height := width * 9 / 16
	card := ui.ButtonBase(c.Key(key)).
		Column().
		Justify(ui.Start).
		AlignItems(ui.Stretch).
		Width(width).
		Gap(9).
		Shrink(0).
		Cursor(ui.CursorPointer).
		FocusRing(true).
		FocusRingColor(inkPrimary)
	hovered := card.Hovered()

	targetBorder := borderHairline
	targetTitle := inkPrimary
	targetScale := float32(1.0)
	if hovered {
		targetBorder = ui.RGB(215, 215, 215)
		targetTitle = ctaBg
		targetScale = 1.03
	}
	border := card.AnimateColor("border", targetBorder, animHover)
	titleCol := card.AnimateColor("title", targetTitle, animHover)
	scale := card.AnimateTo("zoom", targetScale, animHover)

	card.Children(func() {
		ui.Box(c).
			Size(width, height).
			Background(bgSurface).
			Border(1, border).
			Radius(cardRadius).
			Clip().
			Children(func() {
				if imgURL != "" {
					netimage.Image(c, imgURL, netimage.Options{
						Placeholder: bgSurface,
						Fit:         ui.Cover,
						MaxSide:     640,
					}).Fill().TransformOrigin(0.5, 0.5).Scale(scale, scale)
				} else {
					ui.Box(c).Fill().Center().Padding(14).Children(func() {
						ui.Text(c, title).
							FontSize(13).
							FontWeight(600).
							TextColor(inkMuted).
							TextAlign(ui.Center).
							MaxLines(2)
					})
				}
			})
		ui.Column(c).Gap(2).Children(func() {
			ui.Text(c, title).
				FontSize(13).
				FontWeight(600).
				TextColor(titleCol).
				SingleLine().
				Ellipsis("…")
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				if year != "" {
					ui.Text(c, year).
						FontSize(11).
						TextColor(inkMuted).
						FontFeatures("tnum").
						SingleLine()
				}
				if mediaTag != "" {
					if year != "" {
						ui.Text(c, "·").FontSize(11).TextColor(inkMuted)
					}
					ui.Text(c, strings.ToUpper(mediaTag)).
						FontSize(9.5).
						FontWeight(700).
						LetterSpacing(1.1).
						TextColor(inkMuted).
						SingleLine()
				}
				if rating > 0 {
					if year != "" || mediaTag != "" {
						ui.Text(c, "·").FontSize(11).TextColor(inkMuted)
					}
					ui.Row(c).Gap(2).AlignItems(ui.Center).Children(func() {
						ui.Icon(c, iconStarSVG).FontSize(8.5).TextColor(accentGold)
						ui.Textf(c, "%.1f", rating).
							FontSize(10.5).
							FontWeight(600).
							TextColor(inkMuted).
							FontFeatures("tnum").
							SingleLine()
					})
				}
			})
		})
	})
	return card.Clicked()
}

// spineCard renders a numbered archival ivory Criterion Collection spine card.
func spineCard(c *ui.Context, key string, spineNo int, item api.SearchResult, width float32) bool {
	height := width * 1.5
	card := ui.ButtonBase(c.Key(key)).
		Column().
		Justify(ui.Start).
		AlignItems(ui.Stretch).
		Width(width).
		Gap(8).
		Shrink(0).
		Cursor(ui.CursorPointer).
		FocusRing(true).
		FocusRingColor(ivoryInk)
	hovered := card.Hovered()

	targetBorder := ui.RGBA(15, 15, 15, 0.14)
	targetScale := float32(1.0)
	if hovered {
		targetBorder = ivoryInk
		targetScale = 1.035
	}
	borderCol := card.AnimateColor("border", targetBorder, animHover)
	scale := card.AnimateTo("zoom", targetScale, animHover)

	card.Children(func() {
		ui.Row(c).Justify(ui.SpaceBetween).AlignItems(ui.Center).
			PaddingBottom(5).
			BorderWidth(0, 0, 1, 0).
			BorderColor(ivoryRule).
			Children(func() {
				ui.Textf(c, "NO. %03d", spineNo).
					FontSize(10).
					FontWeight(700).
					LetterSpacing(1.6).
					TextColor(ivoryInk).
					FontFeatures("tnum").
					SingleLine()
				if yr := item.DisplayYear(); yr != "" {
					ui.Text(c, yr).
						FontSize(10).
						TextColor(ivoryMuted).
						FontFeatures("tnum").
						SingleLine()
				}
			})
		ui.Box(c).
			Size(width, height).
			Background(ui.RGB(228, 224, 214)).
			Border(1, borderCol).
			Radius(cardRadius).
			Clip().
			Children(func() {
				if u := api.PosterURL(item.PosterPath, "w342"); u != "" {
					netimage.Image(c, u, netimage.Options{
						Placeholder: ui.RGB(228, 224, 214),
						Fit:         ui.Cover,
						MaxSide:     540,
					}).Fill().TransformOrigin(0.5, 0.5).Scale(scale, scale)
				} else {
					ui.Box(c).Fill().Center().Padding(10).Children(func() {
						ui.Text(c, item.DisplayTitle()).
							FontSize(12).
							FontWeight(600).
							TextColor(ivoryMuted).
							TextAlign(ui.Center).
							MaxLines(3)
					})
				}
			})
		ui.Text(c, item.DisplayTitle()).
			FontSize(12.5).
			FontWeight(600).
			TextColor(ivoryInk).
			SingleLine().
			Ellipsis("…")
	})
	return card.Clicked()
}

func formatRuntime(mins int) string {
	if mins <= 0 {
		return ""
	}
	h, m := mins/60, mins%60
	if h == 0 {
		return fmt.Sprintf("%dm", m)
	}
	if m == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh %dm", h, m)
}

func formatDurationClock(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int(d.Round(time.Second) / time.Second)
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func formatRate(bytesPerSec float64) string {
	switch {
	case bytesPerSec >= 1024*1024:
		return fmt.Sprintf("%.1f MB/s", bytesPerSec/(1024*1024))
	case bytesPerSec >= 1024:
		return fmt.Sprintf("%.0f KB/s", bytesPerSec/1024)
	default:
		return fmt.Sprintf("%.0f B/s", bytesPerSec)
	}
}

func formatBytes(b int64) string {
	if b <= 0 {
		return "0 MB"
	}
	const gb = 1024 * 1024 * 1024
	const mb = 1024 * 1024
	if b >= gb {
		return fmt.Sprintf("%.2f GB", float64(b)/float64(gb))
	}
	return fmt.Sprintf("%.1f MB", float64(b)/float64(mb))
}

func formatQualityLabel(q string) string {
	q = strings.TrimSpace(q)
	if q == "" {
		return "HD"
	}
	return strings.ToUpper(q)
}

func isActorResult(r api.SearchResult) bool {
	if r.MediaType != "person" {
		return false
	}
	dept := strings.ToLower(strings.TrimSpace(r.KnownForDepartment))
	return dept == "" || strings.Contains(dept, "act")
}

func isDirectorResult(r api.SearchResult) bool {
	if r.MediaType != "person" {
		return false
	}
	dept := strings.ToLower(strings.TrimSpace(r.KnownForDepartment))
	return strings.Contains(dept, "direct")
}

func filterSearchResults(results []api.SearchResult, tab string) []api.SearchResult {
	switch tab {
	case "movie", "films":
		var out []api.SearchResult
		for _, r := range results {
			if r.MediaType == "movie" {
				out = append(out, r)
			}
		}
		return out
	case "tv", "series":
		var out []api.SearchResult
		for _, r := range results {
			if r.MediaType == "tv" {
				out = append(out, r)
			}
		}
		return out
	case "actors":
		var out []api.SearchResult
		for _, r := range results {
			if isActorResult(r) {
				out = append(out, r)
			}
		}
		return out
	case "directors":
		var out []api.SearchResult
		for _, r := range results {
			if isDirectorResult(r) {
				out = append(out, r)
			}
		}
		return out
	case "artists":
		var out []api.SearchResult
		for _, r := range results {
			if r.MediaType == "person" {
				out = append(out, r)
			}
		}
		return out
	default:
		return results
	}
}

func splitPersonCredits(credits []api.PersonCredit) (films, series []api.PersonCredit) {
	seenMovie := map[int]bool{}
	seenTV := map[int]bool{}
	for _, cr := range credits {
		if cr.MediaType == "tv" {
			if !seenTV[cr.ID] {
				seenTV[cr.ID] = true
				series = append(series, cr)
			}
		} else {
			if !seenMovie[cr.ID] {
				seenMovie[cr.ID] = true
				films = append(films, cr)
			}
		}
	}
	return films, series
}
