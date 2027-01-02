//go:build android

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/ch1y1z1/jianshan/app/internal/storagevolumes"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/permissionflow"
)

const isAndroid = true

func platformDefaultCacheBudgetMB() int          { return 128 }
func platformCacheBudgetOptionsMB() []int        { return []int{64, 128, 256} }
func platformPreviewBudget() int64               { return int64(platformDefaultCacheBudgetMB()) << 20 }
func platformMaxPreviewEdge() int                { return 4096 }
func platformDefaultInfoOpen() bool              { return false }
func platformWorkerCount() int                   { return 1 }
func platformQueueCapacities() (int, int, int)   { return 64, 16, 32 }
func platformPreloadRadius() int                 { return 1 }
func platformPreloadRadiusForBudgetMB(_ int) int { return 1 }
func platformEagerFullResolution() bool          { return false }

func platformDefaultBrowseRoot() string {
	return "/storage/emulated/0"
}

func platformStorageVolumes() []storageVolume {
	var primary []storageVolume
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if vols, err := storagevolumes.List(ctx); err == nil {
		primary = make([]storageVolume, 0, len(vols))
		for _, v := range vols {
			primary = append(primary, storageVolume{
				Path:      v.Path,
				Label:     v.Label,
				UUID:      v.UUID,
				Primary:   v.Primary,
				Removable: v.Removable,
				ReadOnly:  v.ReadOnly,
			})
		}
	}
	var fallback []storageVolume
	if data, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		fallback = parseProcMountInfoVolumes(string(data))
	}
	if len(fallback) == 0 {
		if data, err := os.ReadFile("/proc/mounts"); err == nil {
			fallback = parseProcMountsVolumes(string(data))
		}
	}
	return mergeStorageVolumes(primary, fallback)
}

func platformQuickFolders(volumes []storageVolume) []quickFolder {
	return buildAndroidQuickFolders(platformDefaultBrowseRoot(), volumes, isExistingDir)
}

func platformFallbackExportDir(baseDir string) string {
	root := platformDefaultBrowseRoot()
	clean := path.Clean(baseDir)
	if isWithinSlashRoot(clean, root) {
		return ""
	}
	name := path.Base(clean)
	if name == "" || name == "." || name == "/" {
		name = "external"
	}
	return filepath.Join(root, "Pictures", pickedExportDirName, name)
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
// sharing photos from /storage/emulated/0 or external volumes never throws
// IllegalArgumentException.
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
