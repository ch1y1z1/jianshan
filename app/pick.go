package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

const pickedExportDirName = "jianshan-picked"

func (a *app) cullPathSignal(path string) *ui.Signal[uint64] {
	if sig, ok := a.cullPathSigs[path]; ok {
		return sig
	}
	sig := ui.NewSignal(uint64(0))
	a.cullPathSigs[path] = sig
	return sig
}

func (a *app) notifyCullPath(path string) {
	if sig, ok := a.cullPathSigs[path]; ok {
		sig.Set(sig.Peek() + 1)
	}
}

func (a *app) notifyAllCullPaths() {
	for _, sig := range a.cullPathSigs {
		sig.Set(sig.Peek() + 1)
	}
}

func (a *app) initCullStore(dir string) {
	a.cullStore = newCullStore(dir)
}

func (a *app) flushCullStore() {
	if a.cullStore != nil {
		a.cullStore.Flush()
	}
}

func (a *app) isPicked(path string) bool {
	return path != "" && a.picked[path]
}

func (a *app) isRejected(path string) bool {
	return path != "" && a.rejected[path]
}

func (a *app) photoFlag(path string) cullFlag {
	if path == "" {
		return flagNone
	}
	if a.picked[path] {
		return flagPicked
	}
	if a.rejected[path] {
		return flagRejected
	}
	return flagNone
}

func (a *app) photoRating(path string) uint8 {
	if path == "" {
		return 0
	}
	return a.ratings[path]
}

func (a *app) pickedCount() int   { return len(a.picked) }
func (a *app) rejectedCount() int { return len(a.rejected) }

func (a *app) ratedAtLeastCount(minStars uint8) int {
	if minStars == 0 {
		return len(a.photos)
	}
	if minStars > 5 {
		return 0
	}
	n := 0
	for s := minStars; s <= 5; s++ {
		n += a.ratingCounts[s]
	}
	return n
}

func (a *app) hasAnyCullMarks() bool {
	return len(a.picked) > 0 || len(a.rejected) > 0 || len(a.ratings) > 0
}

// snapshotFolderCull walks only the marked maps (O(marked) instead of O(total
// photos)) so rapid culling keystrokes stay constant-time even in 5,000+ photo
// folders.
func (a *app) snapshotFolderCull() map[string]photoCull {
	if !a.hasAnyCullMarks() {
		return nil
	}
	now := time.Now().Unix()
	out := make(map[string]photoCull, max(len(a.picked)+len(a.rejected), len(a.ratings)))
	for path := range a.picked {
		out[filepath.Base(path)] = photoCull{Flag: flagPicked, Rating: a.ratings[path], Updated: now}
	}
	for path := range a.rejected {
		out[filepath.Base(path)] = photoCull{Flag: flagRejected, Rating: a.ratings[path], Updated: now}
	}
	for path, rating := range a.ratings {
		if rating == 0 {
			continue
		}
		name := filepath.Base(path)
		if _, exists := out[name]; !exists {
			out[name] = photoCull{Rating: rating, Updated: now}
		}
	}
	return out
}

func (a *app) persistFolderCull() {
	if a.cullStore == nil || a.dir == "" {
		return
	}
	a.cullStore.ScheduleSave(a.dir, a.snapshotFolderCull())
}

func (a *app) applyLoadedCull(loaded map[string]photoCull) {
	clear(a.picked)
	clear(a.rejected)
	clear(a.ratings)
	a.ratingCounts = [6]int{}
	if len(loaded) == 0 {
		return
	}
	for _, p := range a.photos {
		mark, ok := loaded[p.Name]
		if !ok || mark.isZero() {
			continue
		}
		switch mark.Flag {
		case flagPicked:
			a.picked[p.Path] = true
		case flagRejected:
			a.rejected[p.Path] = true
		}
		if mark.Rating >= 1 && mark.Rating <= 5 {
			a.ratings[p.Path] = mark.Rating
			a.ratingCounts[mark.Rating]++
		}
	}
}

func (a *app) setPhotoFlag(path string, flag cullFlag) {
	if path == "" {
		return
	}
	switch flag {
	case flagPicked:
		delete(a.rejected, path)
		a.picked[path] = true
	case flagRejected:
		delete(a.picked, path)
		a.rejected[path] = true
	default:
		delete(a.picked, path)
		delete(a.rejected, path)
	}
	a.notifyCullPath(path)
	a.pickedRevSig.Set(a.pickedRevSig.Peek() + 1)
	if len(a.picked) == 0 && a.onlyPickedSig.Peek() {
		a.onlyPickedSig.Set(false)
	}
	if len(a.rejected) == 0 && a.onlyRejectedSig.Peek() {
		a.onlyRejectedSig.Set(false)
	}
	a.persistFolderCull()
}

func (a *app) togglePick(path string) {
	if path == "" {
		return
	}
	if a.picked[path] {
		a.setPhotoFlag(path, flagNone)
	} else {
		a.setPhotoFlag(path, flagPicked)
	}
}

func (a *app) toggleReject(path string) {
	if path == "" {
		return
	}
	if a.rejected[path] {
		a.setPhotoFlag(path, flagNone)
	} else {
		a.setPhotoFlag(path, flagRejected)
	}
}

func (a *app) setPhotoRating(path string, rating uint8) {
	if path == "" {
		return
	}
	if rating > 5 {
		rating = 5
	}
	old := a.ratings[path]
	if old == rating {
		return
	}
	if old >= 1 && old <= 5 && a.ratingCounts[old] > 0 {
		a.ratingCounts[old]--
	}
	if rating == 0 {
		delete(a.ratings, path)
	} else {
		a.ratings[path] = rating
		a.ratingCounts[rating]++
	}
	a.notifyCullPath(path)
	a.pickedRevSig.Set(a.pickedRevSig.Peek() + 1)
	a.persistFolderCull()
}

func (a *app) togglePhotoRating(path string, rating uint8) {
	if path == "" {
		return
	}
	if rating > 0 && a.ratings[path] == rating {
		a.setPhotoRating(path, 0)
	} else {
		a.setPhotoRating(path, rating)
	}
}

// advanceAfterCull moves selection to the next photo when auto-advance is
// active (or Shift was held), handling the case where mutating the mark caused
// the current photo to leave the active filter smoothly.
func (a *app) advanceAfterCull(prevItems []photo, prevIdx int) {
	a.navDir = 1
	nextItems := a.visiblePhotos()
	if len(nextItems) == 0 {
		a.selectVisible(nextItems, 0)
		return
	}
	if prevIdx >= 0 && prevIdx+1 < len(prevItems) {
		nextPath := prevItems[prevIdx+1].Path
		if ni := a.visibleIndexForPath(nextItems, nextPath); ni >= 0 {
			a.selectVisible(nextItems, ni)
			return
		}
	}
	a.selectVisible(nextItems, min(max(prevIdx, 0), len(nextItems)-1))
}

func (a *app) togglePickCurrent() {
	a.togglePickCurrentAdvance(false)
}

func (a *app) togglePickCurrentAdvance(forceAdvance bool) {
	p, ok := a.selectedPhoto()
	if !ok {
		return
	}
	prevItems := a.visiblePhotos()
	prevIdx := a.currentVisibleIndex(prevItems)
	wasPicked := a.isPicked(p.Path)
	a.togglePick(p.Path)
	leftVisible := a.visibleIndexForPath(a.visiblePhotos(), p.Path) < 0
	if leftVisible || ((forceAdvance || a.autoAdvanceSig.Peek()) && !wasPicked) {
		a.advanceAfterCull(prevItems, prevIdx)
	}
}

func (a *app) toggleRejectCurrentAdvance(forceAdvance bool) {
	p, ok := a.selectedPhoto()
	if !ok {
		return
	}
	prevItems := a.visiblePhotos()
	prevIdx := a.currentVisibleIndex(prevItems)
	wasRejected := a.isRejected(p.Path)
	a.toggleReject(p.Path)
	leftVisible := a.visibleIndexForPath(a.visiblePhotos(), p.Path) < 0
	if leftVisible || ((forceAdvance || a.autoAdvanceSig.Peek()) && !wasRejected) {
		a.advanceAfterCull(prevItems, prevIdx)
	}
}

func (a *app) clearFlagCurrentAdvance(forceAdvance bool) {
	p, ok := a.selectedPhoto()
	if !ok {
		return
	}
	prevItems := a.visiblePhotos()
	prevIdx := a.currentVisibleIndex(prevItems)
	a.setPhotoFlag(p.Path, flagNone)
	leftVisible := a.visibleIndexForPath(a.visiblePhotos(), p.Path) < 0
	if leftVisible || forceAdvance || a.autoAdvanceSig.Peek() {
		a.advanceAfterCull(prevItems, prevIdx)
	}
}

func (a *app) rateCurrentAdvance(rating uint8, forceAdvance bool) {
	p, ok := a.selectedPhoto()
	if !ok {
		return
	}
	prevItems := a.visiblePhotos()
	prevIdx := a.currentVisibleIndex(prevItems)
	prevRating := a.photoRating(p.Path)
	if rating == 0 {
		a.setPhotoRating(p.Path, 0)
	} else {
		a.togglePhotoRating(p.Path, rating)
	}
	leftVisible := a.visibleIndexForPath(a.visiblePhotos(), p.Path) < 0
	if leftVisible || ((forceAdvance || a.autoAdvanceSig.Peek()) && rating > 0 && prevRating != rating) {
		a.advanceAfterCull(prevItems, prevIdx)
	}
}

func (a *app) setFlagFilter(mode cullFlag) {
	switch mode {
	case flagPicked:
		if a.onlyPickedSig.Peek() {
			a.onlyPickedSig.Set(false)
		} else {
			a.onlyRejectedSig.Set(false)
			a.onlyPickedSig.Set(true)
		}
	case flagRejected:
		if a.onlyRejectedSig.Peek() {
			a.onlyRejectedSig.Set(false)
		} else {
			a.onlyPickedSig.Set(false)
			a.hideRejectedSig.Set(false)
			a.minRatingSig.Set(0)
			a.onlyRejectedSig.Set(true)
		}
	default:
		a.onlyPickedSig.Set(false)
		a.onlyRejectedSig.Set(false)
		a.minRatingSig.Set(0)
		a.hideRejectedSig.Set(false)
	}
}

func (a *app) setMinRatingFilter(minStars int) {
	if minStars < 0 || minStars > 5 {
		minStars = 0
	}
	a.onlyRejectedSig.Set(false)
	a.minRatingSig.Set(minStars)
}

func (a *app) toggleHideRejected() {
	next := !a.hideRejectedSig.Peek()
	if next {
		a.onlyRejectedSig.Set(false)
	}
	a.hideRejectedSig.Set(next)
}

func (a *app) clearPicks() {
	if !a.hasAnyCullMarks() {
		return
	}
	clear(a.picked)
	clear(a.rejected)
	clear(a.ratings)
	a.ratingCounts = [6]int{}
	a.onlyPickedSig.Set(false)
	a.onlyRejectedSig.Set(false)
	a.minRatingSig.Set(0)
	a.hideRejectedSig.Set(false)
	a.notifyAllCullPaths()
	a.pickedRevSig.Set(a.pickedRevSig.Peek() + 1)
	a.persistFolderCull()
	a.flushCullStore()
}

func (a *app) hasActiveCullFilter() bool {
	return a.onlyPickedSig.Peek() || a.onlyRejectedSig.Peek() || a.minRatingSig.Peek() > 0 || (a.hideRejectedSig.Peek() && len(a.rejected) > 0)
}

// batchDragSummary returns the target count and button label with zero slice
// allocations (O(1) when no non-cull filter is active), leaving full path
// slice construction to batchDragPaths only when a drag or export actually starts.
func (a *app) batchDragSummary() (int, string) {
	if a.hasActiveCullFilter() {
		n := len(a.visiblePhotos())
		if n == 0 {
			return 0, ""
		}
		if a.onlyPickedSig.Peek() && a.minRatingSig.Peek() == 0 && !a.hideRejectedSig.Peek() {
			return n, fmt.Sprintf("拖出已选 (%d)", n)
		}
		return n, fmt.Sprintf("拖出筛选 (%d)", n)
	}
	if len(a.picked) == 0 {
		return 0, ""
	}
	if !a.currentFilter().active() {
		n := len(a.picked)
		return n, fmt.Sprintf("拖出已选 (%d)", n)
	}
	n := 0
	for _, p := range a.visiblePhotos() {
		if a.picked[p.Path] {
			n++
		}
	}
	if n == 0 {
		return 0, ""
	}
	return n, fmt.Sprintf("拖出已选 (%d)", n)
}

// batchDragPaths returns the file paths for the top-bar quick drag-out pill:
// active culling filter results take precedence; otherwise visible picked photos.
func (a *app) batchDragPaths() (paths []string, label string) {
	if a.hasActiveCullFilter() {
		vis := a.visiblePhotos()
		if len(vis) == 0 {
			return nil, ""
		}
		out := make([]string, len(vis))
		for i := range vis {
			out[i] = vis[i].Path
		}
		if a.onlyPickedSig.Peek() && a.minRatingSig.Peek() == 0 && !a.hideRejectedSig.Peek() {
			return out, fmt.Sprintf("拖出已选 (%d)", len(out))
		}
		return out, fmt.Sprintf("拖出筛选 (%d)", len(out))
	}
	if len(a.picked) > 0 {
		out := make([]string, 0, len(a.picked))
		for _, p := range a.visiblePhotos() {
			if a.picked[p.Path] {
				out = append(out, p.Path)
			}
		}
		if len(out) > 0 {
			return out, fmt.Sprintf("拖出已选 (%d)", len(out))
		}
	}
	return nil, ""
}

func (a *app) targetActionPaths() []string {
	if paths, _ := a.batchDragPaths(); len(paths) > 0 {
		return paths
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
