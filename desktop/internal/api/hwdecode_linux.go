//go:build linux

package api

import (
	"os"
	"strings"
)

const disabledGSTRank = "nvav1dec:NONE,nvh265dec:NONE,nvh264dec:NONE,nvvp9dec:NONE,nvvp8dec:NONE,nvmpeg2videodec:NONE,nvmpeg4videodec:NONE,nvmpegvideodec:NONE,nvjpegdec:NONE,cudaconvert:NONE,cudaconvertscale:NONE,cudascale:NONE,cudadownload:NONE,cudaupload:NONE,cudacompositor:NONE"

// orbitManagedGSTRank tracks whether Orbit itself set GST_PLUGIN_FEATURE_RANK.
var orbitManagedGSTRank bool

// ConfigureVideoDecoderEnv sets GST_PLUGIN_FEATURE_RANK before GStreamer
// initializes so NVIDIA CUDA/NVDEC plugins are skipped unless hwDecode (or
// ORBIT_HW_DECODE=1) is enabled. Never overwrites a user-provided
// GST_PLUGIN_FEATURE_RANK value.
func ConfigureVideoDecoderEnv(hwDecode bool) {
	if envBool("ORBIT_HW_DECODE") {
		hwDecode = true
	}

	// Respect a rank value the user provided before Orbit ran.
	if !orbitManagedGSTRank && os.Getenv("GST_PLUGIN_FEATURE_RANK") != "" {
		return
	}

	if hwDecode {
		if orbitManagedGSTRank {
			_ = os.Unsetenv("GST_PLUGIN_FEATURE_RANK")
			orbitManagedGSTRank = false
		}
		return
	}

	_ = os.Setenv("GST_PLUGIN_FEATURE_RANK", disabledGSTRank)
	orbitManagedGSTRank = true
}

func envBool(key string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	return v == "1" || v == "true"
}
