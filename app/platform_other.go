//go:build !android

package main

import (
	"os"

	"github.com/egoist/mygo"
)

const isAndroid = false

func platformPreviewBudget() int64  { return 192 << 20 }
func platformMaxPreviewEdge() int   { return 8192 }
func platformDefaultInfoOpen() bool { return true }

func platformDefaultBrowseRoot() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	return "/"
}

func platformQuickFolders() []quickFolder { return nil }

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
