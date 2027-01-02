//go:build !android

package main

import (
	"os"
	"runtime"

	"github.com/egoist/mygo"
)

const isAndroid = false

func platformDefaultCacheBudgetMB() int   { return 512 }
func platformCacheBudgetOptionsMB() []int { return []int{256, 512, 1024, 2048, 4096} }
func platformPreviewBudget() int64        { return int64(platformDefaultCacheBudgetMB()) << 20 }
func platformMaxPreviewEdge() int         { return 8192 }
func platformDefaultInfoOpen() bool       { return true }
func platformWorkerCount() int            { return min(max(runtime.GOMAXPROCS(0), 2), 8) }
func platformQueueCapacities() (int, int, int) {
	return 128, 32, 48
}
func platformPreloadRadius() int {
	return platformPreloadRadiusForBudgetMB(platformDefaultCacheBudgetMB())
}
func platformPreloadRadiusForBudgetMB(mb int) int {
	switch {
	case mb >= 2048:
		return 6
	case mb >= 1024:
		return 4
	case mb >= 512:
		return 3
	default:
		return 2
	}
}
func platformEagerFullResolution() bool { return true }

func platformDefaultBrowseRoot() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	return "/"
}

func platformStorageVolumes() []storageVolume { return nil }

func platformQuickFolders(_ []storageVolume) []quickFolder { return nil }

func platformFallbackExportDir(_ string) string { return "" }

func platformCheckStoragePermission() (bool, error) { return true, nil }

func platformOpenStorageSettings() error { return nil }

func platformCleanupShareCache() {}

func platformShareFiles(win *mygo.Window, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	if win != nil {
		return win.Share(mygo.ShareOptions{Files: paths})
	}
	return mygo.Share(mygo.ShareOptions{Files: paths})
}
