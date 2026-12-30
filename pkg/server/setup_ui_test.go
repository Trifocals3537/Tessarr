package server

import (
	"testing"

	"github.com/Trifocals3537/tessarr/internal/config"
)

func TestSetupMountReviewMatchesSavedOptions(t *testing.T) {
	var req SetupCompleteRequest
	req.Mount.MountPath = "/mounted"
	req.Mount.CacheDir = "/cache"
	req.Mount.RcloneBufferSize = "48M"
	for _, backend := range []string{"dfs", "rclone", "external_rclone", "none"} {
		var mount config.Mount
		req.Mount.MountType = backend
		req.applyMount(&mount)
		if string(mount.Type) != backend || (backend != "none" && mount.MountPath != "/mounted") {
			t.Fatalf("incorrect mount for %s", backend)
		}
		if (mount.DFS.CacheDir == "/cache") != (backend == "dfs") ||
			(mount.Rclone.CacheDir == "/cache") != (backend == "rclone") ||
			(mount.Rclone.BufferSize == "48M") != (backend == "rclone") {
			t.Fatalf("wrong backend options for %s", backend)
		}
	}
}
