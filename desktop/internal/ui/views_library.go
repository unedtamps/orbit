package ui

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/netimage"
	"github.com/unedtamps/orbit-desktop/internal/api"
	"github.com/unedtamps/orbit-desktop/internal/streamer"
)

func isItemSeeding(item streamer.CacheMeta, st streamer.SeedItemStatus, sum streamer.SeedSummary) bool {
	return st.State == "seeding" ||
		st.State == "paused_leech" ||
		st.State == "queued" ||
		item.SeedForced ||
		(sum.Enabled && item.Complete() && !item.SeedPaused && st.State != "ratio_reached")
}

func isSeedActionActive(st streamer.SeedItemStatus) bool {
	return st.State == "seeding" || st.State == "paused_leech" || st.State == "queued"
}

func formatSeedSummary(seedSum streamer.SeedSummary) (string, ui.Color, bool) {
	if seedSum.ActiveCount == 0 && !seedSum.PausedForLeech && seedSum.TotalUploaded == 0 {
		return "", inkMuted, false
	}
	if seedSum.PausedForLeech {
		return "Seeding paused", inkMuted, true
	}
	if seedSum.ActiveCount > 0 {
		if seedSum.UploadRate > 0 {
			return fmt.Sprintf("↑ %s · %d seeding", formatRate(seedSum.UploadRate), seedSum.ActiveCount), accentGold, true
		}
		return fmt.Sprintf("%d seeding", seedSum.ActiveCount), inkSecondary, true
	}
	return fmt.Sprintf("↑ %s", formatBytes(seedSum.TotalUploaded)), inkMuted, true
}

func filterLibraryItems(items []streamer.CacheMeta, filter string) []streamer.CacheMeta {
	return filterLibraryItemsWithStatus(items, filter, nil)
}

func filterLibraryItemsWithStatus(items []streamer.CacheMeta, filter string, isSeeding func(string) bool) []streamer.CacheMeta {
	switch filter {
	case "saved":
		var out []streamer.CacheMeta
		for _, it := range items {
			if it.Pinned {
				out = append(out, it)
			}
		}
		return out
	case "cached":
		var out []streamer.CacheMeta
		for _, it := range items {
			if !it.Pinned {
				out = append(out, it)
			}
		}
		return out
	case "seeding":
		var out []streamer.CacheMeta
		for _, it := range items {
			if isSeeding != nil && isSeeding(it.InfoHash) {
				out = append(out, it)
			}
		}
		return out
	default:
		return items
	}
}

func (a *App) viewLibrary(c *ui.Context) {
	var sum streamer.CacheSummary
	var seedSum streamer.SeedSummary
	var allItems []streamer.CacheMeta
	var statusByHash map[string]streamer.SeedItemStatus
	var itemByHash map[string]streamer.CacheMeta
	if a.engine != nil {
		sum = a.engine.CacheSummary()
		allItems = a.engine.ListCache()
		seedSum = a.engine.SeedSummary()
		statusByHash = make(map[string]streamer.SeedItemStatus, len(allItems))
		itemByHash = make(map[string]streamer.CacheMeta, len(allItems))
		for _, it := range allItems {
			itemByHash[it.InfoHash] = it
			statusByHash[it.InfoHash] = a.engine.SeedStatus(it.InfoHash)
		}
	}

	filter := a.libraryFilter
	if filter == "" {
		filter = "all"
	}
	items := filterLibraryItemsWithStatus(allItems, filter, func(hash string) bool {
		if itemByHash == nil {
			return false
		}
		it, ok := itemByHash[hash]
		if !ok {
			return false
		}
		return isItemSeeding(it, statusByHash[hash], seedSum)
	})

	ui.Scroll(c).Fill().TrackScroll(&a.libraryScroll).Children(func() {
		ui.Column(c).FillWidth().Padding(36, edgeGutter, 56, edgeGutter).Gap(24).Children(func() {
			// Header row
			ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.End).
				PaddingBottom(14).
				BorderWidth(0, 0, 1, 0).
				BorderColor(borderHairline).
				Children(func() {
					ui.Text(c, "Library").
						FontSize(30).
						FontWeight(700).
						LetterSpacing(-0.5).
						TextColor(inkPrimary)

					ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
						if a.engine != nil {
							if txt, col, ok := formatSeedSummary(seedSum); ok {
								ui.Text(c, txt).
									FontSize(12).
									FontWeight(600).
									TextColor(col).
									FontFeatures("tnum")
							}
						}
						if sum.Enabled {
							ui.Text(c, fmt.Sprintf("%s / %s", formatBytes(sum.UsedBytes), formatBytes(sum.CapBytes))).
								FontSize(12).
								FontWeight(600).
								TextColor(inkSecondary).
								FontFeatures("tnum")
						} else {
							ui.Text(c, "RAM only").
								FontSize(12).
								TextColor(inkMuted)
						}
						if a.engine != nil && (len(allItems) > 0 || sum.UsedBytes > 0) {
							if compactGhostBtn(c, "lib-clear", "Clear Cache", false) {
								_ = a.engine.ClearCache()
							}
						}
					})
				})

			// Filter tabs
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if compactGhostBtn(c, "lib-filter-all", "All", filter == "all") {
					a.libraryFilter = "all"
				}
				if compactGhostBtn(c, "lib-filter-saved", "Saved", filter == "saved") {
					a.libraryFilter = "saved"
				}
				if compactGhostBtn(c, "lib-filter-cached", "Cached", filter == "cached") {
					a.libraryFilter = "cached"
				}
				if compactGhostBtn(c, "lib-filter-seeding", "Seeding", filter == "seeding") {
					a.libraryFilter = "seeding"
				}
			})

			// Empty / disabled states
			if !sum.Enabled && len(allItems) == 0 {
				ui.Column(c).FillWidth().Center().Gap(14).Padding(64, 24).Children(func() {
					ui.Text(c, "Disk cache is off.").FontSize(15).TextColor(inkMuted)
					if editorialBtn(c, "lib-settings", "Settings", false) {
						a.openSettings()
					}
				})
				return
			}
			if len(items) == 0 {
				msg := "No cached titles yet."
				if filter == "seeding" {
					msg = "No seeding titles."
				} else if len(allItems) > 0 {
					if filter == "saved" {
						msg = "No saved titles."
					} else if filter == "cached" {
						msg = "No cached titles."
					}
				}
				ui.Column(c).FillWidth().Center().Padding(64, 24).Children(func() {
					ui.Text(c, msg).FontSize(15).TextColor(inkMuted)
				})
				return
			}

			// Cached item rows
			ui.Column(c).FillWidth().Gap(10).Children(func() {
				for _, entry := range items {
					a.viewLibraryRow(c, entry, statusByHash[entry.InfoHash])
				}
			})
		})
	})
}

func (a *App) viewLibraryRow(c *ui.Context, item streamer.CacheMeta, st streamer.SeedItemStatus) {
	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = strings.TrimSpace(item.FileName)
	}
	if title == "" {
		title = item.InfoHash
	}

	sizeBytes := item.DiskBytes
	if sizeBytes <= 0 {
		sizeBytes = item.BytesCompleted
	}
	pct := item.Percent()
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	complete := item.Complete()

	row := ui.Row(c.Key("lib-"+item.InfoHash)).
		FillWidth().
		Padding(12, 16).
		Gap(16).
		AlignItems(ui.Center).
		Radius(cardRadius)
	hovered := row.Hovered()
	targetBg := bgSurface
	targetBorder := borderHairline
	targetScale := float32(1.0)
	if hovered {
		targetBg = bgSurfaceHover
		targetBorder = borderStrong
		targetScale = 1.04
	}
	bg := row.AnimateColor("bg", targetBg, animHover)
	border := row.AnimateColor("border", targetBorder, animHover)
	posterScale := row.AnimateTo("zoom", targetScale, animHover)

	row.Background(bg).Border(1, border).Children(func() {
		// Poster thumbnail (54x80)
		ui.Box(c).Size(54, 80).Background(bgTrueBlack).Border(1, borderHairline).Radius(cardRadius).Clip().Shrink(0).Children(func() {
			if u := api.PosterURL(item.PosterPath, "w185"); u != "" {
				netimage.Image(c, u, netimage.Options{
					Placeholder: bgTrueBlack,
					Fit:         ui.Cover,
					MaxSide:     240,
				}).Fill().TransformOrigin(0.5, 0.5).Scale(posterScale, posterScale)
			}
		})

		// Title + metadata + optional thin progress bar
		ui.Column(c).Grow(1).Gap(6).Children(func() {
			ui.Text(c, title).
				FontSize(15).
				FontWeight(600).
				TextColor(inkPrimary).
				SingleLine().
				Ellipsis("…")

			ui.Row(c).Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
				if item.Quality != "" {
					tagBadge(c, formatQualityLabel(item.Quality), ui.RGBA(20, 20, 20, 0.9), inkSecondary, borderHairline)
				}
				if item.Pinned {
					ui.Text(c, "Saved").FontSize(11.5).FontWeight(700).TextColor(accentGold)
				} else {
					ui.Text(c, "Cached").FontSize(11.5).TextColor(inkMuted)
				}
				if sizeBytes > 0 {
					ui.Text(c, formatBytes(sizeBytes)).FontSize(11.5).TextColor(inkSecondary).FontFeatures("tnum")
				}
				if complete {
					ui.Text(c, "Ready").FontSize(11.5).FontWeight(600).TextColor(inkPrimary)
				} else {
					ui.Text(c, fmt.Sprintf("%.0f%%", pct)).FontSize(11.5).TextColor(inkMuted).FontFeatures("tnum")
				}
				switch st.State {
				case "seeding":
					label := "Seeding"
					if st.UploadRate > 0 {
						label = fmt.Sprintf("Seeding · ↑ %s", formatRate(st.UploadRate))
					}
					ui.Text(c, label).FontSize(11.5).FontWeight(600).TextColor(accentGold).FontFeatures("tnum")
				case "paused_leech":
					ui.Text(c, "Paused (leech)").FontSize(11.5).TextColor(inkMuted)
				case "queued":
					ui.Text(c, "Queued").FontSize(11.5).TextColor(inkMuted)
				case "ratio_reached":
					ui.Text(c, "Ratio reached").FontSize(11.5).TextColor(inkMuted)
				}
				if st.UploadedBytes > 0 || item.UploadedBytes > 0 {
					ratio := st.Ratio
					if ratio <= 0 {
						ratio = item.SeedRatio()
					}
					ui.Text(c, fmt.Sprintf("R %.2f", ratio)).FontSize(11.5).TextColor(inkSecondary).FontFeatures("tnum")
				}
			})

			if !complete {
				filled := float32(pct)
				rest := float32(100.0 - pct)
				ui.Row(c).FillWidth().MaxWidth(320).Height(2).Background(ui.RGBA(255, 255, 255, 0.12)).Children(func() {
					if filled > 0 {
						ui.Box(c).Height(2).Grow(filled).Background(accentGold)
					}
					if rest > 0 {
						ui.Box(c).Height(2).Grow(rest)
					}
				})
			}
		})

		// Actions
		ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(func() {
			playLabel := "Play"
			if item.ResumeSeconds > 5 {
				playLabel = "Resume"
			}
			if playPrimaryBtn(c, "lib-play-"+item.InfoHash, playLabel) {
				a.playCachedItem(item)
			}

			if complete && a.engine != nil {
				seedActive := isSeedActionActive(st)
				seedLabel := "Seed"
				if seedActive {
					seedLabel = "Pause"
				}
				if compactGhostBtn(c, "lib-seed-"+item.InfoHash, seedLabel, seedActive) {
					_, _ = a.engine.ToggleItemSeed(item.InfoHash)
				}
			}

			keepLabel := "Keep"
			if item.Pinned {
				keepLabel = "Saved"
			}
			if compactGhostBtn(c, "lib-pin-"+item.InfoHash, keepLabel, item.Pinned) && a.engine != nil {
				_ = a.engine.SetPinned(item.InfoHash, !item.Pinned)
			}

			if compactGhostBtn(c, "lib-del-"+item.InfoHash, "Delete", false) && a.engine != nil {
				_ = a.engine.DeleteCacheItem(item.InfoHash)
			}
		})
	})
}
