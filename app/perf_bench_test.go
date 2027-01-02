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
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func makeLargePortraitJPEG(tb testing.TB, w, h int, orientation uint16) []byte {
	tb.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		off := y * img.Stride
		for x := 0; x < w; x++ {
			img.Pix[off+x*4] = uint8((x * 255) / max(1, w))
			img.Pix[off+x*4+1] = uint8((y * 255) / max(1, h))
			img.Pix[off+x*4+2] = uint8((x + y) & 0xff)
			img.Pix[off+x*4+3] = 255
		}
	}
	var mainBuf bytes.Buffer
	if err := jpeg.Encode(&mainBuf, img, &jpeg.Options{Quality: 88}); err != nil {
		tb.Fatal(err)
	}
	mainJPG := mainBuf.Bytes()

	thumbImg := image.NewRGBA(image.Rect(0, 0, 160, 120))
	for y := 0; y < 120; y++ {
		for x := 0; x < 160; x++ {
			thumbImg.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y * 2), B: 120, A: 255})
		}
	}
	var thumbBuf bytes.Buffer
	if err := jpeg.Encode(&thumbBuf, thumbImg, &jpeg.Options{Quality: 80}); err != nil {
		tb.Fatal(err)
	}
	thumb := thumbBuf.Bytes()

	order := binary.LittleEndian
	ifd0Off := 8
	ifd1Off := ifd0Off + 2 + 12 + 4
	thumbOff := ifd1Off + 2 + 2*12 + 4
	tiff := make([]byte, thumbOff+len(thumb))
	copy(tiff, "II")
	order.PutUint16(tiff[2:], 42)
	order.PutUint32(tiff[4:], uint32(ifd0Off))

	order.PutUint16(tiff[ifd0Off:], 1)
	order.PutUint16(tiff[ifd0Off+2:], 0x0112)
	order.PutUint16(tiff[ifd0Off+4:], 3)
	order.PutUint32(tiff[ifd0Off+6:], 1)
	order.PutUint16(tiff[ifd0Off+10:], orientation)
	order.PutUint32(tiff[ifd0Off+14:], uint32(ifd1Off))

	order.PutUint16(tiff[ifd1Off:], 2)
	order.PutUint16(tiff[ifd1Off+2:], 0x0201)
	order.PutUint16(tiff[ifd1Off+4:], 4)
	order.PutUint32(tiff[ifd1Off+6:], 1)
	order.PutUint32(tiff[ifd1Off+10:], uint32(thumbOff))
	order.PutUint16(tiff[ifd1Off+14:], 0x0202)
	order.PutUint16(tiff[ifd1Off+16:], 4)
	order.PutUint32(tiff[ifd1Off+18:], 1)
	order.PutUint32(tiff[ifd1Off+22:], uint32(len(thumb)))
	copy(tiff[thumbOff:], thumb)

	app1 := append([]byte("Exif\x00\x00"), tiff...)
	out := make([]byte, 0, 6+len(app1)+len(mainJPG))
	out = append(out, 0xff, 0xd8, 0xff, 0xe1, byte((len(app1)+2)>>8), byte(len(app1)+2))
	out = append(out, app1...)
	out = append(out, mainJPG[2:]...)
	return out
}

// makeSyntheticRAW builds a realistic TIFF-based RAW (like Nikon NEF / Sony ARW)
// with IFD0 pointing to a small preview SubIFD and a full-size preview SubIFD,
// followed by ~24 MiB of compressed sensor payload.
func makeSyntheticRAW(tb testing.TB, sensorPayloadBytes int) []byte {
	tb.Helper()
	fullPreview := makeLargePortraitJPEG(tb, 2400, 1600, 1)
	smallPreview := makeLargePortraitJPEG(tb, 640, 426, 1)

	order := binary.LittleEndian
	// Layout:
	// [0..8)      TIFF header
	// [8..74)     IFD0: 5 entries (Width, Height, Orientation=6, SubIFDs=[sub0, sub1], JpgStart/Len none)
	// [80..122)   SubIFD0 (small preview: 0x0201/0x0202 + 0x0100/0x0101)
	// [140..182)  SubIFD1 (full preview: 0x0201/0x0202 + 0x0100/0x0101)
	// [200..208)  SubIFDs array [80, 140]
	// [256..)     smallPreview, then fullPreview, then sensorPayloadBytes
	sub0Off := 80
	sub1Off := 140
	subArrOff := 200
	smallOff := 256
	fullOff := smallOff + len(smallPreview)
	sensorOff := fullOff + len(fullPreview)

	raw := make([]byte, sensorOff+sensorPayloadBytes)
	copy(raw, "II")
	order.PutUint16(raw[2:], 42)
	order.PutUint32(raw[4:], 8)

	// IFD0: 4 entries
	order.PutUint16(raw[8:], 4)
	put := func(base, idx int, tag, typ uint16, count, val uint32) {
		at := base + 2 + idx*12
		order.PutUint16(raw[at:], tag)
		order.PutUint16(raw[at+2:], typ)
		order.PutUint32(raw[at+4:], count)
		if typ == 3 && count == 1 {
			order.PutUint16(raw[at+8:], uint16(val))
		} else {
			order.PutUint32(raw[at+8:], val)
		}
	}
	put(8, 0, 0x0100, 4, 1, 6000)
	put(8, 1, 0x0101, 4, 1, 4000)
	put(8, 2, 0x0112, 3, 1, 6)
	put(8, 3, 0x014a, 4, 2, uint32(subArrOff))
	order.PutUint32(raw[subArrOff:], uint32(sub0Off))
	order.PutUint32(raw[subArrOff+4:], uint32(sub1Off))

	// SubIFD0: small preview
	order.PutUint16(raw[sub0Off:], 4)
	put(sub0Off, 0, 0x0100, 4, 1, 640)
	put(sub0Off, 1, 0x0101, 4, 1, 426)
	put(sub0Off, 2, 0x0201, 4, 1, uint32(smallOff))
	put(sub0Off, 3, 0x0202, 4, 1, uint32(len(smallPreview)))

	// SubIFD1: full preview
	order.PutUint16(raw[sub1Off:], 4)
	put(sub1Off, 0, 0x0100, 4, 1, 2400)
	put(sub1Off, 1, 0x0101, 4, 1, 1600)
	put(sub1Off, 2, 0x0201, 4, 1, uint32(fullOff))
	put(sub1Off, 3, 0x0202, 4, 1, uint32(len(fullPreview)))

	copy(raw[smallOff:], smallPreview)
	copy(raw[fullOff:], fullPreview)
	// Seed deterministic pseudo-random bytes (with occasional 0xff 0xd8 noise) into sensor payload.
	x := uint32(0x12345678)
	for i := sensorOff; i < len(raw); i += 4 {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		if i+4 <= len(raw) {
			order.PutUint32(raw[i:], x)
		}
	}
	return raw
}

func makeBenchPhotos(n int) []photo {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	items := make([]photo, n)
	for i := 0; i < n; i++ {
		ext := ".jpg"
		if i%3 == 0 {
			ext = ".nef"
		}
		name := fmt.Sprintf("DSC_%05d%s", (i*7919)%n, ext)
		items[i] = photo{
			Path:     "/camera/DCIM/101NZ_30/" + name,
			Name:     name,
			Ext:      ext,
			Size:     int64(5_000_000 + (i%500)*10000),
			Modified: now.Add(time.Duration(i) * time.Second),
			Meta: metadata{
				Camera:      "NIKON Z 30",
				ISO:         fmt.Sprintf("ISO %d", 100*(1+(i%16))),
				Aperture:    fmt.Sprintf("f/%.1f", 1.8+float64(i%8)*0.5),
				Shutter:     fmt.Sprintf("1/%d s", 60+(i%1000)),
				FocalLength: fmt.Sprintf("%d mm", 24+(i%50)),
				Width:       5568,
				Height:      3712,
				Orientation: 6,
			},
			MetaLoaded: true,
		}
	}
	return items
}

func BenchmarkOrientImage4K(b *testing.B) {
	// Realistic 3000x2000 YCbCr image (as returned by jpegn today) rotated 90° CW.
	src := image.NewYCbCr(image.Rect(0, 0, 3000, 2000), image.YCbCrSubsampleRatio420)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = orientImage(src, 6)
	}
}

func BenchmarkDecodePortraitJPEGPreview2048(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "DSC_0001.JPG")
	if err := os.WriteFile(path, makeLargePortraitJPEG(b, 4000, 3000, 6), 0o600); err != nil {
		b.Fatal(err)
	}
	p := photo{Path: path, Name: "DSC_0001.JPG", Ext: ".jpg"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, _, _, err := decodePhotoWithMeta(context.Background(), p, 2048)
		if err != nil || img == nil {
			b.Fatal(err)
		}
		_ = ui.NewBitmap(img)
	}
}

func BenchmarkDecodePortraitJPEGThumb420(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "DSC_0001.JPG")
	if err := os.WriteFile(path, makeLargePortraitJPEG(b, 4000, 3000, 6), 0o600); err != nil {
		b.Fatal(err)
	}
	p := photo{Path: path, Name: "DSC_0001.JPG", Ext: ".jpg"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, _, _, err := decodePhotoWithMeta(context.Background(), p, thumbnailEdge)
		if err != nil || img == nil {
			b.Fatal(err)
		}
		_ = ui.NewBitmap(img)
	}
}

func BenchmarkDecodeRAWThumb420_24MB(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "DSC_0001.NEF")
	if err := os.WriteFile(path, makeSyntheticRAW(b, 24<<20), 0o600); err != nil {
		b.Fatal(err)
	}
	p := photo{Path: path, Name: "DSC_0001.NEF", Ext: ".nef"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, _, _, err := decodePhotoWithMeta(context.Background(), p, thumbnailEdge)
		if err != nil || img == nil {
			b.Fatal(err)
		}
		_ = ui.NewBitmap(img)
	}
}

func BenchmarkDecodeRAWPreview2048_24MB(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "DSC_0001.NEF")
	if err := os.WriteFile(path, makeSyntheticRAW(b, 24<<20), 0o600); err != nil {
		b.Fatal(err)
	}
	p := photo{Path: path, Name: "DSC_0001.NEF", Ext: ".nef"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, _, _, err := decodePhotoWithMeta(context.Background(), p, 2048)
		if err != nil || img == nil {
			b.Fatal(err)
		}
		_ = ui.NewBitmap(img)
	}
}

func BenchmarkSortNatural5000(b *testing.B) {
	base := makeBenchPhotos(5000)
	buf := make([]photo, len(base))
	a := newApp()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(buf, base)
		a.sortPhotosWith(buf, sortName, false)
	}
}

func BenchmarkSortShutter5000(b *testing.B) {
	base := makeBenchPhotos(5000)
	buf := make([]photo, len(base))
	a := newApp()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(buf, base)
		a.sortPhotosWith(buf, sortShutter, false)
	}
}

func BenchmarkSelectedAndVisibleLookup5000(b *testing.B) {
	a := newApp()
	items := makeBenchPhotos(5000)
	seedPhotos(a, items...)
	vis := a.visiblePhotos()
	a.selectedPathSig.Set(vis[len(vis)-1].Path)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = a.selectedPhoto()
		_ = a.currentVisibleIndex(vis)
	}
}

func BenchmarkApplyPhotoMetadata5000(b *testing.B) {
	items := makeBenchPhotos(5000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		a := newApp()
		seedPhotos(a, items...)
		for j := 0; j < len(items); j += 16 {
			end := min(j+16, len(items))
			batch := make(map[string]metadata, end-j)
			for k := j; k < end; k++ {
				batch[items[k].Path] = items[k].Meta
			}
			a.applyPhotoMetadataBatch(batch)
		}
	}
}

func BenchmarkImageCacheLookupAndTrim500(b *testing.B) {
	a := newApp()
	items := makeBenchPhotos(600)
	seedPhotos(a, items...)
	bm := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	for i := 0; i < 500; i++ {
		key := imageKey{path: items[i].Path, large: false, edge: thumbnailEdge}
		a.cacheClock++
		a.putImage(key, &imageEntry{bitmap: bm, used: a.cacheClock, bytes: 128 << 10})
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p := items[i%500]
		_ = a.cachedImageAtLeast(p, false, thumbnailEdge)
		k := imageKey{path: items[500+(i%100)].Path, large: false, edge: thumbnailEdge}
		a.cacheClock++
		a.putImage(k, &imageEntry{bitmap: bm, used: a.cacheClock, bytes: 1 << 20})
		a.trimImages(false, k)
	}
}

func BenchmarkGridThumbnailUpdateBurst(b *testing.B) {
	a := newApp()
	items := makeBenchPhotos(500)
	seedPhotos(a, items...)
	a.modeSig.Set(viewGrid)
	tt := ui.NewTester(a.view, 1200, 800)
	bm := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 120, 90)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p := items[i%40]
		key := imageKey{path: p.Path, large: false, edge: thumbnailEdge}
		a.cacheClock++
		a.putImage(key, &imageEntry{bitmap: bm, used: a.cacheClock, bytes: 43200})
		a.notifyImagePath(p.Path)
		tt.Frame()
	}
}

func BenchmarkOrientRGBA4K(b *testing.B) {
	src := image.NewRGBA(image.Rect(0, 0, 3000, 2000))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = orientImage(src, 6)
	}
}

// BenchmarkNikonNEF36MB_OldScanVsFastIndex measures a realistic 36 MiB Nikon NEF
// whose MakerNote PreviewIFD and SubIFDs sit past the 256 KiB header read limit:
// previously fastRawPreview missed all of them and fell back to embeddedJPEG.
func BenchmarkNikonNEF36MB_OldFallbackScan(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "Z8_0001.NEF")
	if err := os.WriteFile(path, makeRealisticNikonNEF(b, 35<<20), 0o600); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		data, err := embeddedJPEG(context.Background(), path)
		if err != nil || len(data) == 0 {
			b.Fatal(err)
		}
	}
}

func BenchmarkNikonNEF36MB_FastThumbCold(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "Z8_0001.NEF")
	if err := os.WriteFile(path, makeRealisticNikonNEF(b, 35<<20), 0o600); err != nil {
		b.Fatal(err)
	}
	p := photo{Path: path, Name: "Z8_0001.NEF", Ext: ".nef"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		globalRawIndex.clear()
		img, _, _, err := decodePhotoWithMeta(context.Background(), p, thumbnailEdge)
		if err != nil || img == nil {
			b.Fatal(err)
		}
		_ = ui.NewBitmap(img)
	}
}

func BenchmarkNikonNEF36MB_FastThumbCachedIndex(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "Z8_0001.NEF")
	if err := os.WriteFile(path, makeRealisticNikonNEF(b, 35<<20), 0o600); err != nil {
		b.Fatal(err)
	}
	p := photo{Path: path, Name: "Z8_0001.NEF", Ext: ".nef"}
	// Prime index cache once.
	if _, _, _, err := decodePhotoWithMeta(context.Background(), p, thumbnailEdge); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, _, _, err := decodePhotoWithMeta(context.Background(), p, thumbnailEdge)
		if err != nil || img == nil {
			b.Fatal(err)
		}
		_ = ui.NewBitmap(img)
	}
}

func BenchmarkNikonNEF36MB_FastPreview2048CachedIndex(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "Z8_0001.NEF")
	if err := os.WriteFile(path, makeRealisticNikonNEF(b, 35<<20), 0o600); err != nil {
		b.Fatal(err)
	}
	p := photo{Path: path, Name: "Z8_0001.NEF", Ext: ".nef"}
	if _, _, _, err := decodePhotoWithMeta(context.Background(), p, 2048); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, _, _, err := decodePhotoWithMeta(context.Background(), p, 2048)
		if err != nil || img == nil {
			b.Fatal(err)
		}
		_ = ui.NewBitmap(img)
	}
}
