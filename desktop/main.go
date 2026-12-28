package main

import (
	"log"
	"os"
	"path/filepath"
	"runtime/debug"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/unedtamps/orbit-desktop/internal/api"
	"github.com/unedtamps/orbit-desktop/internal/diag"
	"github.com/unedtamps/orbit-desktop/internal/streamer"
	orbitui "github.com/unedtamps/orbit-desktop/internal/ui"
)

func main() {
	ensureDisplayEnv()
	debugMode := diag.EnvEnabled(os.Args[1:])
	if err := diag.Init(diag.Options{Enabled: debugMode}); err != nil {
		log.Printf("warning: debug log file unavailable: %v", err)
	}
	diag.Info("app", "starting", "build", diag.BuildStamp(), "debug", debugMode, "log_path", diag.LogPath())

	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(192 << 20)
	}

	cfg := api.LoadConfig()
	api.ConfigureVideoDecoderEnv(cfg.HardwareDecode)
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
		MaxPeersPerTorrent: 32,
		ReadaheadBytes:     20 * 1024 * 1024,
		DHTCachePath:       dhtCachePath,
		Debug:              debugMode,
		Seed: streamer.SeedConfig{
			Enabled:        cfg.SeedEnabled,
			MaxUploadKBps:  cfg.MaxUploadKBps,
			MaxSeedRatio:   cfg.MaxSeedRatio,
			MaxActiveSeeds: cfg.MaxActiveSeeds,
		},
	})
	if err != nil {
		diag.Warn("streamer", "init failed", "err", err)
		log.Printf("warning: streamer engine failed to initialize: %v", err)
	}

	app := orbitui.NewApp(cfg, client, engine)
	diag.RegisterProvider("app", app.DebugSnapshot)

	mygo.App.SetName("Orbit")
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		diag.Info("app", "shutting down")
		app.Shutdown()
		if engine != nil {
			_ = engine.Close()
		}
		_ = diag.Close()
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
