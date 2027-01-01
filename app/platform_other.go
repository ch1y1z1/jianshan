//go:build !android

package main

import (
	"os"
	"runtime"

	"github.com/egoist/mygo"
)

const isAndroid = false

func platformPreviewBudget() int64             { return 192 << 20 }
func platformMaxPreviewEdge() int              { return 8192 }
func platformDefaultInfoOpen() bool            { return true }
func platformWorkerCount() int                 { return min(max(runtime.GOMAXPROCS(0), 2), 8) }
func platformQueueCapacities() (int, int, int) { return 128, 32, 48 }
func platformPreloadRadius() int               { return 2 }
func platformEagerFullResolution() bool        { return true }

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
