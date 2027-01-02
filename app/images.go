package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/gen2brain/jpegn"
	"golang.org/x/image/draw"
)

const (
	thumbnailEdge   = 420
	previewEdge     = 4096
	thumbnailBudget = 64 << 20
)

type imageKey struct {
	path  string
	large bool
	edge  int
}
type imageEntry struct {
	key            imageKey
	bitmap         *ui.Bitmap
	thumbJPEG      []byte
	pixelsReleased bool
	releaseQueued  bool
	err            error
	pending        bool
	background     bool
	full           bool
	used           uint64
	bytes          int64
	cancel         context.CancelFunc
	lruPrev        *imageEntry
	lruNext        *imageEntry
	inLRU          bool
}

type previewJob struct {
	key        imageKey
	photo      photo
	generation uint64
	ctx        context.Context
	entry      *imageEntry
}

func cacheBucket(large bool) int {
	if large {
		return 1
	}
	return 0
}

func (a *app) imagePathSignal(path string) *ui.Signal[uint64] {
	if sig, ok := a.imagePathSigs[path]; ok {
		return sig
	}
	sig := ui.NewSignal(uint64(0))
	a.imagePathSigs[path] = sig
	return sig
}

func (a *app) notifyImagePath(path string) {
	if sig, ok := a.imagePathSigs[path]; ok {
		sig.Set(sig.Peek() + 1)
	}
}

func (a *app) lruPushFront(e *imageEntry) {
	b := cacheBucket(e.key.large)
	if e.inLRU {
		if a.lruHead[b] == e {
			return
		}
		a.lruRemove(e)
	}
	e.lruPrev = nil
	e.lruNext = a.lruHead[b]
	if a.lruHead[b] != nil {
		a.lruHead[b].lruPrev = e
	} else {
		a.lruTail[b] = e
	}
	a.lruHead[b] = e
	e.inLRU = true
}

func (a *app) lruRemove(e *imageEntry) {
	if !e.inLRU {
		return
	}
	b := cacheBucket(e.key.large)
	if e.lruPrev != nil {
		e.lruPrev.lruNext = e.lruNext
	} else {
		a.lruHead[b] = e.lruNext
	}
	if e.lruNext != nil {
		e.lruNext.lruPrev = e.lruPrev
	} else {
		a.lruTail[b] = e.lruPrev
	}
	e.lruPrev, e.lruNext, e.inLRU = nil, nil, false
}

func (a *app) touchImageEntry(e *imageEntry) {
	a.cacheClock++
	e.used = a.cacheClock
	a.lruPushFront(e)
}

func (a *app) putImage(key imageKey, e *imageEntry) {
	a.ensureImageIndex()
	if old, ok := a.images[key]; ok {
		a.deleteImage(key)
		if old.cancel != nil {
			old.cancel()
		}
	}
	e.key = key
	a.images[key] = e
	byPath := a.imagesByPath[key.path]
	if byPath == nil {
		byPath = make(map[imageKey]*imageEntry, 2)
		a.imagesByPath[key.path] = byPath
	}
	byPath[key] = e
	a.cacheBytes[cacheBucket(key.large)] += e.bytes
	a.lruPushFront(e)
	a.indexedImages++
}

func (a *app) deleteImage(key imageKey) {
	e, ok := a.images[key]
	if !ok {
		return
	}
	delete(a.images, key)
	if byPath := a.imagesByPath[key.path]; byPath != nil {
		delete(byPath, key)
		if len(byPath) == 0 {
			delete(a.imagesByPath, key.path)
		}
	}
	a.cacheBytes[cacheBucket(key.large)] -= e.bytes
	a.lruRemove(e)
	a.indexedImages--
}

func (a *app) clearImages() {
	for _, e := range a.images {
		if e.cancel != nil {
			e.cancel()
		}
		e.lruPrev, e.lruNext, e.inLRU = nil, nil, false
	}
	a.images = make(map[imageKey]*imageEntry)
	a.imagesByPath = make(map[string]map[imageKey]*imageEntry)
	clear(a.droppedPaths)
	clear(a.pendingWakePaths)
	a.pendingReleaseEntries = nil
	a.lruHead = [2]*imageEntry{}
	a.lruTail = [2]*imageEntry{}
	a.cacheBytes = [2]int64{}
	a.indexedImages = 0
}

// wakeDroppedPaths retries every path whose decode job was dropped when a
// worker queue was temporarily full. Unmounted off-screen signals have zero
// subscribers and complete in nanoseconds, ensuring they never starve mounted
// in-viewport cells; any visible cell that still hits a full queue simply
// re-registers itself in droppedPaths for the next completion.
func (a *app) wakeDroppedPaths() {
	if len(a.droppedPaths) == 0 {
		return
	}
	paths := make([]string, 0, len(a.droppedPaths))
	for path := range a.droppedPaths {
		paths = append(paths, path)
	}
	clear(a.droppedPaths)
	for _, path := range paths {
		a.notifyImagePath(path)
	}
}

// queuePixelRelease schedules a grid thumbnail bitmap to drop its CPU RGBA
// pixels right after the current frame uploads its texture to the GPU.
func (a *app) queuePixelRelease(e *imageEntry) {
	if a.win == nil || e == nil || e.key.large || e.pixelsReleased || e.releaseQueued || e.bitmap == nil || len(e.thumbJPEG) == 0 {
		return
	}
	e.releaseQueued = true
	a.pendingReleaseEntries = append(a.pendingReleaseEntries, e)
}

// flushPendingPixelReleases runs in AfterFrame (immediately after GPU upload)
// and swaps each shown grid thumbnail to ReleasePixelsWith backed by its tiny
// ~15 KiB compressed JPEG bytes (~25x lower CPU RAM while keeping GPU textures hot).
func (a *app) flushPendingPixelReleases() {
	if len(a.pendingReleaseEntries) == 0 {
		return
	}
	entries := a.pendingReleaseEntries
	a.pendingReleaseEntries = nil
	statsChanged := false
	for _, e := range entries {
		e.releaseQueued = false
		if a.releaseThumbnailPixels(e) {
			statsChanged = true
		}
	}
	if statsChanged && a.settingsOpenSig.Peek() {
		a.cacheStatsRevSig.Set(a.cacheStatsRevSig.Peek() + 1)
	}
}

func (a *app) releaseThumbnailPixels(e *imageEntry) bool {
	if e == nil || e.pixelsReleased || e.bitmap == nil || len(e.thumbJPEG) == 0 || a.images[e.key] != e {
		return false
	}
	jpg := e.thumbJPEG
	e.bitmap.ReleasePixelsWith(func() (image.Image, error) {
		return jpegn.Decode(bytes.NewReader(jpg), &jpegn.Options{ToRGBA: true})
	})
	e.pixelsReleased = true
	newBytes := int64(len(jpg))
	b := cacheBucket(e.key.large)
	a.cacheBytes[b] += newBytes - e.bytes
	e.bytes = newBytes
	return true
}

// flushPendingWakes delivers path notifications deferred from computeVisible /
// pruneImageCache during reactive reads, running safely inside AfterFrame.
func (a *app) flushPendingWakes() {
	if len(a.pendingWakePaths) == 0 {
		return
	}
	paths := make([]string, 0, len(a.pendingWakePaths))
	for path := range a.pendingWakePaths {
		paths = append(paths, path)
	}
	clear(a.pendingWakePaths)
	for _, path := range paths {
		a.notifyImagePath(path)
	}
}

// ensureImageIndex stays synchronized even if tests populate a.images directly.
func (a *app) ensureImageIndex() {
	if a.indexedImages == len(a.images) {
		return
	}
	a.imagesByPath = make(map[string]map[imageKey]*imageEntry, len(a.images))
	a.lruHead = [2]*imageEntry{}
	a.lruTail = [2]*imageEntry{}
	a.cacheBytes = [2]int64{}
	ordered := make([]*imageEntry, 0, len(a.images))
	for k, e := range a.images {
		e.key = k
		e.lruPrev, e.lruNext, e.inLRU = nil, nil, false
		byPath := a.imagesByPath[k.path]
		if byPath == nil {
			byPath = make(map[imageKey]*imageEntry, 2)
			a.imagesByPath[k.path] = byPath
		}
		byPath[k] = e
		a.cacheBytes[cacheBucket(k.large)] += e.bytes
		ordered = append(ordered, e)
	}
	// Push oldest first so the newest entry ends up at lruHead.
	slices.SortFunc(ordered, func(x, y *imageEntry) int {
		if x.used < y.used {
			return -1
		}
		if x.used > y.used {
			return 1
		}
		return 0
	})
	for _, e := range ordered {
		a.lruPushFront(e)
	}
	a.indexedImages = len(a.images)
}

// All cache state is owned by the UI thread. Decoding runs on a bounded pool
// of background workers; folder changes cancel outstanding work and stale
// results cannot enter the next folder's cache.
func (a *app) image(p photo, large bool, requestedEdge ...int) (*ui.Bitmap, error, bool) {
	return a.requestImage(p, large, large, false, false, requestedEdge...)
}

func (a *app) preloadImage(p photo, requestedEdge int) {
	_, _, _ = a.requestImage(p, true, false, true, false, requestedEdge)
}

func (a *app) preloadFullImage(p photo, requestedEdge int) {
	// Keep full-resolution preheating in the background preload queue so user
	// navigation (urgentJobs) and visible thumbnails (jobs) always take priority.
	_, _, _ = a.requestImage(p, true, false, true, true, requestedEdge)
}

func (a *app) requestImage(p photo, large, urgent, background, full bool, requestedEdge ...int) (*ui.Bitmap, error, bool) {
	a.ensureImageIndex()
	edge := thumbnailEdge
	if large {
		edge = previewEdge
	}
	if len(requestedEdge) > 0 && requestedEdge[0] > 0 {
		edge = requestedEdge[0]
	}
	edge = min(imageEdgeBucket(edge), platformMaxPreviewEdge())
	key := imageKey{path: p.Path, large: large, edge: edge}
	if e := a.images[key]; e != nil {
		if urgent && e.pending && e.background {
			if e.cancel != nil {
				e.cancel()
			}
			a.deleteImage(key)
		} else {
			a.touchImageEntry(e)
			if !large && !e.pending && e.bitmap != nil {
				a.queuePixelRelease(e)
			}
			return e.bitmap, e.err, e.pending
		}
	}
	zeroKey := imageKey{path: p.Path, large: large}
	if e := a.images[zeroKey]; e != nil {
		if urgent && e.pending && e.background {
			if e.cancel != nil {
				e.cancel()
			}
			a.deleteImage(zeroKey)
		} else {
			a.touchImageEntry(e)
			if !large && !e.pending && e.bitmap != nil {
				a.queuePixelRelease(e)
			}
			return e.bitmap, e.err, e.pending
		}
	}
	bestEdge := int(^uint(0) >> 1)
	var ready *imageEntry
	for cachedKey, entry := range a.imagesByPath[p.Path] {
		if cachedKey.large == large && !entry.pending && entry.bitmap != nil {
			eff := effectiveCachedEdge(cachedKey, entry)
			if eff >= edge && eff < bestEdge {
				bestEdge, ready = eff, entry
			}
		}
	}
	if ready != nil {
		a.touchImageEntry(ready)
		if !large {
			a.queuePixelRelease(ready)
		}
		return ready.bitmap, ready.err, false
	}
	if a.onImageRequest != nil {
		a.onImageRequest(p.Path, large)
	}
	if a.win == nil {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.cacheClock++
	e := &imageEntry{key: key, pending: true, background: background, full: full, used: a.cacheClock, cancel: cancel}
	job := previewJob{key: key, photo: p, generation: a.generation, ctx: ctx, entry: e}
	a.putImage(key, e)
	select {
	case a.previewQueue(large, urgent, background) <- job:
		delete(a.droppedPaths, p.Path)
	default:
		a.deleteImage(key)
		cancel()
		// Remember dropped visible requests so processPreviewJob wakes them
		// via their per-path signal as soon as a worker finishes a slot.
		if !background {
			a.droppedPaths[p.Path] = struct{}{}
		}
	}
	return nil, nil, true
}

func (a *app) previewQueue(large, urgent, background bool) chan previewJob {
	if urgent {
		return a.urgentJobs
	}
	if background {
		return a.preloadJobs
	}
	return a.jobs
}

func (a *app) cancelStalePreloads(keep []photo, currentPath string) {
	if len(a.images) == 0 {
		return
	}
	a.ensureImageIndex()
	for e := a.lruHead[1]; e != nil; {
		next := e.lruNext
		if e.pending {
			staleFull := e.full && e.key.path != currentPath
			staleAdjacent := e.background && !e.full
			if staleAdjacent {
				for i := range keep {
					if keep[i].Path == e.key.path {
						staleAdjacent = false
						break
					}
				}
			}
			if staleFull || staleAdjacent {
				if e.cancel != nil {
					e.cancel()
				}
				a.deleteImage(e.key)
			}
		}
		e = next
	}
}

// handleMemoryWarning drops off-screen cached bitmaps and cancels background
// preloads when the OS (especially Android) reports memory pressure.
func (a *app) handleMemoryWarning() {
	a.ensureImageIndex()
	current := a.selectedPathSig.Peek()
	dropped := false
	for key, entry := range a.images {
		if entry.pending && entry.background {
			if entry.cancel != nil {
				entry.cancel()
			}
			a.deleteImage(key)
			dropped = true
			continue
		}
		if key.path != current {
			if entry.cancel != nil {
				entry.cancel()
			}
			a.deleteImage(key)
			dropped = true
		}
	}
	a.drainPreviewQueues()
	a.zoomEdgeSig.Set(zoomEdgeState{})
	if dropped {
		a.imageRevSig.Set(a.imageRevSig.Peek() + 1)
	}
}

func imageEdgeBucket(edge int) int {
	edge = max(1, edge)
	if edge <= thumbnailEdge {
		return thumbnailEdge
	}
	return ((edge + 255) / 256) * 256
}

func (a *app) cachedImage(p photo, large bool) *ui.Bitmap {
	a.ensureImageIndex()
	var best *imageEntry
	for key, entry := range a.imagesByPath[p.Path] {
		if key.large == large && !entry.pending && entry.bitmap != nil {
			if best == nil || key.edge > 0 && key.edge > imageEdgeBucket(thumbnailEdge) {
				best = entry
			}
		}
	}
	if best == nil {
		return nil
	}
	a.touchImageEntry(best)
	return best.bitmap
}

// effectiveCachedEdge returns the effective edge bucket satisfied by a cached
// entry, accounting for GPU-scaled upright bitmaps whose decoded dimensions
// exceed the originally requested bucket (so 350ms full-res preheat and mild
// zoom reuse the existing bitmap instead of decoding a duplicate).
func effectiveCachedEdge(key imageKey, entry *imageEntry) int {
	edge := key.edge
	if entry != nil && entry.bitmap != nil {
		bw, bh := entry.bitmap.Size()
		if m := max(bw, bh); m > edge {
			edge = imageEdgeBucket(m)
		}
	}
	return edge
}

func (a *app) cachedImageAtLeast(p photo, large bool, edge int) *ui.Bitmap {
	a.ensureImageIndex()
	bestEdge := int(^uint(0) >> 1)
	var best *imageEntry
	for key, entry := range a.imagesByPath[p.Path] {
		if key.large == large && !entry.pending && entry.bitmap != nil {
			eff := effectiveCachedEdge(key, entry)
			if eff >= edge && eff < bestEdge {
				bestEdge, best = eff, entry
			}
		}
	}
	if best == nil {
		return nil
	}
	a.touchImageEntry(best)
	return best.bitmap
}

// clearPhotoErrors drops cached decode failures for path so navigating back or
// tapping retry can recover after a transient USB/card-reader EIO.
func (a *app) clearPhotoErrors(path string) bool {
	if path == "" {
		return false
	}
	a.ensureImageIndex()
	byPath := a.imagesByPath[path]
	if len(byPath) == 0 {
		return false
	}
	cleared := false
	for key, entry := range byPath {
		if !entry.pending && entry.err != nil {
			a.deleteImage(key)
			cleared = true
		}
	}
	return cleared
}

func (a *app) retryPhoto(path string) {
	if path == "" {
		return
	}
	a.ensureImageIndex()
	for key, entry := range a.imagesByPath[path] {
		if entry.err != nil || entry.pending {
			if entry.cancel != nil {
				entry.cancel()
			}
			a.deleteImage(key)
		}
	}
	a.notifyImagePath(path)
}

func (a *app) startWorkers() {
	for range platformWorkerCount() {
		go func() {
			for {
				// Poll urgent work first, then regular visible work, and only then
				// consume adjacent-photo preloads.
				select {
				case job, ok := <-a.urgentJobs:
					if !ok {
						return
					}
					a.processPreviewJob(job)
				default:
					select {
					case job, ok := <-a.jobs:
						if !ok {
							return
						}
						a.processPreviewJob(job)
					default:
						select {
						case job, ok := <-a.urgentJobs:
							if !ok {
								return
							}
							a.processPreviewJob(job)
						case job, ok := <-a.jobs:
							if !ok {
								return
							}
							a.processPreviewJob(job)
						case job, ok := <-a.preloadJobs:
							if !ok {
								return
							}
							a.processPreviewJob(job)
						}
					}
				}
			}
		}()
	}
}

func (a *app) processPreviewJob(job previewJob) {
	if job.ctx.Err() != nil {
		return
	}
	edge := job.key.edge
	if edge <= 0 {
		if job.key.large {
			edge = previewEdge
		} else {
			edge = thumbnailEdge
		}
	}
	res, err := decodePhotoFull(job.ctx, job.photo, edge, !job.key.large)
	if job.ctx.Err() != nil {
		return
	}
	// Constructing a bitmap doesn't touch a renderer. When img is already a
	// tightly-packed *image.RGBA, ui.NewBitmap reuses its pixels zero-copy.
	var bitmap *ui.Bitmap
	var size int64
	if err == nil && res.img != nil {
		bitmap = ui.NewBitmap(res.img)
		b := res.img.Bounds()
		size = int64(b.Dx()) * int64(b.Dy()) * 4
	}
	a.win.Update(func() {
		a.ensureImageIndex()
		if a.generation != job.generation {
			return
		}
		if a.images[job.key] != job.entry {
			a.wakeDroppedPaths()
			return
		}
		if job.entry.cancel != nil {
			job.entry.cancel()
			job.entry.cancel = nil
		}
		bucket := cacheBucket(job.key.large)
		a.cacheBytes[bucket] += size - job.entry.bytes
		job.entry.bitmap, job.entry.thumbJPEG, job.entry.err, job.entry.pending, job.entry.bytes = bitmap, res.thumbJPEG, err, false, size
		a.touchImageEntry(job.entry)
		if err == nil && res.hasStat {
			a.applyPhotoStat(job.photo.Path, res.statSize, res.statMod)
		}
		if err == nil && res.hasMeta {
			a.applyPhotoMetadata(job.photo.Path, res.meta)
		}
		// Never let a background adjacent preload evict the currently viewed
		// photo on tiny budgets (e.g. Android 64 MB): only protect keep for
		// foreground requests or full-res upgrades of currentPath.
		keepKey := job.key
		if job.entry.background && job.key.path != a.selectedPathSig.Peek() {
			keepKey = imageKey{}
		}
		a.trimImages(job.key.large, keepKey)
		if a.settingsOpenSig.Peek() {
			a.cacheStatsRevSig.Set(a.cacheStatsRevSig.Peek() + 1)
		}
		a.notifyImagePath(job.key.path)
		a.wakeDroppedPaths()
	})
}

func (a *app) trimImages(large bool, keep imageKey) {
	a.ensureImageIndex()
	budget := a.thumbnailCacheBudget()
	if large {
		budget = a.previewCacheBudget()
	}
	b := cacheBucket(large)
	if large && a.cacheBytes[b] > budget {
		currentPath := a.selectedPathSig.Peek()
		// Pass 1: evict stale full-resolution bitmaps of other photos first.
		for e := a.lruTail[b]; a.cacheBytes[b] > budget && e != nil; {
			prev := e.lruPrev
			if e.key != keep && !e.pending && e.bytes > 0 && e.full && e.key.path != currentPath {
				a.deleteImage(e.key)
			}
			e = prev
		}
		// Pass 2: evict off-screen adjacent previews before touching currentPath
		// so background preloads finishing later never displace the viewed photo.
		for e := a.lruTail[b]; a.cacheBytes[b] > budget && e != nil; {
			prev := e.lruPrev
			if e.key != keep && !e.pending && e.bytes > 0 && e.key.path != currentPath {
				a.deleteImage(e.key)
			}
			e = prev
		}
	}
	// Pass 3: only if still over budget, evict remaining oldest non-keep entries.
	for e := a.lruTail[b]; a.cacheBytes[b] > budget && e != nil; {
		prev := e.lruPrev
		if e.key != keep && !e.pending && e.bytes > 0 {
			a.deleteImage(e.key)
		}
		e = prev
	}
}

type decodePhotoResult struct {
	img       image.Image
	meta      metadata
	hasMeta   bool
	thumbJPEG []byte
	statSize  int64
	statMod   time.Time
	hasStat   bool
}

func decodePhoto(ctx context.Context, p photo, edge int) (image.Image, error) {
	img, _, _, err := decodePhotoWithMeta(ctx, p, edge)
	return img, err
}

func decodePhotoWithMeta(ctx context.Context, p photo, edge int) (image.Image, metadata, bool, error) {
	res, err := decodePhotoFull(ctx, p, edge, false)
	return res.img, res.meta, res.hasMeta, err
}

func isOpaqueCameraPhoto(p photo) bool {
	return p.isRaw() || p.Ext == ".jpg" || p.Ext == ".jpeg"
}

func decodePhotoFull(ctx context.Context, p photo, edge int, wantThumbJPEG bool) (decodePhotoResult, error) {
	if err := ctx.Err(); err != nil {
		return decodePhotoResult{}, err
	}
	var res decodePhotoResult
	if !p.StatPending && p.Size > 0 && !p.Modified.IsZero() {
		res.statSize, res.statMod, res.hasStat = p.Size, p.Modified, true
	}

	// Fast-path: check persistent disk thumbnail cache for opaque camera photos
	// before opening large RAW or full-res JPEG files.
	diskCache := currentThumbDiskCache()
	opaqueCam := isOpaqueCameraPhoto(p)
	diskKey := ""
	if diskCache != nil && edge <= thumbnailEdge && opaqueCam {
		if !res.hasStat {
			if st, statErr := os.Stat(p.Path); statErr == nil && st.Mode().IsRegular() {
				res.statSize, res.statMod, res.hasStat = st.Size(), st.ModTime(), true
			}
		}
		if res.hasStat {
			diskKey = thumbCacheKey(p.Path, res.statSize, res.statMod.UnixNano(), edge)
			if cachedBytes, ok := diskCache.Get(diskKey); ok {
				if img, decErr := jpegn.Decode(bytes.NewReader(cachedBytes), &jpegn.Options{ToRGBA: true}); decErr == nil {
					res.img = img
					if wantThumbJPEG {
						res.thumbJPEG = cachedBytes
					}
					return res, nil
				}
			}
		}
	}

	var data []byte
	var err error
	usedThumb := false
	fromPlatformRaw := false
	var fastRawMeta metadata
	hasFastRawMeta := false
	fastRawIFD1Ori := 0
	knownW, knownH := 0, 0
	var thumbInfo jpegThumbnail
	if p.isRaw() {
		fast := fastRawPreviewResult(ctx, p.Path, p.Ext, edge)
		if fast.hasStat {
			res.statSize, res.statMod, res.hasStat = fast.statSize, fast.statMod, true
		}
		if fast.ok {
			data, fastRawMeta, hasFastRawMeta, fastRawIFD1Ori = fast.data, fast.meta, fast.hasMeta, fast.ifd1Orientation
			knownW, knownH = fast.knownW, fast.knownH
		} else {
			data, fromPlatformRaw, err = rawPreviewWithSource(ctx, p.Path)
			if err != nil {
				// If a single-view <=256px tiny-thumbnail fallback failed on a
				// platform without a native RAW decoder, retry the fast index
				// (which now has scannedFallback=true) so the thumbnail renders.
				if retry := fastRawPreviewResult(ctx, p.Path, p.Ext, edge); retry.ok {
					data, fastRawMeta, hasFastRawMeta, fastRawIFD1Ori, fromPlatformRaw, err = retry.data, retry.meta, retry.hasMeta, retry.ifd1Orientation, false, nil
					knownW, knownH = retry.knownW, retry.knownH
					if retry.hasStat {
						res.statSize, res.statMod, res.hasStat = retry.statSize, retry.statMod, true
					}
				}
			}
		}
	} else if edge <= thumbnailEdge && (p.Ext == ".jpg" || p.Ext == ".jpeg") {
		// Single-open 64 KiB prefix read for EXIF thumbnail; if absent, finishes
		// reading the full JPEG on the same file descriptor without re-opening.
		var sz int64
		var mod time.Time
		var hs bool
		thumbInfo, data, usedThumb, sz, mod, hs, err = readJPEGThumbnailOrFull(ctx, p.Path, 512<<20)
		if hs {
			res.statSize, res.statMod, res.hasStat = sz, mod, true
		}
		if err == nil && usedThumb {
			data = thumbInfo.data
		}
	} else {
		// A single encoded file is read only when it is needed. Bound it so an
		// invalid multi-gigabyte file cannot exhaust the process before decoding.
		var sz int64
		var mod time.Time
		var hs bool
		data, sz, mod, hs, err = readEncodedWithStat(p.Path, 512<<20)
		if hs {
			res.statSize, res.statMod, res.hasStat = sz, mod, true
		}
	}
	if err != nil {
		return decodePhotoResult{}, err
	}
	jpegLike := opaqueCam
	if !jpegLike {
		cfg, _, decodeErr := image.DecodeConfig(bytes.NewReader(data))
		if decodeErr != nil {
			return decodePhotoResult{}, decodeErr
		}
		if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > 120_000_000 {
			return decodePhotoResult{}, errors.New("图片尺寸超过当前版本的读取范围")
		}
	}
	if err := ctx.Err(); err != nil {
		return decodePhotoResult{}, err
	}
	var img image.Image
	decodedScaleDenom := 1
	if jpegLike {
		img, decodedScaleDenom, err = decodeJPEGAtSizeWithDims(data, knownW, knownH, edge, edge <= thumbnailEdge)
	} else {
		img, _, err = image.Decode(bytes.NewReader(data))
	}
	if err != nil {
		return decodePhotoResult{}, err
	}
	var meta metadata
	hasMeta := false
	orientation := 0
	b := img.Bounds()
	switch {
	case usedThumb:
		parentMeta := thumbInfo.parentMeta
		if parentMeta.Orientation == 0 {
			parentMeta.Orientation = p.Meta.Orientation
		}
		if thumbInfo.parentSOFWidth > 0 && thumbInfo.parentSOFHeight > 0 {
			meta = parentMeta
			hasMeta = true
		}
		previewOri := parseJPEGMetadata(data, metadata{}).Orientation
		orientation = resolveEmbeddedOrientation(
			b.Dx(), b.Dy(),
			previewOri, thumbInfo.ifd1Orientation,
			parentMeta.Orientation, thumbInfo.parentSOFWidth, thumbInfo.parentSOFHeight,
		)
	case p.isRaw():
		previewOri := parseJPEGMetadata(data, metadata{}).Orientation
		if fromPlatformRaw {
			// Platform decoders (e.g. macOS ImageIO / sips) already apply RAW
			// orientation during conversion; only respect an explicit non-1
			// orientation tag on the rendered JPEG itself.
			if previewOri >= 2 && previewOri <= 8 {
				orientation = previewOri
			}
		} else {
			rawMeta := p.Meta
			if hasFastRawMeta {
				rawMeta = fastRawMeta
				if !p.MetaLoaded {
					meta = fastRawMeta
					hasMeta = true
				}
			} else if (previewOri < 2 || previewOri > 8) && !p.MetaLoaded {
				if loaded, rawErr := readPhotoMetadata(p.Path, p.Ext); rawErr == nil {
					rawMeta = loaded
					meta = loaded
					hasMeta = true
				}
			}
			orientation = resolveEmbeddedOrientation(
				b.Dx(), b.Dy(),
				previewOri, fastRawIFD1Ori,
				rawMeta.Orientation, rawMeta.Width, rawMeta.Height,
			)
		}
	default:
		meta = metadataFromBytes(data, p.Ext)
		hasMeta = true
		orientation = meta.Orientation
		if orientation == 0 {
			orientation = p.Meta.Orientation
		}
	}
	// Fuse downscale + orient into a single pass for *image.RGBA so we never
	// allocate or traverse an intermediate full-size RGBA buffer.
	// On desktop single-view, if an image is already upright (orientation <= 1)
	// and within 1.5x of target edge (<= 4096px), skip the redundant CPU resize
	// and let the GPU filter / MyGo Bitmap mipmaps scale it cleanly for free.
	maxDim := max(b.Dx(), b.Dy())
	upright := orientation < 2 || orientation > 8
	skipCPUDownscale := !isAndroid && edge > thumbnailEdge && upright && maxDim <= (edge*3)/2 && maxDim <= 4096
	resizedOrRotated := false
	if maxDim > edge && !skipCPUDownscale {
		scale := float64(edge) / float64(maxDim)
		dstW := max(1, int(float64(b.Dx())*scale))
		dstH := max(1, int(float64(b.Dy())*scale))
		if rgba, ok := img.(*image.RGBA); ok {
			img = downscaleAndOrientRGBA(rgba, dstW, dstH, orientation)
		} else {
			img = orientImage(downscaleImage(img, dstW, dstH), orientation)
		}
		resizedOrRotated = true
	} else if !upright {
		img = orientImage(img, orientation)
		resizedOrRotated = true
	}

	res.img = img
	res.meta = meta
	res.hasMeta = hasMeta

	// Produce compact (~15 KiB) upright JPEG bytes for opaque grid thumbnails:
	// feeds both ReleasePixelsWith (25x lower CPU RAM) and the persistent disk
	// thumbnail cache without a second encode.
	if edge <= thumbnailEdge && opaqueCam && (wantThumbJPEG || diskCache != nil) {
		var thumbBytes []byte
		if !resizedOrRotated && decodedScaleDenom == 1 && len(data) >= 16 && len(data) <= 64<<10 && data[0] == 0xff && data[1] == 0xd8 {
			thumbBytes = data
		} else {
			var enc bytes.Buffer
			enc.Grow(24 << 10)
			if jpegn.Encode(&enc, img, &jpegn.EncodeOptions{Quality: 82}) == nil && enc.Len() >= 16 {
				thumbBytes = enc.Bytes()
			}
		}
		if len(thumbBytes) >= 16 {
			if wantThumbJPEG {
				res.thumbJPEG = thumbBytes
			}
			if diskCache != nil && res.hasStat {
				if diskKey == "" {
					diskKey = thumbCacheKey(p.Path, res.statSize, res.statMod.UnixNano(), edge)
				}
				diskCache.PutAsync(diskKey, thumbBytes)
			}
		}
	}

	return res, nil
}

// resolveEmbeddedOrientation decides how to rotate an embedded JPEG (an EXIF
// IFD1 thumbnail or a camera RAW preview) using its own EXIF orientation (if
// any) and the parent file's primary orientation, while avoiding double-rotating
// previews that were already saved upright.
func resolveEmbeddedOrientation(imgW, imgH, previewOri, ifd1Ori, parentOri, parentW, parentH int) int {
	if previewOri >= 2 && previewOri <= 8 {
		return previewOri
	}
	if ifd1Ori >= 2 && ifd1Ori <= 8 {
		return ifd1Ori
	}
	if parentOri < 2 || parentOri > 8 {
		return 0
	}
	if parentOri >= 5 {
		// 90°/270° transforms swap aspect ratio. If the embedded preview already
		// has the transposed aspect relative to the raw parent dimensions, it
		// was pre-rotated by the camera or editor.
		if parentW > 0 && parentH > 0 && parentW != parentH && imgW != imgH {
			if (imgW > imgH) != (parentW > parentH) {
				return 1
			}
			return parentOri
		}
		// Without distinct parent dimensions, a preview that is already
		// portrait was pre-rotated; do not rotate it back to landscape even
		// if it carries no Orientation tag. For 1:1 square previews, honor an
		// explicit upright tag (1).
		if imgH > imgW {
			return 1
		}
		if imgW == imgH && (previewOri == 1 || ifd1Ori == 1) {
			return 1
		}
		return parentOri
	}
	if previewOri == 1 || ifd1Ori == 1 {
		return 1
	}
	return parentOri
}

func decodeJPEGAtSize(data []byte, edge int, fast bool) (image.Image, error) {
	img, _, err := decodeJPEGAtSizeWithDims(data, 0, 0, edge, fast)
	return img, err
}

func decodeJPEGAtSizeWithDims(data []byte, knownW, knownH, edge int, fast bool) (image.Image, int, error) {
	w, h := knownW, knownH
	if w <= 0 || h <= 0 {
		var ok bool
		w, h, ok = jpegDimensions(data)
		if !ok {
			cfg, err := jpegn.DecodeConfig(bytes.NewReader(data))
			if err != nil {
				return nil, 1, err
			}
			w, h = cfg.Width, cfg.Height
		}
	}
	if w <= 0 || h <= 0 || int64(w)*int64(h) > 120_000_000 {
		return nil, 1, errors.New("图片尺寸超过当前版本的读取范围")
	}
	denom := 1
	maxDimension := max(w, h)
	// Allow a 6.25% margin (15/16) when choosing hardware-like IDCT scaling:
	// imageEdgeBucket rounds viewport sizes up by up to 255px, so a 4000px
	// photo in a 2048px bucket can decode at 1/2 (2000px) with 4x faster IDCT
	// and zero extra downscale pass, while full-res zoom stays at ScaleDenom=1.
	minTarget := max(1, (edge*15)/16)
	for denom < 8 && maxDimension/(denom*2) >= minTarget {
		denom *= 2
	}
	decodedMax := maxDimension / denom
	method := jpegn.CatmullRom
	// When fast thumbnail decoding or a CPU downscale pass will average pixels
	// anyway, NearestNeighbor chroma avoids allocating two huge temporary
	// chroma planes inside jpegn (~27% of decode RAM). Keep CatmullRom when
	// desktop single-view skips CPU downscale and displays decodedMax directly.
	maySkipDownscale := !isAndroid && edge > thumbnailEdge && decodedMax <= (edge*3)/2 && decodedMax <= 4096
	if fast || (decodedMax > edge && !maySkipDownscale) {
		method = jpegn.NearestNeighbor
	}
	// ToRGBA activates jpegn's NEON/AVX2 SIMD YCbCr->RGBA conversion and lets
	// ui.NewBitmap adopt the resulting *image.RGBA zero-copy.
	img, err := jpegn.Decode(bytes.NewReader(data), &jpegn.Options{
		ToRGBA:         true,
		ScaleDenom:     denom,
		UpsampleMethod: method,
	})
	return img, denom, err
}

func readEncoded(path string, limit int64) ([]byte, error) {
	data, _, _, _, err := readEncodedWithStat(path, limit)
	return data, err
}

func readEncodedWithStat(path string, limit int64) ([]byte, int64, time.Time, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, time.Time{}, false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, 0, time.Time{}, false, err
	}
	if st.Size() > limit {
		return nil, 0, time.Time{}, false, fmt.Errorf("文件超过 %.0f MB", float64(limit)/(1<<20))
	}
	if st.Mode().IsRegular() && st.Size() > 0 {
		buf := make([]byte, st.Size())
		n, readErr := io.ReadFull(f, buf)
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return nil, st.Size(), st.ModTime(), true, readErr
		}
		return buf[:n], st.Size(), st.ModTime(), true, nil
	}
	b, rerr := readLimited(f, limit)
	return b, st.Size(), st.ModTime(), st.Mode().IsRegular(), rerr
}

func parallelTileWorkers(pixels int) int {
	if isAndroid || pixels < 1_000_000 {
		return 1
	}
	return min(max(runtime.GOMAXPROCS(0), 1), 4)
}

func downscaleImage(src image.Image, dstW, dstH int) image.Image {
	if rgba, ok := src.(*image.RGBA); ok {
		return downscaleAndOrientRGBA(rgba, dstW, dstH, 1)
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	return dst
}

// downscaleAndOrientRGBA shrinks *image.RGBA and applies EXIF orientation o in
// one fused, L1 cache-blocked pass (no intermediate RGBA buffer): area
// averaging for >=2x shrink and 2-channel SWAR fixed-point bilinear otherwise.
func downscaleAndOrientRGBA(src *image.RGBA, dstW, dstH, o int) *image.RGBA {
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if dstW <= 0 || dstH <= 0 || srcW <= 0 || srcH <= 0 {
		return image.NewRGBA(image.Rect(0, 0, max(1, dstW), max(1, dstH)))
	}
	if o < 2 || o > 8 {
		o = 1
	}
	outW, outH := dstW, dstH
	if o >= 5 {
		outW, outH = dstH, dstW
	}
	dst := image.NewRGBA(image.Rect(0, 0, outW, outH))
	srcPix := src.Pix
	dstPix := dst.Pix
	srcStride := src.Stride
	dstStride := dst.Stride
	baseOff := src.PixOffset(b.Min.X, b.Min.Y)

	if srcW >= dstW*2 && srcH >= dstH*2 {
		x0s := make([]int, dstW)
		x1s := make([]int, dstW)
		for dx := 0; dx < dstW; dx++ {
			sx0 := (dx * srcW) / dstW
			sx1 := ((dx + 1) * srcW) / dstW
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			x0s[dx] = sx0 * 4
			x1s[dx] = sx1 * 4
		}
		if o >= 5 {
			// Partition along dx (disjoint destination rows outY) in 32x32 tiles
			// so parallel workers never share destination cache lines.
			const tile = 32
			y0s := make([]int, dstH)
			y1s := make([]int, dstH)
			for dy := 0; dy < dstH; dy++ {
				sy0 := (dy * srcH) / dstH
				sy1 := ((dy + 1) * srcH) / dstH
				if sy1 <= sy0 {
					sy1 = sy0 + 1
				}
				y0s[dy] = sy0
				y1s[dy] = sy1
			}
			runAreaTransposed := func(dxStart, dxEnd int) {
				for tx := dxStart; tx < dxEnd; tx += tile {
					txEnd := min(tx+tile, dxEnd)
					for ty := 0; ty < dstH; ty += tile {
						tyEnd := min(ty+tile, dstH)
						for dx := tx; dx < txEnd; dx++ {
							sx0b, sx1b := x0s[dx], x1s[dx]
							cols := uint32((sx1b - sx0b) >> 2)
							var outY int
							if o == 5 || o == 6 {
								outY = dx
							} else {
								outY = dstW - 1 - dx
							}
							rowBase := outY * dstStride
							for dy := ty; dy < tyEnd; dy++ {
								sy0, sy1 := y0s[dy], y1s[dy]
								cnt := uint32(sy1-sy0) * cols
								half := cnt >> 1
								var sr, sg, sb, sa uint32
								for sy := sy0; sy < sy1; sy++ {
									sRow := srcPix[baseOff+sy*srcStride : baseOff+sy*srcStride+sx1b]
									for sx := sx0b; sx < sx1b; sx += 4 {
										sr += uint32(sRow[sx])
										sg += uint32(sRow[sx+1])
										sb += uint32(sRow[sx+2])
										sa += uint32(sRow[sx+3])
									}
								}
								var outX int
								if o == 5 || o == 8 {
									outX = dy
								} else {
									outX = dstH - 1 - dy
								}
								px := uint32((sr+half)/cnt) | uint32((sg+half)/cnt)<<8 | uint32((sb+half)/cnt)<<16 | uint32((sa+half)/cnt)<<24
								binary.LittleEndian.PutUint32(dstPix[rowBase+outX*4:], px)
							}
						}
					}
				}
			}
			workers := parallelTileWorkers(dstW * dstH)
			if workers <= 1 {
				runAreaTransposed(0, dstW)
				return dst
			}
			var wg sync.WaitGroup
			chunk := (dstW + workers - 1) / workers
			for w := 0; w < workers; w++ {
				x0 := w * chunk
				x1 := min(x0+chunk, dstW)
				if x0 >= x1 {
					break
				}
				wg.Add(1)
				go func(a, b int) {
					defer wg.Done()
					runAreaTransposed(a, b)
				}(x0, x1)
			}
			wg.Wait()
			return dst
		}
		runAreaRange := func(dyStart, dyEnd int) {
			for dy := dyStart; dy < dyEnd; dy++ {
				sy0 := (dy * srcH) / dstH
				sy1 := ((dy + 1) * srcH) / dstH
				if sy1 <= sy0 {
					sy1 = sy0 + 1
				}
				rows := uint32(sy1 - sy0)
				var dOff, dStep int
				switch o {
				case 1:
					dOff, dStep = dy*dstStride, 4
				case 2:
					dOff, dStep = dy*dstStride+(dstW-1)*4, -4
				case 3:
					dOff, dStep = (dstH-1-dy)*dstStride+(dstW-1)*4, -4
				case 4:
					dOff, dStep = (dstH-1-dy)*dstStride, 4
				}
				for dx := 0; dx < dstW; dx++ {
					sx0b, sx1b := x0s[dx], x1s[dx]
					cnt := rows * uint32((sx1b-sx0b)>>2)
					half := cnt >> 1
					var sr, sg, sb, sa uint32
					for sy := sy0; sy < sy1; sy++ {
						sRow := srcPix[baseOff+sy*srcStride : baseOff+sy*srcStride+sx1b]
						for sx := sx0b; sx < sx1b; sx += 4 {
							sr += uint32(sRow[sx])
							sg += uint32(sRow[sx+1])
							sb += uint32(sRow[sx+2])
							sa += uint32(sRow[sx+3])
						}
					}
					px := uint32((sr+half)/cnt) | uint32((sg+half)/cnt)<<8 | uint32((sb+half)/cnt)<<16 | uint32((sa+half)/cnt)<<24
					binary.LittleEndian.PutUint32(dstPix[dOff:], px)
					dOff += dStep
				}
			}
		}
		workers := parallelTileWorkers(dstW * dstH)
		if workers <= 1 {
			runAreaRange(0, dstH)
			return dst
		}
		var wg sync.WaitGroup
		chunk := (dstH + workers - 1) / workers
		for w := 0; w < workers; w++ {
			y0 := w * chunk
			y1 := min(y0+chunk, dstH)
			if y0 >= y1 {
				break
			}
			wg.Add(1)
			go func(a, b int) {
				defer wg.Done()
				runAreaRange(a, b)
			}(y0, y1)
		}
		wg.Wait()
		return dst
	}

	// SWAR 2-channel fixed-point bilinear: weights sum to 256 so each 16-bit
	// lane stays <= 255*256+128 = 65408 (zero carry between channels).
	x0s := make([]int, dstW)
	x1s := make([]int, dstW)
	wxs := make([]uint32, dstW)
	scaleX := float64(srcW) / float64(dstW)
	scaleY := float64(srcH) / float64(dstH)
	maxX := srcW - 1
	maxY := srcH - 1
	for dx := 0; dx < dstW; dx++ {
		fx := (float64(dx)+0.5)*scaleX - 0.5
		if fx < 0 {
			fx = 0
		} else if fx > float64(maxX) {
			fx = float64(maxX)
		}
		sx0 := int(fx)
		sx1 := min(sx0+1, maxX)
		x0s[dx] = sx0 * 4
		x1s[dx] = sx1 * 4
		wxs[dx] = uint32(math.Round((fx - float64(sx0)) * 256))
	}

	y0s := make([]int, dstH)
	y1s := make([]int, dstH)
	wys := make([]uint32, dstH)
	for dy := 0; dy < dstH; dy++ {
		fy := (float64(dy)+0.5)*scaleY - 0.5
		if fy < 0 {
			fy = 0
		} else if fy > float64(maxY) {
			fy = float64(maxY)
		}
		sy0 := int(fy)
		sy1 := min(sy0+1, maxY)
		y0s[dy] = baseOff + sy0*srcStride
		y1s[dy] = baseOff + sy1*srcStride
		wys[dy] = uint32(math.Round((fy - float64(sy0)) * 256))
	}

	// For 90°/270° transposes (o >= 5), use 32x32 tiles so transposed writes
	// stay in L1 cache instead of missing cache on every single pixel store.
	if o >= 5 {
		step := dstStride
		if o == 7 || o == 8 {
			step = -dstStride
		}
		runTransposeStripe := func(txStart, txEnd int) {
			const tile = 32
			for ty := 0; ty < dstH; ty += tile {
				tyEnd := min(ty+tile, dstH)
				for tx := txStart; tx < txEnd; tx += tile {
					xEnd := min(tx+tile, txEnd)
					for dy := ty; dy < tyEnd; dy++ {
						wy := wys[dy]
						iwy := 256 - wy
						row0 := srcPix[y0s[dy]:]
						row1 := srcPix[y1s[dy]:]
						var dxOff int
						if o == 5 || o == 8 {
							dxOff = dy * 4
						} else {
							dxOff = (dstH - 1 - dy) * 4
						}
						var dOff int
						if o == 5 || o == 6 {
							dOff = tx*dstStride + dxOff
						} else {
							dOff = (dstW-1-tx)*dstStride + dxOff
						}
						for dx := tx; dx < xEnd; dx++ {
							o0, o1 := x0s[dx], x1s[dx]
							wx := wxs[dx]
							iwx := 256 - wx
							w00 := (iwx * iwy) >> 8
							w01 := (wx * iwy) >> 8
							w10 := (iwx * wy) >> 8
							w11 := 256 - w00 - w01 - w10
							p00 := binary.LittleEndian.Uint32(row0[o0:])
							p01 := binary.LittleEndian.Uint32(row0[o1:])
							p10 := binary.LittleEndian.Uint32(row1[o0:])
							p11 := binary.LittleEndian.Uint32(row1[o1:])
							rb := (p00&0x00ff00ff)*w00 + (p01&0x00ff00ff)*w01 + (p10&0x00ff00ff)*w10 + (p11&0x00ff00ff)*w11 + 0x00800080
							ga := ((p00>>8)&0x00ff00ff)*w00 + ((p01>>8)&0x00ff00ff)*w01 + ((p10>>8)&0x00ff00ff)*w10 + ((p11>>8)&0x00ff00ff)*w11 + 0x00800080
							binary.LittleEndian.PutUint32(dstPix[dOff:], ((rb>>8)&0x00ff00ff)|(ga&0xff00ff00))
							dOff += step
						}
					}
				}
			}
		}
		workers := parallelTileWorkers(dstW * dstH)
		if workers <= 1 {
			runTransposeStripe(0, dstW)
			return dst
		}
		var wg sync.WaitGroup
		chunk := ((dstW+workers-1)/workers + 31) &^ 31
		for w := 0; w < workers; w++ {
			x0 := w * chunk
			x1 := min(x0+chunk, dstW)
			if x0 >= x1 {
				break
			}
			wg.Add(1)
			go func(a, b int) {
				defer wg.Done()
				runTransposeStripe(a, b)
			}(x0, x1)
		}
		wg.Wait()
		return dst
	}

	runRows := func(dyStart, dyEnd int) {
		for dy := dyStart; dy < dyEnd; dy++ {
			wy := wys[dy]
			iwy := 256 - wy
			row0 := srcPix[y0s[dy]:]
			row1 := srcPix[y1s[dy]:]
			var dOff, dStep int
			switch o {
			case 1:
				dOff, dStep = dy*dstStride, 4
			case 2:
				dOff, dStep = dy*dstStride+(dstW-1)*4, -4
			case 3:
				dOff, dStep = (dstH-1-dy)*dstStride+(dstW-1)*4, -4
			case 4:
				dOff, dStep = (dstH-1-dy)*dstStride, 4
			}
			for dx := 0; dx < dstW; dx++ {
				o0, o1 := x0s[dx], x1s[dx]
				wx := wxs[dx]
				iwx := 256 - wx
				w00 := (iwx * iwy) >> 8
				w01 := (wx * iwy) >> 8
				w10 := (iwx * wy) >> 8
				w11 := 256 - w00 - w01 - w10
				p00 := binary.LittleEndian.Uint32(row0[o0:])
				p01 := binary.LittleEndian.Uint32(row0[o1:])
				p10 := binary.LittleEndian.Uint32(row1[o0:])
				p11 := binary.LittleEndian.Uint32(row1[o1:])
				rb := (p00&0x00ff00ff)*w00 + (p01&0x00ff00ff)*w01 + (p10&0x00ff00ff)*w10 + (p11&0x00ff00ff)*w11 + 0x00800080
				ga := ((p00>>8)&0x00ff00ff)*w00 + ((p01>>8)&0x00ff00ff)*w01 + ((p10>>8)&0x00ff00ff)*w10 + ((p11>>8)&0x00ff00ff)*w11 + 0x00800080
				binary.LittleEndian.PutUint32(dstPix[dOff:], ((rb>>8)&0x00ff00ff)|(ga&0xff00ff00))
				dOff += dStep
			}
		}
	}
	workers := parallelTileWorkers(dstW * dstH)
	if workers <= 1 {
		runRows(0, dstH)
		return dst
	}
	var wg sync.WaitGroup
	chunk := (dstH + workers - 1) / workers
	for w := 0; w < workers; w++ {
		y0 := w * chunk
		y1 := min(y0+chunk, dstH)
		if y0 >= y1 {
			break
		}
		wg.Add(1)
		go func(a, b int) {
			defer wg.Done()
			runRows(a, b)
		}(y0, y1)
	}
	wg.Wait()
	return dst
}

func orientImage(src image.Image, o int) image.Image {
	if o < 2 || o > 8 {
		return src
	}
	switch s := src.(type) {
	case *image.RGBA:
		return orientRGBA(s, o)
	case *image.YCbCr:
		return orientYCbCr(s, o)
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dx, dy := x, y
			switch o {
			case 2:
				dx = w - 1 - x
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dy = h - 1 - y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			}
			dst.Set(dx, dy, src.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return dst
}

// orientRGBA rotates/flips *image.RGBA directly on Pix slices using 32-bit
// pixel loads/stores and 32x32 L1 cache-blocked tiles with incremental offsets.
func orientRGBA(src *image.RGBA, o int) *image.RGBA {
	if o < 2 || o > 8 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	if w == 0 || h == 0 {
		return dst
	}
	srcPix := src.Pix
	dstPix := dst.Pix
	srcStride := src.Stride
	dstStride := dst.Stride
	baseOff := src.PixOffset(b.Min.X, b.Min.Y)

	switch o {
	case 2:
		for y := 0; y < h; y++ {
			sRow := srcPix[baseOff+y*srcStride : baseOff+y*srcStride+w*4]
			dRow := dstPix[y*dstStride : y*dstStride+w*4]
			for x, di := 0, (w-1)*4; x < w*4; x, di = x+4, di-4 {
				px := binary.LittleEndian.Uint32(sRow[x:])
				binary.LittleEndian.PutUint32(dRow[di:], px)
			}
		}
	case 3:
		for y := 0; y < h; y++ {
			sRow := srcPix[baseOff+y*srcStride : baseOff+y*srcStride+w*4]
			dRow := dstPix[(h-1-y)*dstStride : (h-1-y)*dstStride+w*4]
			for x, di := 0, (w-1)*4; x < w*4; x, di = x+4, di-4 {
				px := binary.LittleEndian.Uint32(sRow[x:])
				binary.LittleEndian.PutUint32(dRow[di:], px)
			}
		}
	case 4:
		rowBytes := w * 4
		for y := 0; y < h; y++ {
			sOff := baseOff + y*srcStride
			dOff := (h - 1 - y) * dstStride
			copy(dstPix[dOff:dOff+rowBytes], srcPix[sOff:sOff+rowBytes])
		}
	case 5, 6, 7, 8:
		const tile = 32
		step := dstStride
		if o == 7 || o == 8 {
			step = -dstStride
		}
		runStripe := func(txStart, txEnd int) {
			for ty := 0; ty < h; ty += tile {
				yEnd := min(ty+tile, h)
				for tx := txStart; tx < txEnd; tx += tile {
					xEnd := min(tx+tile, txEnd)
					txB, xEndB := tx*4, xEnd*4
					for y := ty; y < yEnd; y++ {
						sRow := srcPix[baseOff+y*srcStride : baseOff+y*srcStride+xEndB]
						var dxOff int
						if o == 5 || o == 8 {
							dxOff = y * 4
						} else {
							dxOff = (h - 1 - y) * 4
						}
						var dOff int
						if o == 5 || o == 6 {
							dOff = tx*dstStride + dxOff
						} else {
							dOff = (w-1-tx)*dstStride + dxOff
						}
						for sx := txB; sx < xEndB; sx += 4 {
							px := binary.LittleEndian.Uint32(sRow[sx:])
							binary.LittleEndian.PutUint32(dstPix[dOff:], px)
							dOff += step
						}
					}
				}
			}
		}
		workers := parallelTileWorkers(w * h)
		if workers <= 1 {
			runStripe(0, w)
			return dst
		}
		var wg sync.WaitGroup
		chunk := ((w+workers-1)/workers + tile - 1) &^ (tile - 1)
		for wi := 0; wi < workers; wi++ {
			x0 := wi * chunk
			x1 := min(x0+chunk, w)
			if x0 >= x1 {
				break
			}
			wg.Add(1)
			go func(a, b int) {
				defer wg.Done()
				runStripe(a, b)
			}(x0, x1)
		}
		wg.Wait()
	}
	return dst
}

// orientYCbCr converts and orients *image.YCbCr directly from Y/Cb/Cr planes
// without interface boxing or per-pixel heap allocations, using cache-blocked
// tiles and hoisted orientation strides.
func orientYCbCr(src *image.YCbCr, o int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if o < 2 || o > 8 {
		rgba := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(rgba, rgba.Bounds(), src, b.Min, draw.Src)
		return rgba
	}
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	if w == 0 || h == 0 {
		return dst
	}
	var xShift, yShift uint
	switch src.SubsampleRatio {
	case image.YCbCrSubsampleRatio444:
		xShift, yShift = 0, 0
	case image.YCbCrSubsampleRatio422:
		xShift, yShift = 1, 0
	case image.YCbCrSubsampleRatio420:
		xShift, yShift = 1, 1
	case image.YCbCrSubsampleRatio440:
		xShift, yShift = 0, 1
	case image.YCbCrSubsampleRatio411:
		xShift, yShift = 2, 0
	case image.YCbCrSubsampleRatio410:
		xShift, yShift = 2, 1
	default:
		rgba := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(rgba, rgba.Bounds(), src, b.Min, draw.Src)
		return orientRGBA(rgba, o)
	}
	if b.Min != (image.Point{}) {
		rgba := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(rgba, rgba.Bounds(), src, b.Min, draw.Src)
		return orientRGBA(rgba, o)
	}
	yPix, cbPix, crPix := src.Y, src.Cb, src.Cr
	yStride, cStride := src.YStride, src.CStride
	dstPix := dst.Pix
	dstStride := dst.Stride

	var dStep int
	switch o {
	case 2, 3:
		dStep = -4
	case 4:
		dStep = 4
	case 5, 6:
		dStep = dstStride
	case 7, 8:
		dStep = -dstStride
	}

	const tile = 32
	for ty := 0; ty < h; ty += tile {
		yEnd := min(ty+tile, h)
		for tx := 0; tx < w; tx += tile {
			xEnd := min(tx+tile, w)
			for y := ty; y < yEnd; y++ {
				yRow := yPix[y*yStride : y*yStride+xEnd]
				cOffRow := (y >> yShift) * cStride
				cbRow := cbPix[cOffRow:]
				crRow := crPix[cOffRow:]
				var dOff int
				switch o {
				case 2:
					dOff = y*dstStride + (w-1-tx)*4
				case 3:
					dOff = (h-1-y)*dstStride + (w-1-tx)*4
				case 4:
					dOff = (h-1-y)*dstStride + tx*4
				case 5:
					dOff = tx*dstStride + y*4
				case 6:
					dOff = tx*dstStride + (h-1-y)*4
				case 7:
					dOff = (w-1-tx)*dstStride + (h-1-y)*4
				case 8:
					dOff = (w-1-tx)*dstStride + y*4
				}
				for x := tx; x < xEnd; x++ {
					cx := x >> xShift
					yy1 := int32(yRow[x]) * 0x10101
					cb1 := int32(cbRow[cx]) - 128
					cr1 := int32(crRow[cx]) - 128
					r := yy1 + 91881*cr1
					if uint32(r)&0xff000000 == 0 {
						r >>= 16
					} else {
						r = ^(r >> 31)
					}
					g := yy1 - 22554*cb1 - 46802*cr1
					if uint32(g)&0xff000000 == 0 {
						g >>= 16
					} else {
						g = ^(g >> 31)
					}
					bl := yy1 + 116130*cb1
					if uint32(bl)&0xff000000 == 0 {
						bl >>= 16
					} else {
						bl = ^(bl >> 31)
					}
					px := uint32(uint8(r)) | uint32(uint8(g))<<8 | uint32(uint8(bl))<<16 | 0xff000000
					binary.LittleEndian.PutUint32(dstPix[dOff:], px)
					dOff += dStep
				}
			}
		}
	}
	return dst
}

// The timeout applies to external fallback decoders, which are cancellable
// processes. Go's built-in decoders are bounded by encoded and pixel limits.
func rawPreview(ctx context.Context, path string) ([]byte, error) {
	data, _, err := rawPreviewWithSource(ctx, path)
	return data, err
}

func rawPreviewWithSource(ctx context.Context, path string) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if data, err := embeddedJPEG(ctx, path); err == nil {
		return data, false, nil
	}
	data, err := platformRawPreview(ctx, path)
	return data, err == nil, err
}
