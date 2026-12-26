package main

import (
	"log"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/unedtamps/orbit-desktop/internal/api"
	"github.com/unedtamps/orbit-desktop/internal/streamer"
	orbitui "github.com/unedtamps/orbit-desktop/internal/ui"
)

func main() {
	ensureDisplayEnv()
	cfg := api.LoadConfig()
	if cfg.RingBufferMB <= 0 {
		cfg.RingBufferMB = 48
	}

	var dhtCachePath string
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		dhtCachePath = filepath.Join(dir, "orbit-desktop", "dht_nodes.json")
	}

	cacheDir := cfg.CacheDir
	if cacheDir == "" {
		cacheDir = api.DefaultCacheDir()
	}
	var cacheMaxBytes int64
	if cfg.CacheMaxGB > 0 {
		cacheMaxBytes = int64(cfg.CacheMaxGB) * 1024 * 1024 * 1024
	}

	client := api.NewClient(cfg.BaseURL)
	engine, err := streamer.New(streamer.Options{
		RingBufferBytes:    int64(cfg.RingBufferMB) * 1024 * 1024,
		CacheDir:           cacheDir,
		CacheMaxBytes:      cacheMaxBytes,
		MaxPeersPerTorrent: 48,
		ReadaheadBytes:     20 * 1024 * 1024,
		DHTCachePath:       dhtCachePath,
		Seed: streamer.SeedConfig{
			Enabled:        cfg.SeedEnabled,
			MaxUploadKBps:  cfg.MaxUploadKBps,
			MaxSeedRatio:   cfg.MaxSeedRatio,
			MaxActiveSeeds: cfg.MaxActiveSeeds,
		},
	})
	if err != nil {
		log.Printf("warning: streamer engine failed to initialize: %v", err)
	}

	app := orbitui.NewApp(cfg, client, engine)

	mygo.App.SetName("Orbit")
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		app.Shutdown()
		if engine != nil {
			_ = engine.Close()
		}
	})

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:           "Orbit",
			Width:           1280,
			Height:          800,
			MinWidth:        960,
			MinHeight:       600,
			BackgroundColor: "#0a0a0a",
			StateKey:        "orbit-main",
			Content:         ui.View(app.View),
		})
		app.SetWindow(win)
		app.Start()
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
