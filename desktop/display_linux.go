//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ensureDisplayEnv falls back to the active user's Wayland or X11 socket when
// launched from an embedded terminal or subshell that stripped DISPLAY and
// WAYLAND_DISPLAY.
func ensureDisplayEnv() {
	if os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("DISPLAY") != "" {
		return
	}

	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		candidate := fmt.Sprintf("/run/user/%d", os.Getuid())
		if fi, err := os.Stat(candidate); err == nil && fi.IsDir() {
			runtimeDir = candidate
			_ = os.Setenv("XDG_RUNTIME_DIR", runtimeDir)
		}
	}

	if runtimeDir != "" {
		if matches, err := filepath.Glob(filepath.Join(runtimeDir, "wayland-*")); err == nil {
			sort.Strings(matches)
			for _, m := range matches {
				base := filepath.Base(m)
				if !isWaylandDisplaySocket(base) {
					continue
				}
				if fi, err := os.Stat(m); err == nil && fi.Mode()&os.ModeSocket != 0 {
					_ = os.Setenv("WAYLAND_DISPLAY", base)
					return
				}
			}
		}
	}

	if matches, err := filepath.Glob("/tmp/.X11-unix/X*"); err == nil {
		sort.Strings(matches)
		for _, m := range matches {
			base := filepath.Base(m)
			num := strings.TrimPrefix(base, "X")
			if num == "" {
				continue
			}
			if fi, err := os.Stat(m); err == nil && fi.Mode()&os.ModeSocket != 0 {
				_ = os.Setenv("DISPLAY", ":"+num)
				return
			}
		}
	}
}

func isWaylandDisplaySocket(name string) bool {
	rest, ok := strings.CutPrefix(name, "wayland-")
	if !ok || rest == "" {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			return false
		}
	}
	return true
}
