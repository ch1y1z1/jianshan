package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestDirectionalPreloadOrder(t *testing.T) {
	a := newApp()
	defer a.cancel()
	now := time.Now()
	items := make([]photo, 12)
	for i := range items {
		items[i] = testPhoto(fmt.Sprintf("%02d.jpg", i), ".jpg", now.Add(time.Duration(i)*time.Second))
	}
	seedPhotos(a, items...)
	a.setCacheBudgetMB(1024) // preload radius = 4

	var order []string
	a.onImageRequest = func(path string, large bool) {
		if large {
			order = append(order, filepath.Base(path))
		}
	}

	// Forward direction (default +1): +1 must come BEFORE any backward photo.
	a.navDir = 1
	a.preloadAdjacent(items, 5, 2048)
	if len(order) < 4 || order[0] != "06.jpg" || order[1] != "07.jpg" || order[2] != "04.jpg" {
		t.Fatalf("forward preload order = %v, want [06.jpg 07.jpg 04.jpg ...]", order)
	}

	// Backward direction (-1): -1 must come BEFORE +1.
	order = nil
	a.selectRelative(-1)
	a.preloadAdjacent(items, 5, 2048)
	if len(order) < 4 || order[0] != "04.jpg" || order[1] != "03.jpg" || order[2] != "06.jpg" {
		t.Fatalf("backward preload order = %v, want [04.jpg 03.jpg 06.jpg ...]", order)
	}
}

func TestUprightNearEdgeSkipsCPUDownscale(t *testing.T) {
	dir := t.TempDir()
	// 2800x1800 upright JPEG with edge=2048 (2800 <= 2048*1.5 = 3072): skips CPU resize on desktop.
	uprightPath := filepath.Join(dir, "upright.jpg")
	if err := os.WriteFile(uprightPath, makeLargePortraitJPEG(t, 2800, 1800, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	img, err := decodePhoto(context.Background(), photo{Path: uprightPath, Name: "upright.jpg", Ext: ".jpg"}, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	if !isAndroid && (b.Dx() != 2800 || b.Dy() != 1800) {
		t.Fatalf("upright near-edge dims = %v, want 2800x1800 (GPU scale)", b)
	}

	// Portrait (Orientation=6) still fuses downscale+orient to upright 2048px tall.
	portraitPath := filepath.Join(dir, "portrait.jpg")
	if err := os.WriteFile(portraitPath, makeLargePortraitJPEG(t, 2800, 1800, 6), 0o600); err != nil {
		t.Fatal(err)
	}
	pimg, err := decodePhoto(context.Background(), photo{Path: portraitPath, Name: "portrait.jpg", Ext: ".jpg"}, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pb := pimg.Bounds()
	if pb.Dy() <= pb.Dx() || max(pb.Dx(), pb.Dy()) > 2048 {
		t.Fatalf("portrait fused orient+downscale dims = %v, want upright <=2048", pb)
	}
}

func TestCullPerPathSignalAndO1Counts(t *testing.T) {
	a := newApp()
	defer a.cancel()
	now := time.Now()
	p1 := testPhoto("a.jpg", ".jpg", now)
	p2 := testPhoto("b.jpg", ".jpg", now.Add(time.Second))
	seedPhotos(a, p1, p2)

	s1 := a.cullPathSignal(p1.Path)
	s2 := a.cullPathSignal(p2.Path)
	b1, b2 := s1.Peek(), s2.Peek()

	a.setPhotoFlag(p1.Path, flagPicked)
	a.setPhotoRating(p1.Path, 5)
	if s1.Peek() <= b1 {
		t.Fatal("cullPathSignal for modified photo did not advance")
	}
	if s2.Peek() != b2 {
		t.Fatalf("cullPathSignal for untouched photo changed: %d -> %d", b2, s2.Peek())
	}
	if a.ratedAtLeastCount(5) != 1 || a.ratedAtLeastCount(3) != 1 {
		t.Fatalf("O(1) rating counts mismatch: 5=%d 3=%d", a.ratedAtLeastCount(5), a.ratedAtLeastCount(3))
	}
	a.setPhotoRating(p1.Path, 3)
	if a.ratedAtLeastCount(5) != 0 || a.ratedAtLeastCount(3) != 1 {
		t.Fatalf("updated O(1) rating counts mismatch: 5=%d 3=%d", a.ratedAtLeastCount(5), a.ratedAtLeastCount(3))
	}
	cnt, lbl := a.batchDragSummary()
	paths, plbl := a.batchDragPaths()
	if cnt != len(paths) || lbl != plbl {
		t.Fatalf("batchDragSummary (%d,%q) != batchDragPaths (%d,%q)", cnt, lbl, len(paths), plbl)
	}
}

func TestMetadataBatchRefreshDoesNotCancelPendingQueue(t *testing.T) {
	a := newApp()
	defer a.cancel()
	now := time.Now()
	p1 := testPhoto("01.jpg", ".jpg", now)
	p2 := testPhoto("02.jpg", ".jpg", now.Add(time.Second))
	seedPhotos(a, p1, p2)
	a.sortSig.Set(sortISO)
	_ = a.visiblePhotos() // establish baseline with sortISO

	ctx, cancel := context.WithCancel(context.Background())
	key := imageKey{path: p1.Path, large: false, edge: thumbnailEdge}
	entry := &imageEntry{key: key, pending: true, cancel: cancel}
	a.putImage(key, entry)
	a.jobs <- previewJob{key: key, photo: p1, ctx: ctx, entry: entry}

	// Background EXIF batch refresh should reorder without canceling kept pending decodes.
	a.applyPhotoMetadataBatch(map[string]metadata{
		p1.Path: {ISO: "ISO 800"},
		p2.Path: {ISO: "ISO 200"},
	})
	_ = a.visiblePhotos()

	if ctx.Err() != nil {
		t.Fatal("metadata batch refresh canceled in-flight decode for visible photo")
	}
	if a.images[key] != entry {
		t.Fatal("metadata batch refresh evicted in-flight decode entry")
	}
	if len(a.jobs) != 1 {
		t.Fatalf("metadata batch refresh drained jobs queue: len=%d, want 1", len(a.jobs))
	}
}

func TestReadPhotoMetadataWarmsRawIndexAndLazyStat(t *testing.T) {
	globalRawIndex.clear()
	dir := t.TempDir()
	nefPath := filepath.Join(dir, "Z8_0001.NEF")
	if err := os.WriteFile(nefPath, makeRealisticNikonNEF(t, 512<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	// scanFolder should defer lstat (StatPending=true on Unix/macOS/Android).
	items, err := scanFolder(dir)
	if err != nil || len(items) != 1 {
		t.Fatalf("scanFolder = %+v, err=%v", items, err)
	}
	if runtime.GOOS != "windows" && !items[0].StatPending {
		t.Fatalf("scanFolder StatPending = false on %s, want true (deferred lstat)", runtime.GOOS)
	}
	meta, sz, mod, hasStat, err := readPhotoMetadataWithStat(nefPath, ".nef")
	if err != nil || !hasStat || sz <= 0 || mod.IsZero() {
		t.Fatalf("readPhotoMetadataWithStat err=%v hasStat=%v sz=%d", err, hasStat, sz)
	}
	if meta.Orientation != 6 {
		t.Fatalf("NEF orientation = %d, want 6", meta.Orientation)
	}
	// globalRawIndex must now be warm from the EXIF read.
	if _, ok := globalRawIndex.get(rawIndexKey{path: nefPath, size: sz, modNano: mod.UnixNano()}); !ok {
		t.Fatal("readPhotoMetadataWithStat did not warm globalRawIndex for RAW file")
	}
}

func TestReadJPEGThumbnailOrFullSingleOpen(t *testing.T) {
	dir := t.TempDir()
	// 1. JPEG without EXIF thumbnail larger than 64 KiB must read full file cleanly.
	img := image.NewRGBA(image.Rect(0, 0, 800, 600))
	for y := 0; y < 600; y++ {
		for x := 0; x < 800; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8((x * 7) ^ y), G: uint8(y * 3), B: uint8(x + y), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 98}); err != nil {
		t.Fatal(err)
	}
	noThumbPath := filepath.Join(dir, "nothumb.jpg")
	if err := os.WriteFile(noThumbPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	_, fullData, usedThumb, sz, _, hasStat, err := readJPEGThumbnailOrFull(context.Background(), noThumbPath, 64<<20)
	if err != nil || usedThumb || !hasStat || sz != int64(buf.Len()) || !bytes.Equal(fullData, buf.Bytes()) {
		t.Fatalf("no-thumb single-open read mismatch: err=%v usedThumb=%v gotLen=%d wantLen=%d", err, usedThumb, len(fullData), buf.Len())
	}

	// 2. JPEG with EXIF thumbnail succeeds from first 64 KiB read.
	withThumbPath := filepath.Join(dir, "withthumb.jpg")
	if err := os.WriteFile(withThumbPath, makeLargePortraitJPEG(t, 1200, 800, 6), 0o600); err != nil {
		t.Fatal(err)
	}
	thumb, _, usedThumb, _, _, _, err := readJPEGThumbnailOrFull(context.Background(), withThumbPath, 64<<20)
	if err != nil || !usedThumb || len(thumb.data) < 16 || thumb.parentMeta.Orientation != 6 {
		t.Fatalf("with-thumb read failed: err=%v usedThumb=%v ori=%d", err, usedThumb, thumb.parentMeta.Orientation)
	}
}

func TestThumbnailReleasePixelsWithAndDiskCache(t *testing.T) {
	prev := currentThumbDiskCache()
	cacheDir := filepath.Join(t.TempDir(), "thumbs")
	cache := newThumbDiskCache(cacheDir, 64<<10)
	globalThumbCacheMu.Lock()
	globalThumbCache = cache
	globalThumbCacheMu.Unlock()
	defer func() {
		globalThumbCacheMu.Lock()
		globalThumbCache = prev
		globalThumbCacheMu.Unlock()
	}()

	dir := t.TempDir()
	rawPath := filepath.Join(dir, "shot.nef")
	if err := os.WriteFile(rawPath, makeRealisticNikonNEF(t, 128<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	p := photo{Path: rawPath, Name: "shot.nef", Ext: ".nef", StatPending: true}
	res, err := decodePhotoFull(context.Background(), p, thumbnailEdge, true)
	if err != nil || res.img == nil || len(res.thumbJPEG) < 16 {
		t.Fatalf("decodePhotoFull err=%v img=%v thumbJPEG=%d", err, res.img != nil, len(res.thumbJPEG))
	}

	// Test ReleasePixelsWith shrinks cached bytes drastically and still draws cleanly.
	a := newApp()
	defer a.cancel()
	bm := ui.NewBitmap(res.img)
	b := res.img.Bounds()
	origBytes := int64(b.Dx()) * int64(b.Dy()) * 4
	key := imageKey{path: rawPath, large: false, edge: thumbnailEdge}
	entry := &imageEntry{key: key, bitmap: bm, thumbJPEG: res.thumbJPEG, bytes: origBytes}
	a.putImage(key, entry)
	if !a.releaseThumbnailPixels(entry) {
		t.Fatal("releaseThumbnailPixels returned false")
	}
	if !entry.pixelsReleased || a.cacheBytes[0] >= origBytes/4 {
		t.Fatalf("cacheBytes[0]=%d not reduced from %d", a.cacheBytes[0], origBytes)
	}
	// Headless CPU renderer draws the released bitmap via restore callback cleanly.
	tt := ui.NewTester(func() { ui.Image(bm) }, float32(b.Dx()), float32(b.Dy()))
	if out := tt.Image(); out.Bounds().Dx() != b.Dx() || out.Bounds().Dy() != b.Dy() {
		t.Fatalf("restored bitmap render bounds = %v, want %v", out.Bounds(), b)
	}

	// Wait briefly for async disk write, then verify disk cache hit and Clear().
	diskKey := thumbCacheKey(rawPath, res.statSize, res.statMod.UnixNano(), thumbnailEdge)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := cache.Get(diskKey); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := cache.Get(diskKey); !ok {
		t.Fatal("disk thumbnail cache did not persist thumbnail")
	}
	// Second decodePhotoFull hits disk cache directly.
	res2, err := decodePhotoFull(context.Background(), p, thumbnailEdge, true)
	if err != nil || res2.img == nil || res2.img.Bounds() != b {
		t.Fatalf("disk cache hit decode mismatch: err=%v bounds=%v want=%v", err, res2.img.Bounds(), b)
	}
	cache.Clear()
	if _, ok := cache.Get(diskKey); ok {
		t.Fatal("disk thumbnail cache Clear() did not remove entries")
	}
}

func TestLazyStatSortPlacesPendingLastAndUpdatesOnBatch(t *testing.T) {
	a := newApp()
	defer a.cancel()
	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	t3 := t2.Add(time.Hour)
	p1 := testPhoto("a.jpg", ".jpg", time.Time{})
	p1.Size = 0
	p1.StatPending = true
	p2 := testPhoto("b.jpg", ".jpg", t2)
	p2.Size = 500
	p2.StatPending = false
	p3 := testPhoto("c.jpg", ".jpg", time.Time{})
	p3.Size = 0
	p3.StatPending = true
	seedPhotos(a, p1, p2, p3)

	// StatPending photos must sort last in both ascending and descending directions.
	for _, sm := range []sortMode{sortSize, sortModified} {
		a.sortSig.Set(sm)
		for _, desc := range []bool{false, true} {
			a.sortDescSig.Set(desc)
			vis := a.visiblePhotos()
			if len(vis) != 3 || vis[0].Path != p2.Path {
				t.Fatalf("sort=%v desc=%v placed StatPending before known stat: got %s first", sm, desc, vis[0].Name)
			}
		}
	}

	// Applying background stat batch updates order cleanly.
	a.sortSig.Set(sortSize)
	a.sortDescSig.Set(true)
	a.applyPhotoStatBatch(map[string]photoStat{
		p1.Path: {size: 1200, modified: t3},
		p3.Path: {size: 200, modified: t1},
	})
	vis := a.visiblePhotos()
	if vis[0].Path != p1.Path || vis[1].Path != p2.Path || vis[2].Path != p3.Path {
		t.Fatalf("sortSize desc after stat batch = [%s, %s, %s], want [a, b, c]", vis[0].Name, vis[1].Name, vis[2].Name)
	}
}

func TestJPEGThumbnailAPP1Spanning64KiB(t *testing.T) {
	base := makeLargePortraitJPEG(t, 1200, 800, 6)
	// Insert a 64000-byte APP2 padding segment right after SOI so APP1 starts
	// inside the first 64 KiB (with >1 KiB left before 65536) while its IFD1
	// thumbnail tail crosses the 64 KiB boundary.
	padLen := 64000
	var framed bytes.Buffer
	framed.Write(base[:2])
	framed.Write([]byte{0xff, 0xe2})
	var segLen [2]byte
	binary.BigEndian.PutUint16(segLen[:], uint16(padLen+2))
	framed.Write(segLen[:])
	framed.Write(make([]byte, padLen))
	framed.Write(base[2:])
	data := framed.Bytes()

	if len(data) <= jpegHeaderReadLimit {
		t.Fatalf("synthetic JPEG too small: %d bytes", len(data))
	}
	if !jpegThumbPrefixNeedsMore(data[:jpegHeaderReadLimit]) {
		t.Fatal("jpegThumbPrefixNeedsMore returned false for APP1 spanning 64 KiB boundary")
	}

	path := filepath.Join(t.TempDir(), "spanning_app1.jpg")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	thumb, err := readJPEGThumbnailWithMeta(context.Background(), path)
	if err != nil || len(thumb.data) < 100 || thumb.parentMeta.Orientation != 6 {
		t.Fatalf("readJPEGThumbnailWithMeta failed across 64 KiB APP1: err=%v len=%d ori=%d",
			err, len(thumb.data), thumb.parentMeta.Orientation)
	}

	thumb2, fullData, usedThumb, sz, _, hasStat, err := readJPEGThumbnailOrFull(context.Background(), path, 64<<20)
	if err != nil || !usedThumb || fullData != nil || !hasStat || sz != int64(len(data)) || len(thumb2.data) < 100 || thumb2.parentMeta.Orientation != 6 {
		t.Fatalf("readJPEGThumbnailOrFull fell back to full read across 64 KiB APP1: usedThumb=%v fullLen=%d err=%v ori=%d",
			usedThumb, len(fullData), err, thumb2.parentMeta.Orientation)
	}
}

func TestGPUScaledBitmapSatisfiesHigherEdgeCacheLookup(t *testing.T) {
	a := newApp()
	defer a.cancel()
	p := testPhoto("upright_3000.jpg", ".jpg", time.Now())
	bm := ui.NewBitmap(image.NewNRGBA(image.Rect(0, 0, 3000, 2000)))
	key := imageKey{path: p.Path, large: true, edge: 2048}
	a.putImage(key, &imageEntry{key: key, bitmap: bm, bytes: 3000 * 2000 * 4})

	if got := a.cachedImageAtLeast(p, true, 2560); got != bm {
		t.Fatal("cachedImageAtLeast(2560) missed GPU-scaled 3000x2000 bitmap")
	}
	if got := a.cachedImageAtLeast(p, true, imageEdgeBucket(3000)); got != bm {
		t.Fatal("cachedImageAtLeast(3072) missed GPU-scaled 3000x2000 bitmap")
	}
	if got := a.cachedImageAtLeast(p, true, 3328); got != nil {
		t.Fatal("cachedImageAtLeast(3328) should miss 3000x2000 bitmap")
	}

	requested := false
	a.onImageRequest = func(string, bool) { requested = true }
	gotBM, err, pending := a.requestImage(p, true, false, true, true, imageEdgeBucket(3000))
	if gotBM != bm || err != nil || pending || requested {
		t.Fatalf("requestImage(3072) did not reuse GPU-scaled bitmap: bm=%v err=%v pending=%v requested=%v",
			gotBM == bm, err, pending, requested)
	}
}

func TestThumbnailDiskCacheAsyncClearAndStaleGen(t *testing.T) {
	cache := newThumbDiskCache(filepath.Join(t.TempDir(), "thumbs"), 64<<10)
	sample := makeLargePortraitJPEG(t, 120, 80, 1)
	k1 := thumbCacheKey("/tmp/a.nef", 1024, 1, thumbnailEdge)
	k2 := thumbCacheKey("/tmp/b.nef", 1024, 2, thumbnailEdge)

	staleGen := cache.clearGen.Load()
	cache.PutAsync(k1, sample)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := cache.Get(k1); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := cache.Get(k1); !ok {
		t.Fatal("PutAsync did not persist k1")
	}

	// ClearAsync must bump generation and remove files off-thread.
	cache.ClearAsync()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := cache.Get(k1); !ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := cache.Get(k1); ok {
		t.Fatal("ClearAsync did not remove k1")
	}

	// A stale job carrying pre-clear generation must be ignored by writeOne.
	cache.writeOne(thumbWriteJob{key: k2, data: sample, gen: staleGen})
	if _, ok := cache.Get(k2); ok {
		t.Fatal("stale-generation write resurrected entry after ClearAsync")
	}
}
