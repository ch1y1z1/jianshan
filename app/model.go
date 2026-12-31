package main

import (
	"cmp"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type viewMode uint8

const (
	viewSingle viewMode = iota
	viewGrid
)

type sortMode uint8

const (
	sortName sortMode = iota
	sortModified
	sortSize
	sortType
	sortCaptured
	sortPixels
	sortISO
	sortAperture
	sortShutter
	sortFocal
	sortCamera
)

var sortModes = []sortMode{sortName, sortModified, sortSize, sortType, sortCaptured, sortPixels, sortISO, sortAperture, sortShutter, sortFocal, sortCamera}

func (s sortMode) label() string {
	return []string{"文件名", "修改时间", "文件大小", "文件类型", "拍摄时间", "像素尺寸", "ISO", "光圈", "快门", "焦距", "相机"}[s]
}

func (s sortMode) needsMetadata() bool {
	switch s {
	case sortCaptured, sortPixels, sortISO, sortAperture, sortShutter, sortFocal, sortCamera:
		return true
	}
	return false
}

type metadata struct {
	Camera, Lens, ISO, Shutter, Aperture, FocalLength string
	Captured                                          time.Time
	Width, Height                                     int
	Orientation                                       int
}

type photo struct {
	Path, Name, Ext string
	Size            int64
	Modified        time.Time
	Meta            metadata
	MetaLoaded      bool
}

func (p photo) isRaw() bool       { return rawExtensions[p.Ext] }
func (p photo) typeLabel() string { return strings.TrimPrefix(strings.ToUpper(p.Ext), ".") }

type filterState struct {
	Query, Ext                  string
	MinISO, MaxISO              int
	HasISO, OnlyRaw, OnlyPicked bool
}

func (f filterState) active() bool {
	return strings.TrimSpace(f.Query) != "" || f.Ext != "" || f.HasISO || f.OnlyRaw || f.OnlyPicked
}

func (f filterState) matches(p photo, picked map[string]bool) bool {
	q := strings.ToLower(strings.TrimSpace(f.Query))
	if q != "" && !strings.Contains(strings.ToLower(p.Name), q) {
		return false
	}
	if f.Ext != "" && p.Ext != f.Ext {
		return false
	}
	if f.OnlyRaw && !p.isRaw() {
		return false
	}
	if f.OnlyPicked && !picked[p.Path] {
		return false
	}
	if f.HasISO {
		n := parseISO(p.Meta.ISO)
		if n == 0 || n < f.MinISO || (f.MaxISO > 0 && n > f.MaxISO) {
			return false
		}
	}
	return true
}

type isoRange struct {
	minISO int
	maxISO int
	err    string
}

func parseISORange(minText, maxText string) isoRange {
	minISO, minErr := strconv.Atoi(strings.TrimSpace(minText))
	maxISO, maxErr := strconv.Atoi(strings.TrimSpace(maxText))
	if strings.TrimSpace(minText) == "" {
		minISO, minErr = 0, nil
	}
	if strings.TrimSpace(maxText) == "" {
		maxISO, maxErr = 0, nil
	}
	if minErr != nil || maxErr != nil || minISO < 0 || maxISO < 0 || maxISO > 0 && minISO > maxISO {
		return isoRange{err: "请输入有效的 ISO 范围"}
	}
	return isoRange{minISO: minISO, maxISO: maxISO}
}

func (a *app) currentFilter() filterState {
	iso := parseISORange(a.isoMinTextSig.Peek(), a.isoMaxTextSig.Peek())
	return filterState{
		Query:      a.filterQuerySig.Peek(),
		Ext:        a.filterExtSig.Peek(),
		MinISO:     iso.minISO,
		MaxISO:     iso.maxISO,
		HasISO:     a.filterHasISOSig.Peek(),
		OnlyRaw:    a.filterOnlyRawSig.Peek(),
		OnlyPicked: a.onlyPickedSig.Peek(),
	}
}

func (a *app) trackFilter() filterState {
	iso := parseISORange(a.isoMinTextSig.Get(), a.isoMaxTextSig.Get())
	return filterState{
		Query:      a.filterQuerySig.Get(),
		Ext:        a.filterExtSig.Get(),
		MinISO:     iso.minISO,
		MaxISO:     iso.maxISO,
		HasISO:     a.filterHasISOSig.Get(),
		OnlyRaw:    a.filterOnlyRawSig.Get(),
		OnlyPicked: a.onlyPickedSig.Get(),
	}
}

// visiblePhotosTracked subscribes reactive readers to folder, filter, sort,
// and pick changes, returning the filtered and sorted photo list.
func (a *app) visiblePhotosTracked() []photo {
	photosRev := a.photosRevSig.Get()
	f := a.trackFilter()
	s := a.sortSig.Get()
	desc := a.sortDescSig.Get()
	pickedRev := a.lastPickedRev
	if f.OnlyPicked {
		pickedRev = a.pickedRevSig.Get()
	}
	return a.computeVisible(photosRev, pickedRev, f, s, desc)
}

// Results are rebuilt once when the folder, filter or ordering changes, not
// once per visible GridView cell. Selection stays anchored to the file path.
func (a *app) visiblePhotos() []photo {
	f := a.currentFilter()
	return a.computeVisible(a.photosRevSig.Peek(), a.pickedRevSig.Peek(), f, a.sortSig.Peek(), a.sortDescSig.Peek())
}

func (a *app) computeVisible(photosRev, pickedRev uint64, f filterState, s sortMode, desc bool) []photo {
	pickedChanged := f.OnlyPicked && a.lastPickedRev != pickedRev
	if a.visibleValid && a.lastPhotosRev == photosRev && !pickedChanged && a.lastFilter == f && a.lastSort == s && a.lastDescending == desc {
		return a.visible
	}
	out := make([]photo, 0, len(a.photos))
	for _, p := range a.photos {
		if f.matches(p, a.picked) {
			out = append(out, p)
		}
	}
	a.sortPhotosWith(out, s, desc)
	a.pruneImageCache(out)
	a.visible, a.visibleValid = out, true
	a.lastPhotosRev, a.lastPickedRev = photosRev, pickedRev
	a.lastFilter, a.lastSort, a.lastDescending = f, s, desc
	return out
}

// A filter can remove a large portion of the directory. Drop cached images
// that cannot be shown in the new result. Ready images survive sorting;
// pending work is canceled so the new viewport schedules its requests first.
func (a *app) pruneImageCache(visible []photo) {
	keep := make(map[string]bool, len(visible))
	for _, p := range visible {
		keep[p.Path] = true
	}
	for key, entry := range a.images {
		if !keep[key.path] || entry.pending {
			if entry.cancel != nil {
				entry.cancel()
			}
			delete(a.images, key)
		}
	}
	// All queued requests belong to the previous viewport. Empty the queue
	// now, so a full queue of canceled work cannot prevent a new frame from
	// enqueueing images (canceled workers publish no completion frame).
	a.drainPreviewQueues()
}

// A switch from the grid to one photo makes queued thumbnail work obsolete.
// Running decoders notice cancellation; queued jobs are drained so the next
// high-priority photo request can enter immediately.
func (a *app) cancelPendingThumbnails() {
	for key, entry := range a.images {
		if !key.large && entry.pending {
			if entry.cancel != nil {
				entry.cancel()
			}
			delete(a.images, key)
		}
	}
	a.drainNormalQueue()
}

func (a *app) drainNormalQueue() {
	for {
		select {
		case _, open := <-a.jobs:
			if !open {
				return
			}
		default:
			return
		}
	}
}

func (a *app) drainPreviewQueues() {
	a.drainNormalQueue()
	for {
		select {
		case _, open := <-a.urgentJobs:
			if !open {
				return
			}
		default:
			goto preload
		}
	}

preload:
	for {
		select {
		case _, open := <-a.preloadJobs:
			if !open {
				return
			}
		default:
			return
		}
	}
}

func (a *app) invalidatePhotos() { a.visibleValid = false }

func (a *app) sortPhotosWith(items []photo, sort sortMode, descending bool) {
	slices.SortStableFunc(items, func(x, y photo) int {
		n := 0
		// Missing EXIF values stay at the end in both directions.
		switch sort {
		case sortCaptured:
			if x.Meta.Captured.IsZero() != y.Meta.Captured.IsZero() {
				if x.Meta.Captured.IsZero() {
					return 1
				}
				return -1
			}
			n = x.Meta.Captured.Compare(y.Meta.Captured)
		case sortModified:
			n = x.Modified.Compare(y.Modified)
		case sortSize:
			n = cmp.Compare(x.Size, y.Size)
		case sortType:
			n = strings.Compare(x.Ext, y.Ext)
		case sortCamera:
			if (x.Meta.Camera == "") != (y.Meta.Camera == "") {
				if x.Meta.Camera == "" {
					return 1
				}
				return -1
			}
			n = naturalCompare(x.Meta.Camera, y.Meta.Camera)
		case sortPixels, sortISO, sortAperture, sortShutter, sortFocal:
			xv, yv := sortValue(x, sort), sortValue(y, sort)
			if (xv == 0) != (yv == 0) {
				if xv == 0 {
					return 1
				}
				return -1
			}
			n = cmp.Compare(xv, yv)
		default:
			n = naturalCompare(x.Name, y.Name)
		}
		if n == 0 {
			n = naturalCompare(x.Name, y.Name)
		}
		if n == 0 {
			n = strings.Compare(x.Path, y.Path)
		}
		if descending {
			return -n
		}
		return n
	})
}

func sortValue(p photo, s sortMode) float64 {
	switch s {
	case sortPixels:
		return float64(p.Meta.Width) * float64(p.Meta.Height)
	case sortISO:
		return float64(parseISO(p.Meta.ISO))
	case sortAperture:
		v, _ := strconv.ParseFloat(strings.TrimPrefix(p.Meta.Aperture, "f/"), 64)
		return v
	case sortFocal:
		v, _ := strconv.ParseFloat(strings.TrimSuffix(p.Meta.FocalLength, " mm"), 64)
		return v
	case sortShutter:
		v := strings.TrimSuffix(p.Meta.Shutter, " s")
		if strings.HasPrefix(v, "1/") {
			n, _ := strconv.ParseFloat(v[2:], 64)
			if n > 0 {
				return 1 / n
			}
			return 0
		}
		n, _ := strconv.ParseFloat(v, 64)
		return n
	}
	return 0
}

// Digit runs compare without conversion, so long camera sequence numbers
// cannot overflow: image2 precedes image10, with a stable spelling fallback.
func naturalCompare(x, y string) int {
	a, b := strings.ToLower(x), strings.ToLower(y)
	for i, j := 0, 0; i < len(a) || j < len(b); {
		if i == len(a) {
			return -1
		}
		if j == len(b) {
			return 1
		}
		if isDigit(a[i]) && isDigit(b[j]) {
			ai, bj := i, j
			for i < len(a) && isDigit(a[i]) {
				i++
			}
			for j < len(b) && isDigit(b[j]) {
				j++
			}
			ax, by := strings.TrimLeft(a[ai:i], "0"), strings.TrimLeft(b[bj:j], "0")
			if n := cmp.Compare(len(ax), len(by)); n != 0 {
				return n
			}
			if n := strings.Compare(ax, by); n != 0 {
				return n
			}
		} else {
			if a[i] != b[j] {
				return cmp.Compare(a[i], b[j])
			}
			i++
			j++
		}
	}
	return strings.Compare(x, y)
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func (a *app) selectedPath() string {
	return a.selectedPathSig.Peek()
}

func (a *app) currentVisibleIndex(items []photo) int {
	path := a.selectedPathSig.Peek()
	for i, p := range items {
		if p.Path == path {
			return i
		}
	}
	return -1
}

func (a *app) currentVisibleIndexTracked(items []photo) int {
	path := a.selectedPathSig.Get()
	for i, p := range items {
		if p.Path == path {
			return i
		}
	}
	return -1
}

func (a *app) selectVisible(items []photo, n int) {
	if len(items) == 0 {
		a.selectedPathSig.Set("")
		a.zoomEdgeSig.Set(0)
		return
	}
	n = max(0, min(n, len(items)-1))
	a.selectedPathSig.Set(items[n].Path)
	a.zoomEdgeSig.Set(0)
}

func (a *app) reconcileSelection() {
	items := a.visiblePhotos()
	n := a.currentVisibleIndex(items)
	if n < 0 {
		a.selectVisible(items, 0)
	}
}

func (a *app) selectRelative(delta int) {
	items := a.visiblePhotos()
	if len(items) == 0 {
		return
	}
	n := a.currentVisibleIndex(items)
	if n < 0 {
		n = 0
	}
	a.selectVisible(items, n+delta)
}

func (a *app) selectedPhoto() (photo, bool) {
	path := a.selectedPathSig.Peek()
	if path == "" {
		return photo{}, false
	}
	for _, p := range a.photos {
		if p.Path == path {
			return p, true
		}
	}
	return photo{}, false
}

func (a *app) selectedPhotoTracked() (photo, bool) {
	_ = a.photosRevSig.Get()
	path := a.selectedPathSig.Get()
	if path == "" {
		return photo{}, false
	}
	for _, p := range a.photos {
		if p.Path == path {
			return p, true
		}
	}
	return photo{}, false
}

func (a *app) extensionOptions() []string {
	seen := map[string]bool{}
	for _, p := range a.photos {
		seen[p.Ext] = true
	}
	out := make([]string, 0, len(seen))
	for ext := range seen {
		out = append(out, ext)
	}
	slices.Sort(out)
	return out
}

func (a *app) updateFolderLabel() string {
	dir := a.dirSig.Peek()
	if dir == "" {
		return "打开文件夹"
	}
	return filepath.Base(dir)
}

func (a *app) updateFolderLabelTracked() string {
	dir := a.dirSig.Get()
	if dir == "" {
		return "打开文件夹"
	}
	return filepath.Base(dir)
}

func parseISO(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(strings.ToUpper(s), "ISO")))
	return n
}
