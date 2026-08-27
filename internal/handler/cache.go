package handler

import (
	"encoding/base64"
	"strings"
	"sync"
	"time"
)

var resolveCache sync.Map

type cacheEntry struct {
	url       string
	expiresAt time.Time
}

func getCachedMagnet(proxyURL string) (string, bool) {
	if v, ok := resolveCache.Load(proxyURL); ok {
		if e, ok := v.(cacheEntry); ok && time.Now().Before(e.expiresAt) {
			return e.url, true
		}
		resolveCache.Delete(proxyURL)
	}
	return "", false
}

func setCachedMagnet(proxyURL, magnet string) {
	resolveCache.Store(proxyURL, cacheEntry{url: magnet, expiresAt: time.Now().Add(1 * time.Hour)})
}

func tryDecodeMagnetFromPath(path string) string {
	candidates := []string{path}
	padded := path
	switch len(path) % 4 {
	case 2:
		padded += "=="
	case 3:
		padded += "="
	}
	if padded != path {
		candidates = append(candidates, padded)
	}
	for _, cand := range candidates {
		for _, dec := range []func(string) ([]byte, error){
			func(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) },
			func(s string) ([]byte, error) { return base64.RawStdEncoding.DecodeString(s) },
			func(s string) ([]byte, error) { return base64.URLEncoding.DecodeString(s) },
			func(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) },
		} {
			if b, err := dec(cand); err == nil {
				decoded := string(b)
				if strings.HasPrefix(strings.ToLower(decoded), "magnet:?") {
					return decoded
				}
			}
		}
	}
	if strings.HasPrefix(strings.ToLower(path), "magnet:?") {
		return path
	}
	return ""
}
