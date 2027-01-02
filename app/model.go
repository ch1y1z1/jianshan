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
	sortRating
)

var sortModes = []sortMode{sortName, sortModified, sortSize, sortType, sortRating, sortCaptured, sortPixels, sortISO, sortAperture, sortShutter, sortFocal, sortCamera}

func (s sortMode) label() string {
	return []string{"文件名", "修改时间", "文件大小", "文件类型", "拍摄时间", "像素尺寸", "ISO", "光圈", "快门", "焦距", "相机", "星级"}[s]
}

func (s sortMode) needsMetadata() bool {
	switch s {
	case sortCaptured, sortPixels, sortISO, sortAperture, sortShutter, sortFocal, sortCamera:
		return true
	}
	return false
}

func (s sortMode) needsStat() bool {
	return s == sortSize || s == sortModified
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
	StatPending     bool
}

func (p photo) isRaw() bool       { return rawExtensions[p.Ext] }
func (p photo) typeLabel() string { return strings.TrimPrefix(strings.ToUpper(p.Ext), ".") }

type filterState struct {
	Query, Ext                                              string
	MinISO, MaxISO                                          int
	MinRating                                               uint8
	HasISO, OnlyRaw, OnlyPicked, OnlyRejected, HideRejected bool
}

func (f filterState) active() bool {
	return strings.TrimSpace(f.Query) != "" || f.Ext != "" || f.HasISO || f.OnlyRaw || f.OnlyPicked || f.OnlyRejected || f.HideRejected || f.MinRating > 0
}

func (f filterState) needsCullState() bool {
	return f.OnlyPicked || f.OnlyRejected || f.HideRejected || f.MinRating > 0
}

func (f filterState) matches(p photo, picked map[string]bool) bool {
	return f.matchesPrepared(p, picked, nil, nil, strings.ToLower(strings.TrimSpace(f.Query)))
}

func (f filterState) matchesPrepared(p photo, picked, rejected map[string]bool, ratings map[string]uint8, lowerQuery string) bool {
	if lowerQuery != "" && !containsFold(p.Name, lowerQuery) {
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
	if f.OnlyRejected && !rejected[p.Path] {
		return false
	}
	if f.HideRejected && rejected[p.Path] {
		return false
	}
	if f.MinRating > 0 && ratings[p.Path] < f.MinRating {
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

// containsFold checks whether s contains lowerNeedle case-insensitively with
// zero allocations for ASCII strings (nearly all camera filenames).
func containsFold(s, lowerNeedle string) bool {
	if len(lowerNeedle) == 0 {
		return true
	}
	if isASCII(s) && isASCII(lowerNeedle) {
		n := len(lowerNeedle)
		if n > len(s) {
			return false
		}
		first := lowerNeedle[0]
		limit := len(s) - n
		for i := 0; i <= limit; i++ {
			if asciiLower(s[i]) != first {
				continue
			}
			match := true
			for j := 1; j < n; j++ {
				if asciiLower(s[i+j]) != lowerNeedle[j] {
					match = false
					break
				}
			}
			if match {
				return true
			}
		}
		return false
	}
	return strings.Contains(strings.ToLower(s), lowerNeedle)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func asciiLower(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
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
	minR := a.minRatingSig.Peek()
	if minR < 0 || minR > 5 {
		minR = 0
	}
	return filterState{
		Query:        a.filterQuerySig.Peek(),
		Ext:          a.filterExtSig.Peek(),
		MinISO:       iso.minISO,
		MaxISO:       iso.maxISO,
		MinRating:    uint8(minR),
		HasISO:       a.filterHasISOSig.Peek(),
		OnlyRaw:      a.filterOnlyRawSig.Peek(),
		OnlyPicked:   a.onlyPickedSig.Peek(),
		OnlyRejected: a.onlyRejectedSig.Peek(),
		HideRejected: a.hideRejectedSig.Peek(),
	}
}

func (a *app) trackFilter() filterState {
	iso := parseISORange(a.isoMinTextSig.Get(), a.isoMaxTextSig.Get())
	minR := a.minRatingSig.Get()
	if minR < 0 || minR > 5 {
		minR = 0
	}
	return filterState{
		Query:        a.filterQuerySig.Get(),
		Ext:          a.filterExtSig.Get(),
		MinISO:       iso.minISO,
		MaxISO:       iso.maxISO,
		MinRating:    uint8(minR),
		HasISO:       a.filterHasISOSig.Get(),
		OnlyRaw:      a.filterOnlyRawSig.Get(),
		OnlyPicked:   a.onlyPickedSig.Get(),
		OnlyRejected: a.onlyRejectedSig.Get(),
		HideRejected: a.hideRejectedSig.Get(),
	}
}

// visiblePhotosTracked subscribes reactive readers to folder, filter, sort,
// and culling changes, returning the filtered and sorted photo list.
func (a *app) visiblePhotosTracked() []photo {
	photosRev := a.photosRevSig.Get()
	f := a.trackFilter()
	s := a.sortSig.Get()
	desc := a.sortDescSig.Get()
	pickedRev := a.lastPickedRev
	if f.needsCullState() || s == sortRating {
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
	cullChanged := (f.needsCullState() || s == sortRating) && a.lastPickedRev != pickedRev
	if a.visibleValid && a.lastPhotosRev == photosRev && !cullChanged && a.lastFilter == f && a.lastSort == s && a.lastDescending == desc {
		return a.visible
	}
	var out []photo
	if !f.active() {
		out = make([]photo, len(a.photos))
		copy(out, a.photos)
	} else {
		lowerQuery := strings.ToLower(strings.TrimSpace(f.Query))
		out = make([]photo, 0, len(a.photos))
		for _, p := range a.photos {
			if f.matchesPrepared(p, a.picked, a.rejected, a.ratings, lowerQuery) {
				out = append(out, p)
			}
		}
	}
	a.sortPhotosWith(out, s, desc)
	visIdx := make(map[string]int, len(out))
	for i := range out {
		visIdx[out[i].Path] = i
	}
	sameVisibleOrder := a.lastFolderGen == a.folderGen && len(out) == len(a.visible)
	if sameVisibleOrder {
		for i := range out {
			if out[i].Path != a.visible[i].Path {
				sameVisibleOrder = false
				break
			}
		}
	}
	metadataOnlyRefresh := a.lastFolderGen == a.folderGen && !cullChanged && a.lastFilter == f && a.lastSort == s && a.lastDescending == desc
	if !sameVisibleOrder {
		a.pruneImageCache(out, visIdx, metadataOnlyRefresh)
	}
	a.visible, a.visibleIndex, a.visibleValid = out, visIdx, true
	a.lastFolderGen = a.folderGen
	a.lastPhotosRev, a.lastPickedRev = photosRev, pickedRev
	a.lastFilter, a.lastSort, a.lastDescending = f, s, desc
	return out
}

// A filter can remove a large portion of the directory. Drop cached images
// that cannot be shown in the new result. Ready images survive sorting;
// when metadata batches arrive for the same folder/filter/sort, keep in-flight
// decodes for still-visible photos alive instead of thrashing worker queues.
func (a *app) pruneImageCache(visible []photo, visibleIdx map[string]int, metadataOnlyRefresh bool) {
	if !metadataOnlyRefresh {
		// Move any queue-full dropped paths that remain in the new visible set
		// into pendingWakePaths before draining queues so in-viewport cells retry.
		for path := range a.droppedPaths {
			if _, keep := visibleIdx[path]; keep {
				a.pendingWakePaths[path] = struct{}{}
			}
			delete(a.droppedPaths, path)
		}
	} else {
		for path := range a.droppedPaths {
			if _, keep := visibleIdx[path]; !keep {
				delete(a.droppedPaths, path)
			}
		}
	}
	if len(a.images) > 0 {
		a.ensureImageIndex()
		for key, entry := range a.images {
			_, keep := visibleIdx[key.path]
			if !keep {
				if entry.cancel != nil {
					entry.cancel()
				}
				a.deleteImage(key)
			} else if !metadataOnlyRefresh && entry.pending {
				if entry.cancel != nil {
					entry.cancel()
				}
				a.deleteImage(key)
				// Re-wake reused in-viewport cells on AfterFrame so they
				// re-enqueue after the old queue is drained (avoiding writes
				// inside reactive reads).
				a.pendingWakePaths[key.path] = struct{}{}
			}
		}
	}
	if !metadataOnlyRefresh {
		// Always drain stale queued jobs even when a.images is already empty
		// (e.g. immediately after a folder switch) so canceled jobs from a
		// previous directory cannot saturate channels and starve new decodes.
		a.drainPreviewQueues()
	}
}

// A switch from the grid to one photo makes queued thumbnail work obsolete.
// Running decoders notice cancellation; queued jobs are drained so the next
// high-priority photo request can enter immediately.
func (a *app) cancelPendingThumbnails() {
	if len(a.images) > 0 {
		a.ensureImageIndex()
		for key, entry := range a.images {
			if !key.large && entry.pending {
				if entry.cancel != nil {
					entry.cancel()
				}
				a.deleteImage(key)
			}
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

func (a *app) invalidatePhotos() {
	a.visibleValid = false
	a.photoIndexValid = false
}

func (a *app) ensurePhotoIndex() map[string]int {
	if a.photoIndexValid && a.photoIndexLen == len(a.photos) && a.photoIndex != nil {
		return a.photoIndex
	}
	idx := make(map[string]int, len(a.photos))
	for i := range a.photos {
		idx[a.photos[i].Path] = i
	}
	a.photoIndex = idx
	a.photoIndexLen = len(a.photos)
	a.photoIndexValid = true
	return idx
}

func (a *app) sortPhotosWith(items []photo, sort sortMode, descending bool) {
	if len(items) < 2 {
		return
	}
	// Precompute numeric EXIF sort keys once in O(N) instead of parsing strings
	// inside the O(N log N) comparator, and sort compact index entries rather
	// than swapping large photo structs on every comparison.
	switch sort {
	case sortPixels, sortISO, sortAperture, sortShutter, sortFocal, sortRating:
		type numericEntry struct {
			idx int
			val float64
		}
		entries := make([]numericEntry, len(items))
		for i := range items {
			if sort == sortRating {
				entries[i] = numericEntry{idx: i, val: float64(a.ratings[items[i].Path])}
			} else {
				entries[i] = numericEntry{idx: i, val: sortValue(items[i], sort)}
			}
		}
		slices.SortStableFunc(entries, func(ex, ey numericEntry) int {
			if (ex.val == 0) != (ey.val == 0) {
				if ex.val == 0 {
					return 1
				}
				return -1
			}
			n := cmp.Compare(ex.val, ey.val)
			if n == 0 {
				x, y := &items[ex.idx], &items[ey.idx]
				n = naturalCompare(x.Name, y.Name)
				if n == 0 {
					n = strings.Compare(x.Path, y.Path)
				}
			}
			if descending {
				return -n
			}
			return n
		})
		ordered := make([]photo, len(items))
		for i, e := range entries {
			ordered[i] = items[e.idx]
		}
		copy(items, ordered)
		return
	}

	order := make([]int, len(items))
	for i := range items {
		order[i] = i
	}
	slices.SortStableFunc(order, func(ix, iy int) int {
		x, y := &items[ix], &items[iy]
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
			if x.StatPending != y.StatPending {
				if x.StatPending {
					return 1
				}
				return -1
			}
			n = x.Modified.Compare(y.Modified)
		case sortSize:
			if x.StatPending != y.StatPending {
				if x.StatPending {
					return 1
				}
				return -1
			}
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
	ordered := make([]photo, len(items))
	for i, idx := range order {
		ordered[i] = items[idx]
	}
	copy(items, ordered)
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
// ASCII bytes are compared in a single zero-allocation pass; non-ASCII inputs
// fall back to Unicode case-folding only when encountered.
func naturalCompare(x, y string) int {
	for i, j := 0, 0; i < len(x) || j < len(y); {
		if i == len(x) {
			return -1
		}
		if j == len(y) {
			return 1
		}
		bx, by := x[i], y[j]
		if bx >= 0x80 || by >= 0x80 {
			return naturalCompareUnicode(x, y)
		}
		if isDigit(bx) && isDigit(by) {
			ai, bj := i, j
			for i < len(x) && isDigit(x[i]) {
				i++
			}
			for j < len(y) && isDigit(y[j]) {
				j++
			}
			for ai < i && x[ai] == '0' {
				ai++
			}
			for bj < j && y[bj] == '0' {
				bj++
			}
			if n := cmp.Compare(i-ai, j-bj); n != 0 {
				return n
			}
			if n := strings.Compare(x[ai:i], y[bj:j]); n != 0 {
				return n
			}
		} else {
			cx, cy := asciiLower(bx), asciiLower(by)
			if cx != cy {
				return cmp.Compare(cx, cy)
			}
			i++
			j++
		}
	}
	return strings.Compare(x, y)
}

func naturalCompareUnicode(x, y string) int {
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

func (a *app) visibleIndexForPath(items []photo, path string) int {
	if len(items) == 0 || path == "" {
		return -1
	}
	if a.visibleValid && len(a.visible) == len(items) && &a.visible[0] == &items[0] {
		if idx, ok := a.visibleIndex[path]; ok {
			return idx
		}
		return -1
	}
	for i := range items {
		if items[i].Path == path {
			return i
		}
	}
	return -1
}

func (a *app) currentVisibleIndex(items []photo) int {
	return a.visibleIndexForPath(items, a.selectedPathSig.Peek())
}

func (a *app) currentVisibleIndexTracked(items []photo) int {
	return a.visibleIndexForPath(items, a.selectedPathSig.Get())
}

func (a *app) selectVisible(items []photo, n int) {
	if len(items) == 0 {
		a.selectedPathSig.Set("")
		a.zoomEdgeSig.Set(zoomEdgeState{})
		return
	}
	n = max(0, min(n, len(items)-1))
	a.selectedPathSig.Set(items[n].Path)
	a.zoomEdgeSig.Set(zoomEdgeState{})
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
	if delta > 0 {
		a.navDir = 1
	} else if delta < 0 {
		a.navDir = -1
	}
	n := a.currentVisibleIndex(items)
	if n < 0 {
		n = 0
	}
	a.selectVisible(items, n+delta)
}

func (a *app) photoByPath(path string) (photo, bool) {
	if path == "" || len(a.photos) == 0 {
		return photo{}, false
	}
	idxMap := a.ensurePhotoIndex()
	if i, ok := idxMap[path]; ok && i >= 0 && i < len(a.photos) {
		return a.photos[i], true
	}
	return photo{}, false
}

func (a *app) selectedPhoto() (photo, bool) {
	return a.photoByPath(a.selectedPathSig.Peek())
}

func (a *app) selectedPhotoTracked() (photo, bool) {
	_ = a.photosRevSig.Get()
	return a.photoByPath(a.selectedPathSig.Get())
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
