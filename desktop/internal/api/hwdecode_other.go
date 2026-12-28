//go:build !linux

package api

// ConfigureVideoDecoderEnv is a no-op outside Linux.
func ConfigureVideoDecoderEnv(hwDecode bool) {}
