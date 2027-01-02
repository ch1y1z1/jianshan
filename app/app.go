package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type zoomEdgeState struct {
	path string
	edge int
}

type app struct {
	win             *mygo.Window
	checkForUpdates func()
	dir             string
	lastDir         string
	photos          []photo
	uiSettingsPath  string
	settingsMu      sync.Mutex
	settingsWriteMu sync.Mutex
	settingsSeq     uint64
	settingsLastSeq uint64
	settingsPending []byte
	viewer          imageViewport
	currentBitmap   *ui.Bitmap
	gridEl          *ui.GridElement[photo, string]

	// Reactive UI signals for MyGo 1.0 retained UI.
	dirSig               *ui.Signal[string]
	photosRevSig         *ui.Signal[uint64]
	selectedPathSig      *ui.Signal[string]
	modeSig              *ui.Signal[viewMode]
	infoOpenSig          *ui.Signal[bool]
	toolsOpenSig         *ui.Signal[bool]
	settingsOpenSig      *ui.Signal[bool]
	filterOpenSig        *ui.Signal[bool]
	cacheBudgetMBSig     *ui.Signal[int]
	cacheStatsRevSig     *ui.Signal[uint64]
	infoPercentSig       *ui.Signal[float32]
	gridSizeSig          *ui.Signal[float32]
	filterQuerySig       *ui.Signal[string]
	filterExtSig         *ui.Signal[string]
	filterOnlyRawSig     *ui.Signal[bool]
	filterHasISOSig      *ui.Signal[bool]
	onlyPickedSig        *ui.Signal[bool]
	onlyRejectedSig      *ui.Signal[bool]
	hideRejectedSig      *ui.Signal[bool]
	minRatingSig         *ui.Signal[int]
	autoAdvanceSig       *ui.Signal[bool]
	isoMinTextSig        *ui.Signal[string]
	isoMaxTextSig        *ui.Signal[string]
	sortSig              *ui.Signal[sortMode]
	sortDescSig          *ui.Signal[bool]
	loadingSig           *ui.Signal[bool]
	exportingSig         *ui.Signal[bool]
	statusSig            *ui.Signal[string]
	statusErrorSig       *ui.Signal[bool]
	themeModeSig         *ui.Signal[int] // 0 dark, 1 light, 2 system
	imageRevSig          *ui.Signal[uint64]
	metaRevSig           *ui.Signal[uint64]
	viewportRevSig       *ui.Signal[uint64]
	zoomEdgeSig          *ui.Signal[zoomEdgeState]
	pickedRevSig         *ui.Signal[uint64]
	folderBrowserOpenSig *ui.Signal[bool]
	storageGrantedSig    *ui.Signal[bool]
	storageVolumesSig    *ui.Signal[[]storageVolume]
	quickFoldersSig      *ui.Signal[[]quickFolder]
	browseDirSig         *ui.Signal[string]
	browseDirsSig        *ui.Signal[[]folderEntry]
	browsePhotoCountSig  *ui.Signal[int]
	browseLoadingSig     *ui.Signal[bool]
	browseErrSig         *ui.Signal[string]

	// Picked, rejected, and 1-5 star ratings for culling / export / share.
	picked       map[string]bool
	rejected     map[string]bool
	ratings      map[string]uint8
	ratingCounts [6]int
	cullPathSigs map[string]*ui.Signal[uint64]
	cullStore    *cullStore

	// Navigation direction & display scale for smart preloading / sizing.
	navDir           int
	lastDisplayScale float32
	fullResCancel    func()

	// Lazy EXIF metadata & file stat tracking (owned by the UI thread).
	metaPending       map[string]bool
	folderMetaStarted bool
	folderStatStarted bool

	// Visible list cache keyed on filter/sort/photos/picked state.
	visible         []photo
	visibleIndex    map[string]int
	visibleValid    bool
	photoIndex      map[string]int
	photoIndexLen   int
	photoIndexValid bool
	folderGen       uint64
	lastFolderGen   uint64
	lastPhotosRev   uint64
	lastPickedRev   uint64
	lastFilter      filterState
	lastSort        sortMode
	lastDescending  bool

	dialogOpen            bool
	generation            uint64
	ctx                   context.Context
	cancel                context.CancelFunc
	jobs                  chan previewJob
	urgentJobs            chan previewJob
	preloadJobs           chan previewJob
	images                map[imageKey]*imageEntry
	imagesByPath          map[string]map[imageKey]*imageEntry
	imagePathSigs         map[string]*ui.Signal[uint64]
	droppedPaths          map[string]struct{}
	pendingWakePaths      map[string]struct{}
	pendingReleaseEntries []*imageEntry
	onImageRequest        func(path string, large bool)
	lruHead               [2]*imageEntry
	lruTail               [2]*imageEntry
	cacheBytes            [2]int64
	indexedImages         int
	cacheClock            uint64
}

func newApp() *app {
	ctx, cancel := context.WithCancel(context.Background())
	jobsCap, urgentCap, preloadCap := platformQueueCapacities()
	a := &app{
		dirSig:               ui.NewSignal(""),
		photosRevSig:         ui.NewSignal(uint64(0)),
		selectedPathSig:      ui.NewSignal(""),
		modeSig:              ui.NewSignal(viewSingle),
		infoOpenSig:          ui.NewSignal(platformDefaultInfoOpen()),
		toolsOpenSig:         ui.NewSignal(false),
		settingsOpenSig:      ui.NewSignal(false),
		filterOpenSig:        ui.NewSignal(false),
		cacheBudgetMBSig:     ui.NewSignal(platformDefaultCacheBudgetMB()),
		cacheStatsRevSig:     ui.NewSignal(uint64(0)),
		infoPercentSig:       ui.NewSignal(float32(23)),
		gridSizeSig:          ui.NewSignal(defaultGridSize),
		filterQuerySig:       ui.NewSignal(""),
		filterExtSig:         ui.NewSignal(""),
		filterOnlyRawSig:     ui.NewSignal(false),
		filterHasISOSig:      ui.NewSignal(false),
		onlyPickedSig:        ui.NewSignal(false),
		onlyRejectedSig:      ui.NewSignal(false),
		hideRejectedSig:      ui.NewSignal(false),
		minRatingSig:         ui.NewSignal(0),
		autoAdvanceSig:       ui.NewSignal(false),
		isoMinTextSig:        ui.NewSignal(""),
		isoMaxTextSig:        ui.NewSignal(""),
		sortSig:              ui.NewSignal(sortName),
		sortDescSig:          ui.NewSignal(false),
		loadingSig:           ui.NewSignal(false),
		exportingSig:         ui.NewSignal(false),
		statusSig:            ui.NewSignal(""),
		statusErrorSig:       ui.NewSignal(true),
		themeModeSig:         ui.NewSignal(0),
		imageRevSig:          ui.NewSignal(uint64(0)),
		metaRevSig:           ui.NewSignal(uint64(0)),
		viewportRevSig:       ui.NewSignal(uint64(0)),
		zoomEdgeSig:          ui.NewSignal(zoomEdgeState{}),
		pickedRevSig:         ui.NewSignal(uint64(0)),
		folderBrowserOpenSig: ui.NewSignal(false),
		storageGrantedSig:    ui.NewSignal(!isAndroid),
		storageVolumesSig:    ui.NewSignalFunc[[]storageVolume](nil, nil),
		quickFoldersSig:      ui.NewSignalFunc[[]quickFolder](nil, nil),
		browseDirSig:         ui.NewSignal(""),
		browseDirsSig:        ui.NewSignalFunc[[]folderEntry](nil, nil),
		browsePhotoCountSig:  ui.NewSignal(0),
		browseLoadingSig:     ui.NewSignal(false),
		browseErrSig:         ui.NewSignal(""),
		picked:               make(map[string]bool),
		rejected:             make(map[string]bool),
		ratings:              make(map[string]uint8),
		cullPathSigs:         make(map[string]*ui.Signal[uint64]),
		navDir:               1,
		lastDisplayScale:     2,
		metaPending:          make(map[string]bool),
		ctx:                  ctx,
		cancel:               cancel,
		jobs:                 make(chan previewJob, jobsCap),
		urgentJobs:           make(chan previewJob, urgentCap),
		preloadJobs:          make(chan previewJob, preloadCap),
		images:               make(map[imageKey]*imageEntry),
		imagesByPath:         make(map[string]map[imageKey]*imageEntry),
		imagePathSigs:        make(map[string]*ui.Signal[uint64]),
		droppedPaths:         make(map[string]struct{}),
		pendingWakePaths:     make(map[string]struct{}),
	}
	return a
}

func (a *app) setStatus(msg string, isErr bool) {
	a.statusErrorSig.Set(isErr)
	a.statusSig.Set(msg)
}

func (a *app) onAppActivate() {
	if isAndroid && a.folderBrowserOpenSig.Peek() {
		a.refreshStoragePermission()
		a.refreshStorageVolumes()
	}
}

func (a *app) setPhotos(dir string, photos []photo, selectedPath string) {
	var loadedCull map[string]photoCull
	if a.cullStore != nil {
		a.cullStore.Flush()
		if dir != "" {
			loadedCull = a.cullStore.Load(dir)
		}
	}
	a.setPhotosWithCull(dir, photos, selectedPath, loadedCull)
}

func (a *app) effectiveDisplayScale() float32 {
	if a.lastDisplayScale >= 1 && a.lastDisplayScale <= 4 {
		return a.lastDisplayScale
	}
	return 2
}

func (a *app) displayScale(c *ui.Context) float32 {
	if c != nil {
		if sc := c.Scale().Peek(); sc >= 1 && sc <= 4 {
			a.lastDisplayScale = sc
			return sc
		}
	}
	return a.effectiveDisplayScale()
}

func (a *app) cancelFullResTimer() {
	if a.fullResCancel != nil {
		a.fullResCancel()
		a.fullResCancel = nil
	}
}

func (a *app) setPhotosWithCull(dir string, photos []photo, selectedPath string, loadedCull map[string]photoCull) {
	a.cancelFullResTimer()
	a.folderGen++
	a.dir = dir
	if dir != "" {
		a.lastDir = dir
		a.saveUISettings()
	}
	a.photos = photos
	clear(a.picked)
	clear(a.rejected)
	clear(a.ratings)
	a.ratingCounts = [6]int{}
	clear(a.metaPending)
	a.folderMetaStarted = false
	a.folderStatStarted = false
	a.applyLoadedCull(loadedCull)
	a.notifyAllCullPaths()
	a.pickedRevSig.Set(a.pickedRevSig.Peek() + 1)
	a.metaRevSig.Set(a.metaRevSig.Peek() + 1)
	a.dirSig.Set(dir)
	a.resetFilters()
	a.invalidatePhotos()
	a.photosRevSig.Set(a.photosRevSig.Peek() + 1)
	items := a.visiblePhotos()
	a.selectVisible(items, 0)
	if selectedPath != "" {
		for i := range items {
			if items[i].Path == selectedPath {
				a.selectVisible(items, i)
				break
			}
		}
	}
}

func (a *app) applyPhotoMetadata(path string, meta metadata) {
	a.applyPhotoMetadataBatch(map[string]metadata{path: meta})
}

func (a *app) applyPhotoMetadataBatch(updates map[string]metadata) {
	if len(updates) == 0 {
		return
	}
	idxMap := a.ensurePhotoIndex()
	changed := false
	for path, meta := range updates {
		i, ok := idxMap[path]
		if !ok || i < 0 || i >= len(a.photos) {
			continue
		}
		delete(a.metaPending, path)
		a.photos[i].Meta = meta
		a.photos[i].MetaLoaded = true
		if a.visibleValid {
			if vi, vok := a.visibleIndex[path]; vok && vi >= 0 && vi < len(a.visible) {
				a.visible[vi].Meta = meta
				a.visible[vi].MetaLoaded = true
			}
		}
		changed = true
	}
	if !changed {
		return
	}
	a.metaRevSig.Set(a.metaRevSig.Peek() + 1)
	if a.sortSig.Peek().needsMetadata() || a.filterHasISOSig.Peek() {
		a.visibleValid = false
		a.photosRevSig.Set(a.photosRevSig.Peek() + 1)
	}
}

type photoStat struct {
	size     int64
	modified time.Time
}

func (a *app) applyPhotoStat(path string, size int64, mod time.Time) {
	if path == "" || (size <= 0 && mod.IsZero()) {
		return
	}
	a.applyPhotoStatBatch(map[string]photoStat{path: {size: size, modified: mod}})
}

func (a *app) applyPhotoStatBatch(updates map[string]photoStat) {
	if len(updates) == 0 {
		return
	}
	idxMap := a.ensurePhotoIndex()
	changed := false
	for path, st := range updates {
		i, ok := idxMap[path]
		if !ok || i < 0 || i >= len(a.photos) {
			continue
		}
		if !a.photos[i].StatPending && a.photos[i].Size == st.size && a.photos[i].Modified.Equal(st.modified) {
			continue
		}
		a.photos[i].Size = st.size
		a.photos[i].Modified = st.modified
		a.photos[i].StatPending = false
		if a.visibleValid {
			if vi, vok := a.visibleIndex[path]; vok && vi >= 0 && vi < len(a.visible) {
				a.visible[vi].Size = st.size
				a.visible[vi].Modified = st.modified
				a.visible[vi].StatPending = false
			}
		}
		changed = true
	}
	if !changed {
		return
	}
	a.metaRevSig.Set(a.metaRevSig.Peek() + 1)
	if a.sortSig.Peek().needsStat() {
		a.visibleValid = false
		a.photosRevSig.Set(a.photosRevSig.Peek() + 1)
	}
}

func (a *app) ensurePhotoMetadataAsync(p photo) {
	if a.win == nil || p.Path == "" || (p.MetaLoaded && !p.StatPending) || a.metaPending[p.Path] {
		return
	}
	a.metaPending[p.Path] = true
	generation, ctx, win := a.generation, a.ctx, a.win
	path, ext, needMeta, needStat := p.Path, p.Ext, !p.MetaLoaded, p.StatPending
	go func() {
		if ctx.Err() != nil {
			return
		}
		var meta metadata
		var metaErr error
		var stSize int64
		var stMod time.Time
		hasStat := false
		if needMeta {
			meta, stSize, stMod, hasStat, metaErr = readPhotoMetadataWithStat(path, ext)
		} else if needStat {
			if st, err := os.Stat(path); err == nil {
				stSize, stMod, hasStat = st.Size(), st.ModTime(), true
			}
		}
		if ctx.Err() != nil {
			return
		}
		win.Update(func() {
			if a.generation != generation {
				return
			}
			delete(a.metaPending, path)
			if hasStat {
				a.applyPhotoStat(path, stSize, stMod)
			}
			if needMeta && metaErr == nil {
				a.applyPhotoMetadata(path, meta)
			}
		})
	}()
}

// ensureFolderStatAsync populates file sizes and modification times in the
// background only when the user sorts by file size or modification time,
// keeping directory open free of per-file lstat syscalls.
func (a *app) ensureFolderStatAsync() {
	if a.win == nil || a.folderStatStarted || len(a.photos) == 0 {
		return
	}
	var pending []string
	for _, p := range a.photos {
		if p.StatPending {
			pending = append(pending, p.Path)
		}
	}
	if len(pending) == 0 {
		a.folderStatStarted = true
		return
	}
	a.folderStatStarted = true
	generation, ctx, win := a.generation, a.ctx, a.win
	workers := platformWorkerCount()
	batchSize := 128
	if isAndroid {
		batchSize = 32
	}
	go func() {
		type statRes struct {
			path string
			st   photoStat
		}
		work := make(chan string, min(len(pending), workers*4))
		results := make(chan statRes, min(len(pending), batchSize*2))
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for path := range work {
					if ctx.Err() != nil {
						return
					}
					if info, err := os.Stat(path); err == nil {
						select {
						case results <- statRes{path: path, st: photoStat{size: info.Size(), modified: info.ModTime()}}:
						case <-ctx.Done():
							return
						}
					}
				}
			}()
		}
		go func() {
			defer close(work)
			for _, path := range pending {
				select {
				case work <- path:
				case <-ctx.Done():
					return
				}
			}
		}()
		go func() {
			wg.Wait()
			close(results)
		}()

		batch := make(map[string]photoStat, batchSize)
		flush := func() {
			if len(batch) == 0 {
				return
			}
			out := batch
			batch = make(map[string]photoStat, batchSize)
			win.Update(func() {
				if a.generation != generation {
					return
				}
				a.applyPhotoStatBatch(out)
			})
		}
		for res := range results {
			if ctx.Err() != nil {
				return
			}
			batch[res.path] = res.st
			if len(batch) >= batchSize {
				flush()
			}
		}
		if ctx.Err() == nil {
			flush()
		}
	}()
}

// ensureFolderMetadataAsync populates EXIF headers in the background only when
// the user chooses an EXIF-based sort or ISO filter.
func (a *app) ensureFolderMetadataAsync() {
	if a.win == nil || a.folderMetaStarted || len(a.photos) == 0 {
		return
	}
	var pending []photo
	for _, p := range a.photos {
		if !p.MetaLoaded {
			pending = append(pending, p)
		}
	}
	if len(pending) == 0 {
		a.folderMetaStarted = true
		return
	}
	a.folderMetaStarted = true
	generation, ctx, win := a.generation, a.ctx, a.win
	workers := platformWorkerCount()
	batchSize := 64
	if isAndroid {
		batchSize = 16
	}
	go func() {
		type metaResult struct {
			path string
			meta metadata
		}
		work := make(chan photo, min(len(pending), workers*4))
		results := make(chan metaResult, min(len(pending), batchSize*2))
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for p := range work {
					if ctx.Err() != nil {
						return
					}
					if meta, err := readPhotoMetadata(p.Path, p.Ext); err == nil {
						select {
						case results <- metaResult{path: p.Path, meta: meta}:
						case <-ctx.Done():
							return
						}
					}
				}
			}()
		}
		go func() {
			defer close(work)
			for _, p := range pending {
				select {
				case work <- p:
				case <-ctx.Done():
					return
				}
			}
		}()
		go func() {
			wg.Wait()
			close(results)
		}()

		batch := make(map[string]metadata, batchSize)
		flush := func() {
			if len(batch) == 0 {
				return
			}
			out := batch
			batch = make(map[string]metadata, batchSize)
			win.Update(func() {
				if a.generation != generation {
					return
				}
				a.applyPhotoMetadataBatch(out)
			})
		}
		for res := range results {
			if ctx.Err() != nil {
				return
			}
			batch[res.path] = res.meta
			if len(batch) >= batchSize {
				flush()
			}
		}
		if ctx.Err() == nil {
			flush()
		}
	}()
}

// Called on the UI thread. Switching folders cancels earlier scans and
// decodes; callbacks check the generation before changing visible state.
func (a *app) loadFolderAsync(path string) {
	if a.win == nil {
		return
	}
	a.cancelFullResTimer()
	a.cancel()
	a.ctx, a.cancel = context.WithCancel(context.Background())
	a.generation++
	generation, ctx, win := a.generation, a.ctx, a.win
	a.clearImages()
	a.drainPreviewQueues()
	clear(a.imagePathSigs)
	clear(a.cullPathSigs)
	a.imageRevSig.Set(a.imageRevSig.Peek() + 1)
	a.viewer.reset()
	a.viewer.path = ""
	a.loadingSig.Set(true)
	a.statusSig.Set("")
	store := a.cullStore
	go func() {
		if store != nil {
			store.Flush()
		}
		dir, selectedPath := path, ""
		st, err := os.Stat(path)
		if err == nil && !st.IsDir() {
			dir, selectedPath = filepath.Dir(path), path
		}
		var photos []photo
		var loadedCull map[string]photoCull
		if err == nil {
			photos, err = scanFolderContext(ctx, dir)
			if err == nil && store != nil {
				loadedCull = store.Load(dir)
			}
		}
		if ctx.Err() != nil {
			return
		}
		win.Update(func() {
			if a.generation != generation {
				return
			}
			a.loadingSig.Set(false)
			if err != nil {
				a.setStatus(fmt.Sprintf("无法打开文件夹：%v", err), true)
				return
			}
			// If reloading the same folder while the user made live culling edits
			// during the async scan, keep the newer in-memory marks instead of
			// overwriting them with the slightly earlier disk snapshot.
			if a.dir != "" && canonicalFolderKey(dir) == canonicalFolderKey(a.dir) && a.hasAnyCullMarks() {
				loadedCull = a.snapshotFolderCull()
			}
			a.setPhotosWithCull(dir, photos, selectedPath, loadedCull)
			a.modeSig.Set(viewSingle)
			win.SetTitle("见山 · " + a.updateFolderLabel())
		})
	}()
}

func (a *app) openFolder() {
	if isAndroid {
		a.openFolderBrowser()
		return
	}
	if a.dialogOpen || a.win == nil {
		return
	}
	a.dialogOpen = true
	win, dir := a.win, a.dir
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: win, Title: "打开照片文件夹", DefaultPath: dir, Directory: true})
		win.Update(func() {
			a.dialogOpen = false
			if err != nil {
				a.setStatus(fmt.Sprintf("无法打开选择窗口：%v", err), true)
				return
			}
			if len(paths) > 0 {
				a.loadFolderAsync(paths[0])
			}
		})
	}()
}

func (a *app) toggleGrid() {
	if a.modeSig.Peek() == viewGrid {
		a.cancelPendingThumbnails()
		a.viewer.reset()
		a.zoomEdgeSig.Set(zoomEdgeState{})
		a.viewportRevSig.Set(a.viewportRevSig.Peek() + 1)
		a.modeSig.Set(viewSingle)
		return
	}
	a.viewer.reset()
	a.zoomEdgeSig.Set(zoomEdgeState{})
	a.viewportRevSig.Set(a.viewportRevSig.Peek() + 1)
	a.reconcileSelection()
	a.modeSig.Set(viewGrid)
}

func (a *app) resetFilters() {
	a.filterQuerySig.Set("")
	a.filterExtSig.Set("")
	a.filterOnlyRawSig.Set(false)
	a.filterHasISOSig.Set(false)
	a.onlyPickedSig.Set(false)
	a.onlyRejectedSig.Set(false)
	a.hideRejectedSig.Set(false)
	a.minRatingSig.Set(0)
	a.isoMinTextSig.Set("")
	a.isoMaxTextSig.Set("")
	a.filterOpenSig.Set(false)
}

func (a *app) chooseSort(s sortMode) { a.sortSig.Set(s) }
func (a *app) toggleSortDescending() { a.sortDescSig.Set(!a.sortDescSig.Peek()) }
