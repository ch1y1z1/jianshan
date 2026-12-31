package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const pickedExportDirName = "jianshan-picked"

func (a *app) isPicked(path string) bool {
	if path == "" {
		return false
	}
	return a.picked[path]
}

func (a *app) pickedCount() int {
	return len(a.picked)
}

func (a *app) togglePick(path string) {
	if path == "" {
		return
	}
	if a.picked[path] {
		delete(a.picked, path)
	} else {
		a.picked[path] = true
	}
	a.pickedRevSig.Set(a.pickedRevSig.Peek() + 1)
	if len(a.picked) == 0 && a.onlyPickedSig.Peek() {
		a.onlyPickedSig.Set(false)
	}
}

func (a *app) togglePickCurrent() {
	if p, ok := a.selectedPhoto(); ok {
		a.togglePick(p.Path)
	}
}

func (a *app) clearPicks() {
	if len(a.picked) == 0 {
		return
	}
	clear(a.picked)
	a.onlyPickedSig.Set(false)
	a.pickedRevSig.Set(a.pickedRevSig.Peek() + 1)
}

func (a *app) targetActionPaths() []string {
	if len(a.picked) > 0 {
		var out []string
		for _, p := range a.visiblePhotos() {
			if a.picked[p.Path] {
				out = append(out, p.Path)
			}
		}
		if len(out) > 0 {
			return out
		}
		for _, p := range a.photos {
			if a.picked[p.Path] {
				out = append(out, p.Path)
			}
		}
		return out
	}
	if p, ok := a.selectedPhoto(); ok {
		return []string{p.Path}
	}
	return nil
}

func (a *app) exportPickedAsync() {
	if a.exportingSig.Peek() {
		return
	}
	paths := a.targetActionPaths()
	if len(paths) == 0 {
		return
	}
	baseDir := a.dir
	if baseDir == "" {
		baseDir = filepath.Dir(paths[0])
	}
	destDir := filepath.Join(baseDir, pickedExportDirName)
	fallbackDir := platformFallbackExportDir(baseDir)
	a.exportingSig.Set(true)
	win := a.win
	run := func() {
		exported, usedDir, err := exportFilesWithFallback(paths, destDir, fallbackDir)
		finish := func() {
			a.exportingSig.Set(false)
			if err != nil {
				a.setStatus(fmt.Sprintf("导出失败：%v", err), true)
				return
			}
			if usedDir != destDir {
				a.setStatus(fmt.Sprintf("外置卷不可写，已导出 %d 张到 %s", exported, usedDir), false)
				return
			}
			a.setStatus(fmt.Sprintf("已导出 %d 张到 %s/", exported, pickedExportDirName), false)
		}
		if win != nil {
			win.Update(finish)
		} else {
			finish()
		}
	}
	if win != nil {
		go run()
	} else {
		run()
	}
}

func exportFilesWithFallback(paths []string, destDir, fallbackDir string) (int, string, error) {
	exported, err := exportFilesToDir(paths, destDir)
	if err == nil {
		return exported, destDir, nil
	}
	if exported == 0 && fallbackDir != "" && fallbackDir != destDir {
		if fbExported, fbErr := exportFilesToDir(paths, fallbackDir); fbErr == nil {
			return fbExported, fallbackDir, nil
		}
	}
	return exported, destDir, err
}

func (a *app) shareTargetPhotos() {
	paths := a.targetActionPaths()
	if len(paths) == 0 {
		return
	}
	win := a.win
	go func() {
		err := platformShareFiles(win, paths)
		if err != nil && win != nil {
			win.Update(func() {
				a.setStatus(fmt.Sprintf("无法分享：%v", err), true)
			})
		}
	}()
}

func exportFilesToDir(paths []string, destDir string) (int, error) {
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return 0, err
	}
	copied := 0
	for _, src := range paths {
		dst := uniqueDestPath(destDir, filepath.Base(src))
		if err := copyExportFile(src, dst); err != nil {
			return copied, err
		}
		copied++
	}
	return copied, nil
}

func uniqueDestPath(dir, name string) string {
	candidate := filepath.Join(dir, name)
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return candidate
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for n := 2; ; n++ {
		candidate = filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, n, ext))
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
}

func copyExportFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(dst)
		return copyErr
	}
	return closeErr
}
