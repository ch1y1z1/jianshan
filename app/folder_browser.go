package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo"
)

type quickFolder struct {
	Label    string
	Path     string
	External bool
}

type folderEntry struct {
	Name string
	Path string
}

// listSubdirsAndPhotoCount reads one directory directly without copying files.
// Hidden entries (starting with '.') are skipped.
func listSubdirsAndPhotoCount(dir string) ([]folderEntry, int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, 0, err
	}
	var subdirs []folderEntry
	photoCount := 0
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if e.IsDir() {
			subdirs = append(subdirs, folderEntry{Name: name, Path: filepath.Join(dir, name)})
			continue
		}
		if supportedExtension(filepath.Ext(name)) {
			photoCount++
		}
	}
	slices.SortFunc(subdirs, func(x, y folderEntry) int {
		return naturalCompare(x.Name, y.Name)
	})
	return subdirs, photoCount, nil
}

func (a *app) openFolderBrowser() {
	a.folderBrowserOpenSig.Set(true)
	a.browseLoadingSig.Set(true)
	a.browseErrSig.Set("")
	a.refreshStoragePermission()
	a.refreshStorageVolumes()

	curDir, lastDir := a.dir, a.lastDir
	win := a.win
	resolve := func() {
		target := curDir
		if target == "" {
			target = lastDir
		}
		if target != "" && !isExistingDir(target) {
			target = ""
		}
		if target == "" {
			root := platformDefaultBrowseRoot()
			dcim := filepath.Join(root, "DCIM")
			if isExistingDir(dcim) {
				target = dcim
			} else {
				target = root
			}
		}
		apply := func() {
			if a.folderBrowserOpenSig.Peek() {
				a.browseFolder(target)
			}
		}
		if win != nil {
			win.Update(apply)
		} else {
			apply()
		}
	}
	if win != nil {
		go resolve()
	} else {
		resolve()
	}
}

func (a *app) refreshStorageVolumes() {
	win := a.win
	run := func() {
		vols := platformStorageVolumes()
		quick := platformQuickFolders(vols)
		apply := func() {
			a.storageVolumesSig.Set(vols)
			a.quickFoldersSig.Set(quick)
		}
		if win != nil {
			win.Update(apply)
		} else {
			apply()
		}
	}
	if win != nil {
		go run()
	} else {
		run()
	}
}

func (a *app) refreshFolderBrowser() {
	a.refreshStoragePermission()
	a.refreshStorageVolumes()
	cur := a.browseDirSig.Peek()
	win := a.win
	resolve := func() {
		dir := cur
		if dir == "" || !isExistingDir(dir) {
			dir = platformDefaultBrowseRoot()
		}
		apply := func() {
			if a.folderBrowserOpenSig.Peek() {
				a.browseFolder(dir)
			}
		}
		if win != nil {
			win.Update(apply)
		} else {
			apply()
		}
	}
	if win != nil {
		go resolve()
	} else {
		resolve()
	}
}

func (a *app) refreshStoragePermission() {
	win := a.win
	run := func() {
		granted, err := platformCheckStoragePermission()
		apply := func() {
			if err != nil {
				a.storageGrantedSig.Set(false)
				return
			}
			a.storageGrantedSig.Set(granted)
			if granted && a.folderBrowserOpenSig.Peek() {
				a.refreshStorageVolumes()
				if dir := a.browseDirSig.Peek(); dir != "" {
					a.browseFolder(dir)
				}
			}
		}
		if win != nil {
			win.Update(apply)
		} else {
			apply()
		}
	}
	if win != nil {
		go run()
	} else {
		run()
	}
}

func (a *app) requestAllFilesAccess() {
	win := a.win
	go func() {
		if err := platformOpenStorageSettings(); err != nil && win != nil {
			win.Update(func() {
				a.setStatus(fmt.Sprintf("无法打开系统权限设置：%v", err), true)
			})
		}
	}()
}

func (a *app) browseFolder(dir string) {
	if dir == "" {
		dir = platformDefaultBrowseRoot()
	}
	dir = filepath.Clean(dir)
	a.browseDirSig.Set(dir)
	a.browseLoadingSig.Set(true)
	a.browseErrSig.Set("")
	win := a.win
	run := func() {
		subdirs, count, err := listSubdirsAndPhotoCount(dir)
		apply := func() {
			if a.browseDirSig.Peek() != dir {
				return
			}
			a.browseLoadingSig.Set(false)
			if err != nil {
				a.browseDirsSig.Set(nil)
				a.browsePhotoCountSig.Set(0)
				a.browseErrSig.Set(err.Error())
				return
			}
			a.browseDirsSig.Set(subdirs)
			a.browsePhotoCountSig.Set(count)
			a.browseErrSig.Set("")
		}
		if win != nil {
			win.Update(apply)
		} else {
			apply()
		}
	}
	if win != nil {
		go run()
	} else {
		run()
	}
}

func (a *app) browseParentFolder() {
	cur := a.browseDirSig.Peek()
	if cur == "" {
		return
	}
	parent := parentFolderFor(cur, isAndroid, platformDefaultBrowseRoot(), a.storageVolumesSig.Peek())
	if parent != "" && parent != cur {
		a.browseFolder(parent)
	}
}

func (a *app) openSystemFilesFallback() {
	if a.dialogOpen || a.win == nil {
		return
	}
	a.dialogOpen = true
	win := a.win
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:   win,
			Title:    "选择图片",
			Multiple: true,
			Filters: []mygo.FileFilter{
				{Name: "图片与 RAW", MIMETypes: []string{"image/*"}, Extensions: []string{"jpg", "jpeg", "png", "webp", "gif", "bmp", "tif", "tiff", "nef", "cr2", "cr3", "arw", "dng", "raf", "orf", "rw2"}},
			},
		})
		win.Update(func() {
			a.dialogOpen = false
			if err != nil {
				a.setStatus(fmt.Sprintf("无法打开系统选择器：%v", err), true)
				return
			}
			if len(paths) > 0 {
				a.folderBrowserOpenSig.Set(false)
				a.loadFolderAsync(paths[0])
			}
		})
	}()
}
