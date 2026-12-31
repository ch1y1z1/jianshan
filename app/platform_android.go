//go:build android

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/permissionflow"
)

const isAndroid = true

func platformPreviewBudget() int64 { return 128 << 20 }
func platformMaxPreviewEdge() int  { return 4096 }
func platformDefaultInfoOpen() bool {
	return false
}

func platformDefaultBrowseRoot() string {
	return "/storage/emulated/0"
}

func platformQuickFolders() []quickFolder {
	root := platformDefaultBrowseRoot()
	candidates := []quickFolder{
		{Label: "相机 DCIM", Path: filepath.Join(root, "DCIM", "Camera")},
		{Label: "DCIM", Path: filepath.Join(root, "DCIM")},
		{Label: "图片 Pictures", Path: filepath.Join(root, "Pictures")},
		{Label: "下载 Download", Path: filepath.Join(root, "Download")},
		{Label: "文档 Documents", Path: filepath.Join(root, "Documents")},
		{Label: "内部存储", Path: root},
	}
	var out []quickFolder
	for _, c := range candidates {
		if st, err := os.Stat(c.Path); err == nil && st.IsDir() {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		out = append(out, quickFolder{Label: "内部存储", Path: root})
	}
	return out
}

func platformCheckStoragePermission() (bool, error) {
	st, err := permissionflow.Check(permissionflow.FullDiskAccess)
	if err != nil {
		return false, err
	}
	return st == permissionflow.Granted, nil
}

func platformOpenStorageSettings() error {
	return permissionflow.OpenSettings(permissionflow.FullDiskAccess)
}

func platformCleanupShareCache() {
	if cacheDir, err := mygo.App.Path(mygo.PathCache); err == nil && cacheDir != "" {
		_ = os.RemoveAll(filepath.Join(cacheDir, "share"))
	}
}

// Android's FileProvider in MyGo only exposes app files/cache/external-files
// roots. Stage only the selected files to share inside cacheDir/share so
// sharing photos from /storage/emulated/0 never throws IllegalArgumentException.
func platformShareFiles(_ *mygo.Window, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	cacheDir, err := mygo.App.Path(mygo.PathCache)
	if err != nil || cacheDir == "" {
		return fmt.Errorf("无法获取缓存目录：%w", err)
	}
	stageDir := filepath.Join(cacheDir, "share")
	_ = os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return err
	}
	staged := make([]string, 0, len(paths))
	for _, src := range paths {
		dst := uniqueDestPath(stageDir, filepath.Base(src))
		if err := copyFileRegular(src, dst); err != nil {
			return err
		}
		staged = append(staged, dst)
	}
	return mygo.Share(mygo.ShareOptions{Files: staged})
}

func copyFileRegular(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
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
