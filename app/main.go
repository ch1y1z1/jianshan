package main

import (
	_ "embed"
	"encoding/json"
	"log"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"
	_ "github.com/egoist/mygo/locales/zh-Hans"
	"github.com/egoist/mygo/ui"
)

//go:embed mygo.json
var applicationConfig []byte

func main() {
	a := newApp()
	// Packaged builds get their identity from MyGo. Development runs read
	// the same configuration, so a version bump has a single source.
	if !mygo.App.IsPackaged() {
		var info struct {
			Name    string
			Version string
		}
		if err := json.Unmarshal(applicationConfig, &info); err != nil {
			log.Fatal(err)
		}
		mygo.App.SetName(info.Name)
		mygo.App.SetVersion(info.Version)
	}
	mygo.App.SetLocale("zh-Hans")
	a.useUpdater()
	mygo.App.OnMemoryWarning(a.handleMemoryWarning)
	mygo.App.OnActivate(func(bool) { a.onAppActivate() })
	mygo.App.OnQuit(func() {
		a.flushUISettings()
		a.flushCullStore()
	})
	mygo.App.OnSaveState(func() []byte {
		a.flushUISettings()
		a.flushCullStore()
		return nil
	})
	mygo.App.WhenReady(func() {
		platformCleanupShareCache()
		if cacheDir, err := mygo.App.Path(mygo.PathCache); err == nil && cacheDir != "" {
			initThumbDiskCache(filepath.Join(cacheDir, "thumbs"))
		}
		if dir, err := mygo.App.Path(mygo.PathUserData); err == nil {
			a.loadUISettings(filepath.Join(dir, "ui-settings.json"))
			a.initCullStore(filepath.Join(dir, "culling"))
		} else {
			log.Printf("无法获取界面设置目录：%v", err)
		}
		a.setApplicationMenu()
		a.win = mygo.NewWindow(mygo.WindowOptions{
			Title:           "见山",
			Width:           1180,
			Height:          760,
			MinWidth:        760,
			MinHeight:       520,
			TitleBarStyle:   mygo.TitleBarHiddenInset,
			TitleBarHeight:  44,
			BackgroundColor: "#17191b",
			StateKey:        "jianshan.main",
			Content:         ui.View(a.view),
		})
		a.startWorkers()
		a.win.OnClosed(func() {
			a.flushUISettings()
			a.flushCullStore()
			a.cancel()
			close(a.jobs)
			close(a.urgentJobs)
			close(a.preloadJobs)
		})
		if len(os.Args) > 1 {
			if path, err := filepath.Abs(os.Args[1]); err == nil {
				a.loadFolderAsync(path)
			}
		} else if isAndroid && a.lastDir != "" {
			lastDir := a.lastDir
			go func() {
				if isExistingDir(lastDir) && a.win != nil {
					a.win.Update(func() {
						if a.dir == "" && !a.loadingSig.Peek() {
							a.loadFolderAsync(lastDir)
						}
					})
				}
			}()
		}
	})
	mygo.App.OnOpenFile(func(path string) {
		if a.win != nil {
			a.loadFolderAsync(path)
		}
	})
	mygo.App.OnOpenFiles(func(paths []string) {
		if a.win != nil && len(paths) > 0 {
			a.loadFolderAsync(paths[0])
		}
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
