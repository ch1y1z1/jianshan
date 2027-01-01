package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilterRefreshKeepsReadyCacheAndCancelsOldQueue(t *testing.T) {
	a := newApp()
	a.photos = []photo{{Path: "keep.jpg", Name: "keep.jpg", Ext: ".jpg"}, {Path: "drop.png", Name: "drop.png", Ext: ".png"}}
	ready := &imageEntry{}
	ctx, cancel := context.WithCancel(a.ctx)
	pending := &imageEntry{pending: true, cancel: cancel}
	a.images[imageKey{path: "keep.jpg"}] = ready
	a.images[imageKey{path: "keep.jpg", large: true}] = pending
	a.images[imageKey{path: "drop.png"}] = &imageEntry{}
	a.jobs <- previewJob{ctx: ctx, entry: pending}
	a.filterExtSig.Set(".jpg")
	a.visiblePhotos()
	if ctx.Err() == nil || len(a.jobs) != 0 {
		t.Fatal("old decoding work was not canceled and drained")
	}
	if len(a.images) != 1 || a.images[imageKey{path: "keep.jpg"}] != ready {
		t.Fatal("filter discarded usable cache or kept excluded images")
	}
	a.sortDescSig.Set(true)
	a.visiblePhotos()
	if a.images[imageKey{path: "keep.jpg"}] != ready {
		t.Fatal("sorting discarded reusable image data")
	}
	// Memory warning drops off-screen cached bitmaps while retaining current photo.
	a.selectedPathSig.Set("keep.jpg")
	a.images[imageKey{path: "other.jpg", large: true}] = &imageEntry{bytes: 16 << 20}
	a.handleMemoryWarning()
	if a.images[imageKey{path: "other.jpg", large: true}] != nil || a.images[imageKey{path: "keep.jpg"}] != ready {
		t.Fatal("memory warning did not drop off-screen cache cleanly")
	}
}

func jpegFixture(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestJPEGThumbnailExtraction(t *testing.T) {
	thumb := jpegFixture(t, 24, 16)
	// TIFF header, empty IFD0, then IFD1 with JPEGInterchangeFormat tags.
	tiff := make([]byte, 44)
	copy(tiff, "II")
	binary.LittleEndian.PutUint16(tiff[2:], 42)
	binary.LittleEndian.PutUint32(tiff[4:], 8)
	binary.LittleEndian.PutUint32(tiff[10:], 14)
	binary.LittleEndian.PutUint16(tiff[14:], 2)
	binary.LittleEndian.PutUint16(tiff[16:], 0x0201)
	binary.LittleEndian.PutUint16(tiff[18:], 4)
	binary.LittleEndian.PutUint32(tiff[20:], 1)
	binary.LittleEndian.PutUint32(tiff[24:], uint32(len(tiff)))
	binary.LittleEndian.PutUint16(tiff[28:], 0x0202)
	binary.LittleEndian.PutUint16(tiff[30:], 4)
	binary.LittleEndian.PutUint32(tiff[32:], 1)
	binary.LittleEndian.PutUint32(tiff[36:], uint32(len(thumb)))
	app1 := append([]byte("Exif\x00\x00"), tiff...)
	app1 = append(app1, thumb...)
	data := []byte{0xff, 0xd8, 0xff, 0xe1, byte((len(app1) + 2) >> 8), byte(len(app1) + 2)}
	data = append(data, app1...)
	got, err := jpegThumbnailFromData(data)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(got))
	if err != nil || cfg.Width != 24 || cfg.Height != 16 {
		t.Fatalf("thumbnail config = %+v, %v", cfg, err)
	}
}

// Real EXIF byte layouts, including inline SHORT values and offset RATIONALs.
// The same fixture is generated in both TIFF byte orders.
func exifJPEG(t *testing.T, order binary.ByteOrder) []byte {
	t.Helper()
	type tag struct {
		id, kind uint16
		count    uint32
		data     []byte
	}
	short := func(n uint16) []byte { b := make([]byte, 2); order.PutUint16(b, n); return b }
	rational := func(n, d uint32) []byte {
		b := make([]byte, 8)
		order.PutUint32(b, n)
		order.PutUint32(b[4:], d)
		return b
	}
	tags := []tag{
		{0x010f, 2, 5, []byte("ACME\x00")},
		{0x0112, 3, 1, short(6)},
		{0x829a, 5, 1, rational(1, 125)},
		{0x829d, 5, 1, rational(28, 10)},
		{0x8827, 3, 1, short(400)},
		{0x9003, 2, 20, []byte("2026:10:27 12:34:56\x00")},
		{0x920a, 5, 1, rational(35, 1)},
	}
	b := make([]byte, 8+2+12*len(tags)+4)
	if order == binary.LittleEndian {
		copy(b, "II")
	} else {
		copy(b, "MM")
	}
	order.PutUint16(b[2:], 42)
	order.PutUint32(b[4:], 8)
	order.PutUint16(b[8:], uint16(len(tags)))
	for i, tag := range tags {
		at := 10 + i*12
		order.PutUint16(b[at:], tag.id)
		order.PutUint16(b[at+2:], tag.kind)
		order.PutUint32(b[at+4:], tag.count)
		if len(tag.data) <= 4 {
			copy(b[at+8:at+12], tag.data)
		} else {
			order.PutUint32(b[at+8:], uint32(len(b)))
			b = append(b, tag.data...)
		}
	}
	app1 := append([]byte("Exif\x00\x00"), b...)
	out := []byte{0xff, 0xd8, 0xff, 0xe1, byte((len(app1) + 2) >> 8), byte(len(app1) + 2)}
	out = append(out, app1...)
	return append(out, jpegFixture(t, 80, 40)[2:]...)
}
func TestExifByteOrdersAndOrientation(t *testing.T) {
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		data := exifJPEG(t, order)
		m := metadataFromBytes(data, ".jpg")
		if m.Camera != "ACME" || m.ISO != "ISO 400" || m.Shutter != "1/125 s" || m.Aperture != "f/2.8" || m.FocalLength != "35 mm" || m.Orientation != 6 || m.Captured.Year() != 2026 {
			t.Fatalf("EXIF %T = %+v", order, m)
		}
		path := filepath.Join(t.TempDir(), "oriented.jpg")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		img, err := decodePhoto(context.Background(), photo{Path: path, Ext: ".jpg", Meta: m}, 4096)
		if err != nil {
			t.Fatal(err)
		}
		if b := img.Bounds(); b.Dx() != 40 || b.Dy() != 80 {
			t.Fatalf("upright dimensions = %v", b)
		}
	}
}
func TestAllExifOrientations(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 3, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 3; x++ {
			src.SetRGBA(x, y, color.RGBA{R: uint8(1 + y*3 + x), A: 255})
		}
	}
	expected := map[int][]uint8{1: {1, 2, 3, 4, 5, 6}, 2: {3, 2, 1, 6, 5, 4}, 3: {6, 5, 4, 3, 2, 1}, 4: {4, 5, 6, 1, 2, 3}, 5: {1, 4, 2, 5, 3, 6}, 6: {4, 1, 5, 2, 6, 3}, 7: {6, 3, 5, 2, 4, 1}, 8: {3, 6, 2, 5, 1, 4}}
	for o, want := range expected {
		img := orientImage(src, o)
		b := img.Bounds()
		i := 0
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				r, _, _, _ := img.At(x, y).RGBA()
				if uint8(r>>8) != want[i] {
					t.Fatalf("orientation %d pixel %d = %d want %d", o, i, r>>8, want[i])
				}
				i++
			}
		}
	}
}
func TestScanOnlyCurrentFolderWithoutDecoding(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.JPG", "b.png", "c.nef", ".hidden.jpg", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("not an image"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nested", "ignored.jpg"), jpegFixture(t, 32, 32), 0600); err != nil {
		t.Fatal(err)
	}
	items, err := scanFolder(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 || items[0].Ext != ".jpg" || !items[2].isRaw() {
		t.Fatalf("scan = %+v", items)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := scanFolderContext(ctx, dir); err != context.Canceled {
		t.Fatalf("cancellation = %v", err)
	}
}
func TestEmbeddedRawSelectsLargestCompleteJPEG(t *testing.T) {
	// APP data contains a nested JPEG ending before the outer preview's EOI.
	small := jpegFixture(t, 16, 16)
	full := jpegFixture(t, 100, 60)
	app := append([]byte{0xff, 0xe1, byte((len(small) + 2) >> 8), byte(len(small) + 2)}, small...)
	outer := append([]byte{0xff, 0xd8}, app...)
	outer = append(outer, full[2:]...)
	raw := append([]byte("camera raw header"), small...)
	raw = append(raw, outer...)
	path := filepath.Join(t.TempDir(), "photo.nef")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	preview, err := embeddedJPEG(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(preview))
	if err != nil || cfg.Width != 100 || cfg.Height != 60 {
		t.Fatalf("selected preview = %+v %v", cfg, err)
	}
	img, err := decodePhoto(context.Background(), photo{Path: path, Ext: ".nef"}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 50 || b.Dy() != 30 {
		t.Fatalf("resized RAW = %v", b)
	}
}
func TestCorruptImageAndHeaderAreRecoverable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.jpg")
	if err := os.WriteFile(path, []byte{0xff, 0xd8, 0xff, 0xe1, 0xff, 0xff}, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := decodePhoto(context.Background(), photo{Path: path, Ext: ".jpg"}, 420); err == nil {
		t.Fatal("corrupt JPEG succeeded")
	}
	if _, err := embeddedJPEG(context.Background(), path); err == nil {
		t.Fatal("corrupt RAW succeeded")
	}
	// PNG dimensions still come from the file rather than demo data.
	var data bytes.Buffer
	_ = png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 31, 17)))
	m := metadataFromBytes(data.Bytes(), ".png")
	if m.Width != 31 || m.Height != 17 || m.ISO != "" {
		t.Fatalf("PNG metadata = %+v", m)
	}
}
func TestImageCacheEvictsOldEntries(t *testing.T) {
	a := newApp()
	oldest := imageKey{path: "old", large: true}
	newest := imageKey{path: "new", large: true}
	a.images[oldest] = &imageEntry{used: 1, bytes: 100 << 20}
	a.images[newest] = &imageEntry{used: 2, bytes: 100 << 20}
	a.trimImages(true, newest)
	if a.images[oldest] != nil || a.images[newest] == nil {
		t.Fatal("preview memory budget did not keep the newest image")
	}
}

// Optional acceptance check against a real camera file, supplied explicitly
// by the developer. It never reads the user's photo library automatically.
func TestRealRAWFixture(t *testing.T) {
	path := os.Getenv("JIANSHAN_RAW_FIXTURE")
	if path == "" {
		t.Skip("set JIANSHAN_RAW_FIXTURE to a camera RAW sample")
	}
	data, err := readHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	p := photo{Path: path, Ext: strings.ToLower(filepath.Ext(path)), Meta: metadataFromBytes(data, strings.ToLower(filepath.Ext(path)))}
	img, err := decodePhoto(context.Background(), p, 420)
	if err != nil {
		t.Fatal(err)
	}
	if max(img.Bounds().Dx(), img.Bounds().Dy()) > 420 || img.Bounds().Dx() == 0 {
		t.Fatalf("RAW bounds = %v", img.Bounds())
	}
	t.Logf("RAW preview %v; metadata %+v", img.Bounds(), p.Meta)
}

func TestThumbnailDoesNotOverridePrimaryOrientation(t *testing.T) {
	b := make([]byte, 44)
	copy(b, "II")
	order := binary.LittleEndian
	order.PutUint16(b[2:], 42)
	order.PutUint32(b[4:], 8)
	// Primary IFD: orientation 6; next IFD points at an upright thumbnail.
	order.PutUint16(b[8:], 1)
	order.PutUint16(b[10:], 0x0112)
	order.PutUint16(b[12:], 3)
	order.PutUint32(b[14:], 1)
	order.PutUint16(b[18:], 6)
	order.PutUint32(b[22:], 26)
	order.PutUint16(b[26:], 1)
	order.PutUint16(b[28:], 0x0112)
	order.PutUint16(b[30:], 3)
	order.PutUint32(b[32:], 1)
	order.PutUint16(b[36:], 1)
	if m := parseTIFF(b, metadata{}); m.Orientation != 6 {
		t.Fatalf("primary orientation overwritten: %+v", m)
	}
}

func portraitJPEGWithThumbnail(t *testing.T, mainW, mainH, thumbW, thumbH int, ifd0Ori, ifd1Ori uint16) []byte {
	t.Helper()
	thumb := jpegFixture(t, thumbW, thumbH)
	mainImg := jpegFixture(t, mainW, mainH)
	order := binary.LittleEndian

	// IFD0: 1 entry (Orientation=ifd0Ori), next IFD points to IFD1.
	ifd0Off := 8
	ifd1Off := ifd0Off + 2 + 12 + 4
	ifd1Count := 2
	if ifd1Ori != 0 {
		ifd1Count = 3
	}
	thumbOff := ifd1Off + 2 + ifd1Count*12 + 4
	tiff := make([]byte, thumbOff+len(thumb))
	copy(tiff, "II")
	order.PutUint16(tiff[2:], 42)
	order.PutUint32(tiff[4:], uint32(ifd0Off))

	order.PutUint16(tiff[ifd0Off:], 1)
	order.PutUint16(tiff[ifd0Off+2:], 0x0112)
	order.PutUint16(tiff[ifd0Off+4:], 3)
	order.PutUint32(tiff[ifd0Off+6:], 1)
	order.PutUint16(tiff[ifd0Off+10:], ifd0Ori)
	order.PutUint32(tiff[ifd0Off+14:], uint32(ifd1Off))

	order.PutUint16(tiff[ifd1Off:], uint16(ifd1Count))
	at := ifd1Off + 2
	if ifd1Ori != 0 {
		order.PutUint16(tiff[at:], 0x0112)
		order.PutUint16(tiff[at+2:], 3)
		order.PutUint32(tiff[at+4:], 1)
		order.PutUint16(tiff[at+8:], ifd1Ori)
		at += 12
	}
	order.PutUint16(tiff[at:], 0x0201)
	order.PutUint16(tiff[at+2:], 4)
	order.PutUint32(tiff[at+4:], 1)
	order.PutUint32(tiff[at+8:], uint32(thumbOff))
	at += 12
	order.PutUint16(tiff[at:], 0x0202)
	order.PutUint16(tiff[at+2:], 4)
	order.PutUint32(tiff[at+4:], 1)
	order.PutUint32(tiff[at+8:], uint32(len(thumb)))
	copy(tiff[thumbOff:], thumb)

	app1 := append([]byte("Exif\x00\x00"), tiff...)
	out := []byte{0xff, 0xd8, 0xff, 0xe1, byte((len(app1) + 2) >> 8), byte(len(app1) + 2)}
	out = append(out, app1...)
	return append(out, mainImg[2:]...)
}

func TestPortraitJPEGThumbnailOrientsWithoutPreloadedMeta(t *testing.T) {
	dir := t.TempDir()
	// Unrotated landscape thumbnail (48x32) inside a portrait JPEG (120x80, Orientation=6).
	path := filepath.Join(dir, "portrait.jpg")
	if err := os.WriteFile(path, portraitJPEGWithThumbnail(t, 120, 80, 48, 32, 6, 0), 0o600); err != nil {
		t.Fatal(err)
	}
	// Simulate v0.1.15 lazy folder scan where p.Meta is empty and MetaLoaded is false.
	p := photo{Path: path, Name: "portrait.jpg", Ext: ".jpg"}
	img, meta, hasMeta, err := decodePhotoWithMeta(context.Background(), p, thumbnailEdge)
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 32 || b.Dy() != 48 {
		t.Fatalf("portrait thumbnail bounds = %v, want 32x48 upright", b)
	}
	if !hasMeta || meta.Orientation != 6 {
		t.Fatalf("expected parent EXIF metadata from thumbnail read, got hasMeta=%v meta=%+v", hasMeta, meta)
	}

	// Pre-rotated upright thumbnail (32x48) must NOT be double-rotated back to landscape.
	preRotated := filepath.Join(dir, "prerotated.jpg")
	if err := os.WriteFile(preRotated, portraitJPEGWithThumbnail(t, 120, 80, 32, 48, 6, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	img2, err := decodePhoto(context.Background(), photo{Path: preRotated, Name: "prerotated.jpg", Ext: ".jpg"}, thumbnailEdge)
	if err != nil {
		t.Fatal(err)
	}
	if b := img2.Bounds(); b.Dx() != 32 || b.Dy() != 48 {
		t.Fatalf("pre-rotated thumbnail was double-rotated: bounds = %v, want 32x48", b)
	}
}

func TestPortraitRAWWithOrientationOnePreviewUsesRAWOrientation(t *testing.T) {
	// Embedded preview JPEG has its own APP1 Orientation=1 but landscape pixels (80x40),
	// while the outer RAW TIFF IFD0 declares Orientation=6.
	order := binary.LittleEndian
	previewTiff := make([]byte, 26)
	copy(previewTiff, "II")
	order.PutUint16(previewTiff[2:], 42)
	order.PutUint32(previewTiff[4:], 8)
	order.PutUint16(previewTiff[8:], 1)
	order.PutUint16(previewTiff[10:], 0x0112)
	order.PutUint16(previewTiff[12:], 3)
	order.PutUint32(previewTiff[14:], 1)
	order.PutUint16(previewTiff[18:], 1) // Orientation=1 in preview EXIF
	app1 := append([]byte("Exif\x00\x00"), previewTiff...)
	preview := []byte{0xff, 0xd8, 0xff, 0xe1, byte((len(app1) + 2) >> 8), byte(len(app1) + 2)}
	preview = append(preview, app1...)
	preview = append(preview, jpegFixture(t, 80, 40)[2:]...)

	// Outer RAW TIFF header: Width=80, Height=40, Orientation=6.
	rawHdr := make([]byte, 8+2+3*12+4)
	copy(rawHdr, "II")
	order.PutUint16(rawHdr[2:], 42)
	order.PutUint32(rawHdr[4:], 8)
	order.PutUint16(rawHdr[8:], 3)
	putTag := func(idx int, tag, typ uint16, val uint32) {
		at := 10 + idx*12
		order.PutUint16(rawHdr[at:], tag)
		order.PutUint16(rawHdr[at+2:], typ)
		order.PutUint32(rawHdr[at+4:], 1)
		if typ == 3 {
			order.PutUint16(rawHdr[at+8:], uint16(val))
		} else {
			order.PutUint32(rawHdr[at+8:], val)
		}
	}
	putTag(0, 0x0100, 4, 80)
	putTag(1, 0x0101, 4, 40)
	putTag(2, 0x0112, 3, 6)

	path := filepath.Join(t.TempDir(), "portrait.nef")
	if err := os.WriteFile(path, append(rawHdr, preview...), 0o600); err != nil {
		t.Fatal(err)
	}
	img, err := decodePhoto(context.Background(), photo{Path: path, Name: "portrait.nef", Ext: ".nef"}, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 40 || b.Dy() != 80 {
		t.Fatalf("portrait RAW bounds = %v, want 40x80 upright", b)
	}
}

func TestTruncatedExifAndExtraFormatOrientations(t *testing.T) {
	// 1. Truncated APP1 Exif (length claims more bytes than bounded 64 KiB buffer).
	full := exifJPEG(t, binary.LittleEndian)
	// Truncate right in the middle of APP1 so i+length > len(data).
	truncated := append([]byte(nil), full[:80]...)
	binary.BigEndian.PutUint16(truncated[4:6], 60000)
	if m := parseJPEGMetadata(truncated, metadata{}); m.Orientation != 6 {
		t.Fatalf("truncated APP1 orientation = %d, want 6", m.Orientation)
	}

	// 2. Helper minimal TIFF block with Orientation=8.
	tiff8 := make([]byte, 26)
	copy(tiff8, "II")
	binary.LittleEndian.PutUint16(tiff8[2:], 42)
	binary.LittleEndian.PutUint32(tiff8[4:], 8)
	binary.LittleEndian.PutUint16(tiff8[8:], 1)
	binary.LittleEndian.PutUint16(tiff8[10:], 0x0112)
	binary.LittleEndian.PutUint16(tiff8[12:], 3)
	binary.LittleEndian.PutUint32(tiff8[14:], 1)
	binary.LittleEndian.PutUint16(tiff8[18:], 8)

	// Panasonic RW2 (magic 85) & Olympus ORF (magic RO).
	rw2 := append([]byte(nil), tiff8...)
	binary.LittleEndian.PutUint16(rw2[2:], 85)
	if m := metadataFromBytes(rw2, ".rw2"); m.Orientation != 8 {
		t.Fatalf("RW2 orientation = %d, want 8", m.Orientation)
	}
	orf := append([]byte(nil), tiff8...)
	binary.LittleEndian.PutUint16(orf[2:], 0x4f52)
	if m := metadataFromBytes(orf, ".orf"); m.Orientation != 8 {
		t.Fatalf("ORF orientation = %d, want 8", m.Orientation)
	}

	// Canon CR3 (ftyp + moov + Canon uuid + CMT1).
	box := func(typ string, payload []byte) []byte {
		b := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(b[0:4], uint32(len(b)))
		copy(b[4:8], typ)
		copy(b[8:], payload)
		return b
	}
	cmt1 := box("CMT1", tiff8)
	uuidBox := box("uuid", append(append([]byte(nil), cr3CanonUUID...), cmt1...))
	cr3 := append(box("ftyp", []byte("crx \x00\x00\x00\x01crx ")), box("moov", uuidBox)...)
	if m := metadataFromBytes(cr3, ".cr3"); m.Orientation != 8 {
		t.Fatalf("CR3 orientation = %d, want 8", m.Orientation)
	}

	// Fuji RAF (magic + embedded JPEG offset at 84).
	raf := make([]byte, 128)
	copy(raf, "FUJIFILMCCD-RAW ")
	binary.BigEndian.PutUint32(raf[84:88], 128)
	binary.BigEndian.PutUint32(raf[88:92], uint32(len(full)))
	raf = append(raf, full...)
	if m := metadataFromBytes(raf, ".raf"); m.Orientation != 6 {
		t.Fatalf("RAF orientation = %d, want 6", m.Orientation)
	}

	// WebP EXIF chunk.
	exifChunk := make([]byte, 8+len(tiff8))
	copy(exifChunk[0:4], "EXIF")
	binary.LittleEndian.PutUint32(exifChunk[4:8], uint32(len(tiff8)))
	copy(exifChunk[8:], tiff8)
	webp := make([]byte, 12+len(exifChunk))
	copy(webp[0:4], "RIFF")
	binary.LittleEndian.PutUint32(webp[4:8], uint32(4+len(exifChunk)))
	copy(webp[8:12], "WEBP")
	copy(webp[12:], exifChunk)
	if m := metadataFromBytes(webp, ".webp"); m.Orientation != 8 {
		t.Fatalf("WebP orientation = %d, want 8", m.Orientation)
	}

	// PNG eXIf chunk.
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 20, 10)))
	pb := pngBuf.Bytes()
	// Insert eXIf chunk right before the 12-byte IEND chunk.
	eXIf := make([]byte, 8+len(tiff8)+4)
	binary.BigEndian.PutUint32(eXIf[0:4], uint32(len(tiff8)))
	copy(eXIf[4:8], "eXIf")
	copy(eXIf[8:], tiff8)
	pngWithExif := append(append(append([]byte(nil), pb[:len(pb)-12]...), eXIf...), pb[len(pb)-12:]...)
	if m := metadataFromBytes(pngWithExif, ".png"); m.Orientation != 8 || m.Width != 20 || m.Height != 10 {
		t.Fatalf("PNG eXIf metadata = %+v, want Orientation=8 20x10", m)
	}

	// 3. Malformed CR3 with overflowing 64-bit extended box size must not panic.
	malformedCR3 := append(box("ftyp", []byte("crx \x00\x00\x00\x01crx ")), []byte{
		0x00, 0x00, 0x00, 0x01, 'f', 'r', 'e', 'e',
		0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xf8,
	}...)
	if m := metadataFromBytes(malformedCR3, ".cr3"); m.Orientation != 0 {
		t.Fatalf("malformed CR3 returned unexpected orientation %d", m.Orientation)
	}
}

func TestResolveEmbeddedOrientationEdgeCases(t *testing.T) {
	// Missing parent dims + already-portrait preview without EXIF tag must not double-rotate.
	if got := resolveEmbeddedOrientation(120, 160, 0, 0, 6, 0, 0); got != 1 {
		t.Fatalf("pre-rotated portrait preview with missing parent dims got %d, want 1", got)
	}
	// Missing parent dims + unrotated landscape preview must rotate by parentOri.
	if got := resolveEmbeddedOrientation(160, 120, 0, 0, 6, 0, 0); got != 6 {
		t.Fatalf("unrotated landscape preview with missing parent dims got %d, want 6", got)
	}
	// 1:1 square thumbnail with explicit IFD1 Orientation=1 must honor 1.
	if got := resolveEmbeddedOrientation(120, 120, 0, 1, 6, 1000, 1000); got != 1 {
		t.Fatalf("square thumbnail with explicit IFD1=1 got %d, want 1", got)
	}
	// 1:1 square thumbnail without IFD1 orientation follows parentOri.
	if got := resolveEmbeddedOrientation(120, 120, 0, 0, 6, 1000, 1000); got != 6 {
		t.Fatalf("square thumbnail without IFD1 orientation got %d, want 6", got)
	}
}

func TestJPEGIFD1DoesNotPollutePrimaryMetadata(t *testing.T) {
	// Construct a JPEG where IFD0 has NO Orientation/Width/Height and IFD1
	// carries thumbnail dims (160x120) and Orientation=6; APP1 must not leak
	// IFD1 tags onto the primary image.
	order := binary.LittleEndian
	ifd0Off := 8
	ifd1Off := ifd0Off + 2 + 12 + 4
	tiff := make([]byte, ifd1Off+2+3*12+4)
	copy(tiff, "II")
	order.PutUint16(tiff[2:], 42)
	order.PutUint32(tiff[4:], uint32(ifd0Off))
	// IFD0: Make="TEST", next=ifd1Off
	order.PutUint16(tiff[ifd0Off:], 1)
	order.PutUint16(tiff[ifd0Off+2:], 0x010f)
	order.PutUint16(tiff[ifd0Off+4:], 2)
	order.PutUint32(tiff[ifd0Off+6:], 4)
	copy(tiff[ifd0Off+10:ifd0Off+14], "ACM\x00")
	order.PutUint32(tiff[ifd0Off+14:], uint32(ifd1Off))
	// IFD1: Width=160, Height=120, Orientation=6
	order.PutUint16(tiff[ifd1Off:], 3)
	put := func(idx int, tag, typ uint16, val uint32) {
		at := ifd1Off + 2 + idx*12
		order.PutUint16(tiff[at:], tag)
		order.PutUint16(tiff[at+2:], typ)
		order.PutUint32(tiff[at+4:], 1)
		if typ == 3 {
			order.PutUint16(tiff[at+8:], uint16(val))
		} else {
			order.PutUint32(tiff[at+8:], val)
		}
	}
	put(0, 0x0100, 4, 160)
	put(1, 0x0101, 4, 120)
	put(2, 0x0112, 3, 6)

	app1 := append([]byte("Exif\x00\x00"), tiff...)
	jpg := []byte{0xff, 0xd8, 0xff, 0xe1, byte((len(app1) + 2) >> 8), byte(len(app1) + 2)}
	jpg = append(jpg, app1...)
	m := parseJPEGMetadata(jpg, metadata{})
	if m.Orientation != 0 || m.Width != 0 || m.Height != 0 || m.Camera != "ACM" {
		t.Fatalf("IFD1 leaked into primary JPEG metadata: %+v", m)
	}
}

func TestSeekedMetadataBeyondHeaderLimit(t *testing.T) {
	dir := t.TempDir()
	tiff8 := make([]byte, 26)
	copy(tiff8, "II")
	binary.LittleEndian.PutUint16(tiff8[2:], 42)
	binary.LittleEndian.PutUint32(tiff8[4:], 8)
	binary.LittleEndian.PutUint16(tiff8[8:], 1)
	binary.LittleEndian.PutUint16(tiff8[10:], 0x0112)
	binary.LittleEndian.PutUint16(tiff8[12:], 3)
	binary.LittleEndian.PutUint32(tiff8[14:], 1)
	binary.LittleEndian.PutUint16(tiff8[18:], 8)

	// 1. JPEG with >64 KiB leading non-Exif APP2 segments before APP1 Exif.
	app2Payload := make([]byte, 40000)
	app2 := append([]byte{0xff, 0xe2, byte((len(app2Payload) + 2) >> 8), byte(len(app2Payload) + 2)}, app2Payload...)
	app1Payload := append([]byte("Exif\x00\x00"), tiff8...)
	app1 := append([]byte{0xff, 0xe1, byte((len(app1Payload) + 2) >> 8), byte(len(app1Payload) + 2)}, app1Payload...)
	jpg := []byte{0xff, 0xd8}
	jpg = append(jpg, app2...)
	jpg = append(jpg, app2...)
	jpg = append(jpg, app1...)
	jpg = append(jpg, jpegFixture(t, 40, 20)[2:]...)
	jpgPath := filepath.Join(dir, "late-exif.jpg")
	if err := os.WriteFile(jpgPath, jpg, 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := readPhotoMetadata(jpgPath, ".jpg"); err != nil || m.Orientation != 8 {
		t.Fatalf("late JPEG EXIF = %+v, err=%v", m, err)
	}
	// Plain JPEG >64 KiB without EXIF (SOS already in prefix) must not need seek.
	plainNoExif := append(jpegFixture(t, 40, 20), make([]byte, 70<<10)...)
	if _, needs := jpegPrefixNeedsSeek(plainNoExif[:jpegHeaderReadLimit]); needs {
		t.Fatal("plain JPEG with SOS in prefix unnecessarily requested seek")
	}

	// 2. TIFF/DNG with IFD0 placed past rawHeaderReadLimit (256 KiB).
	ifdOff := rawHeaderReadLimit + 4096
	lateTiff := make([]byte, ifdOff+len(tiff8))
	copy(lateTiff, "II")
	binary.LittleEndian.PutUint16(lateTiff[2:], 42)
	binary.LittleEndian.PutUint32(lateTiff[4:], uint32(ifdOff))
	copy(lateTiff[ifdOff:], tiff8[8:])
	tiffPath := filepath.Join(dir, "late-ifd0.dng")
	if err := os.WriteFile(tiffPath, lateTiff, 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := readPhotoMetadata(tiffPath, ".dng"); err != nil || m.Orientation != 8 {
		t.Fatalf("late TIFF IFD0 = %+v, err=%v", m, err)
	}

	// 3. Canon CR3 with moov box placed after >256 KiB mdat.
	box := func(typ string, payload []byte) []byte {
		b := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(b[0:4], uint32(len(b)))
		copy(b[4:8], typ)
		copy(b[8:], payload)
		return b
	}
	cmt1 := box("CMT1", tiff8)
	uuidBox := box("uuid", append(append([]byte(nil), cr3CanonUUID...), cmt1...))
	cr3 := append(box("ftyp", []byte("crx \x00\x00\x00\x01crx ")), box("mdat", make([]byte, rawHeaderReadLimit+1024))...)
	cr3 = append(cr3, box("moov", uuidBox)...)
	cr3Path := filepath.Join(dir, "trailing-moov.cr3")
	if err := os.WriteFile(cr3Path, cr3, 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := readPhotoMetadata(cr3Path, ".cr3"); err != nil || m.Orientation != 8 {
		t.Fatalf("trailing CR3 moov = %+v, err=%v", m, err)
	}

	// 4. Fuji RAF with embedded JPEG starting near the end of 256 KiB prefix.
	rafOff := rawHeaderReadLimit - 16
	raf := make([]byte, rafOff)
	copy(raf, "FUJIFILMCCD-RAW ")
	emb := exifJPEG(t, binary.LittleEndian)
	binary.BigEndian.PutUint32(raf[84:88], uint32(rafOff))
	binary.BigEndian.PutUint32(raf[88:92], uint32(len(emb)))
	raf = append(raf, emb...)
	rafPath := filepath.Join(dir, "near-tail.raf")
	if err := os.WriteFile(rafPath, raf, 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := readPhotoMetadata(rafPath, ".raf"); err != nil || m.Orientation != 6 {
		t.Fatalf("near-tail RAF = %+v, err=%v", m, err)
	}

	// 5. PNG with eXIf chunk past 256 KiB.
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 20, 10)))
	pb := pngBuf.Bytes()
	fillerLen := rawHeaderReadLimit + 1024
	filler := make([]byte, 8+fillerLen+4)
	binary.BigEndian.PutUint32(filler[0:4], uint32(fillerLen))
	copy(filler[4:8], "zTXt")
	eXIf := make([]byte, 8+len(tiff8)+4)
	binary.BigEndian.PutUint32(eXIf[0:4], uint32(len(tiff8)))
	copy(eXIf[4:8], "eXIf")
	copy(eXIf[8:], tiff8)
	latePNG := append(append([]byte(nil), pb[:len(pb)-12]...), filler...)
	latePNG = append(latePNG, eXIf...)
	latePNG = append(latePNG, pb[len(pb)-12:]...)
	pngPath := filepath.Join(dir, "late-exif.png")
	if err := os.WriteFile(pngPath, latePNG, 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := readPhotoMetadata(pngPath, ".png"); err != nil || m.Orientation != 8 || m.Width != 20 || m.Height != 10 {
		t.Fatalf("late PNG eXIf = %+v, err=%v", m, err)
	}

	// 6. WebP with VP8X EXIF flag + "Exif\x00\x00" prefixed EXIF chunk past 256 KiB.
	vp8x := make([]byte, 18)
	copy(vp8x[0:4], "VP8X")
	binary.LittleEndian.PutUint32(vp8x[4:8], 10)
	vp8x[8] = 0x08 // EXIF flag
	vp8Body := make([]byte, rawHeaderReadLimit+1024)
	vp8Chunk := make([]byte, 8+len(vp8Body))
	copy(vp8Chunk[0:4], "VP8 ")
	binary.LittleEndian.PutUint32(vp8Chunk[4:8], uint32(len(vp8Body)))
	exifData := append([]byte("Exif\x00\x00"), tiff8...)
	exifChunk := make([]byte, 8+len(exifData))
	copy(exifChunk[0:4], "EXIF")
	binary.LittleEndian.PutUint32(exifChunk[4:8], uint32(len(exifData)))
	copy(exifChunk[8:], exifData)
	body := append(append(append([]byte("WEBP"), vp8x...), vp8Chunk...), exifChunk...)
	lateWebP := make([]byte, 8+len(body))
	copy(lateWebP[0:4], "RIFF")
	binary.LittleEndian.PutUint32(lateWebP[4:8], uint32(len(body)))
	copy(lateWebP[8:], body)
	webpPath := filepath.Join(dir, "late-exif.webp")
	if err := os.WriteFile(webpPath, lateWebP, 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := readPhotoMetadata(webpPath, ".webp"); err != nil || m.Orientation != 8 {
		t.Fatalf("late WebP EXIF = %+v, err=%v", m, err)
	}
	// WebP without VP8X EXIF flag must not request seek.
	vp8xNoFlag := append([]byte(nil), lateWebP[:rawHeaderReadLimit]...)
	vp8xNoFlag[20] = 0
	if _, needs := webpPrefixNeedsSeek(vp8xNoFlag); needs {
		t.Fatal("WebP without VP8X EXIF flag unnecessarily requested seek")
	}
}

func TestDownscaleAndOrientRGBAAllOrientations(t *testing.T) {
	// Distinct colors in the four quadrants so every rotation/flip is unambiguous.
	makeSrc := func(w, h int) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				var c color.RGBA
				switch {
				case x < w/2 && y < h/2:
					c = color.RGBA{R: 220, G: 20, B: 20, A: 255} // top-left: red
				case x >= w/2 && y < h/2:
					c = color.RGBA{R: 20, G: 220, B: 20, A: 255} // top-right: green
				case x < w/2 && y >= h/2:
					c = color.RGBA{R: 20, G: 20, B: 220, A: 255} // bottom-left: blue
				default:
					c = color.RGBA{R: 220, G: 220, B: 20, A: 255} // bottom-right: yellow
				}
				img.SetRGBA(x, y, c)
			}
		}
		return img
	}

	cases := []struct {
		name                 string
		srcW, srcH           int
		dstW, dstH           int
		toleranceChannelDiff int
	}{
		{"area_>=2x", 80, 40, 20, 10, 0},
		{"bilinear_<2x", 60, 40, 40, 26, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := makeSrc(tc.srcW, tc.srcH)
			for o := 1; o <= 8; o++ {
				fused := downscaleAndOrientRGBA(src, tc.dstW, tc.dstH, o)
				ref := orientRGBA(downscaleAndOrientRGBA(src, tc.dstW, tc.dstH, 1), o)
				if fused.Bounds() != ref.Bounds() {
					t.Fatalf("o=%d bounds=%v want %v", o, fused.Bounds(), ref.Bounds())
				}
				b := fused.Bounds()
				for y := 0; y < b.Dy(); y++ {
					for x := 0; x < b.Dx(); x++ {
						fc := fused.RGBAAt(x, y)
						rc := ref.RGBAAt(x, y)
						diff := func(a, b uint8) int {
							if a > b {
								return int(a - b)
							}
							return int(b - a)
						}
						if diff(fc.R, rc.R) > tc.toleranceChannelDiff ||
							diff(fc.G, rc.G) > tc.toleranceChannelDiff ||
							diff(fc.B, rc.B) > tc.toleranceChannelDiff ||
							diff(fc.A, rc.A) > tc.toleranceChannelDiff {
							t.Fatalf("o=%d (%d,%d) got %+v want %+v", o, x, y, fc, rc)
						}
					}
				}
			}
		})
	}
}

func TestOrientYCbCrAllOrientations(t *testing.T) {
	for _, ratio := range []image.YCbCrSubsampleRatio{
		image.YCbCrSubsampleRatio444,
		image.YCbCrSubsampleRatio422,
		image.YCbCrSubsampleRatio420,
	} {
		src := image.NewYCbCr(image.Rect(0, 0, 12, 8), ratio)
		for y := 0; y < 8; y++ {
			for x := 0; x < 12; x++ {
				src.Y[src.YOffset(x, y)] = uint8(40 + x*12 + y*8)
				ci := src.COffset(x, y)
				src.Cb[ci] = uint8(100 + x*4)
				src.Cr[ci] = uint8(140 - y*5)
			}
		}
		for o := 2; o <= 8; o++ {
			got := orientYCbCr(src, o)
			// Compare against reference RGBA conversion followed by orientRGBA.
			rgba := image.NewRGBA(src.Bounds())
			for y := 0; y < 8; y++ {
				for x := 0; x < 12; x++ {
					rgba.Set(x, y, src.At(x, y))
				}
			}
			want := orientRGBA(rgba, o)
			if got.Bounds() != want.Bounds() || !bytes.Equal(got.Pix, want.Pix) {
				t.Fatalf("ratio=%v o=%d pixel mismatch", ratio, o)
			}
		}
	}
}

func TestFastRawPreviewTIFFAndRAFAndCR3(t *testing.T) {
	dir := t.TempDir()

	// 1. TIFF-based RAW with small (640x426) and large (2400x1600) SubIFD previews.
	nefPath := filepath.Join(dir, "sample.nef")
	if err := os.WriteFile(nefPath, makeSyntheticRAW(t, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	thumbBytes, meta, hasMeta, ok := fastRawPreview(context.Background(), nefPath, ".nef", thumbnailEdge)
	if !ok || !hasMeta || meta.Orientation != 6 {
		t.Fatalf("fastRawPreview thumb failed: ok=%v hasMeta=%v meta=%+v", ok, hasMeta, meta)
	}
	if w, h, wok := jpegDimensions(thumbBytes); !wok || w != 640 || h != 426 {
		t.Fatalf("thumb preview dims = %dx%d (ok=%v), want 640x426", w, h, wok)
	}
	largeBytes, _, _, ok := fastRawPreview(context.Background(), nefPath, ".nef", 2048)
	if !ok {
		t.Fatal("fastRawPreview large failed")
	}
	if w, h, wok := jpegDimensions(largeBytes); !wok || w != 2400 || h != 1600 {
		t.Fatalf("large preview dims = %dx%d (ok=%v), want 2400x1600", w, h, wok)
	}

	// 2. Fuji RAF direct offset seek.
	emb := exifJPEG(t, binary.LittleEndian)
	raf := make([]byte, 128)
	copy(raf, "FUJIFILMCCD-RAW ")
	binary.BigEndian.PutUint32(raf[84:88], 128)
	binary.BigEndian.PutUint32(raf[88:92], uint32(len(emb)))
	raf = append(raf, emb...)
	raf = append(raf, make([]byte, 512<<10)...)
	rafPath := filepath.Join(dir, "sample.raf")
	if err := os.WriteFile(rafPath, raf, 0o600); err != nil {
		t.Fatal(err)
	}
	rafJPG, rafMeta, _, ok := fastRawPreview(context.Background(), rafPath, ".raf", 2048)
	if !ok || rafMeta.Orientation != 6 {
		t.Fatalf("fastRawPreview RAF failed: ok=%v meta=%+v", ok, rafMeta)
	}
	if w, h, wok := jpegDimensions(rafJPG); !wok || w != 80 || h != 40 {
		t.Fatalf("RAF preview dims = %dx%d (ok=%v), want 80x40", w, h, wok)
	}

	// 3. Canon CR3 with PRVW box skipping large mdat.
	box := func(typ string, payload []byte) []byte {
		b := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(b[0:4], uint32(len(b)))
		copy(b[4:8], typ)
		copy(b[8:], payload)
		return b
	}
	prvwPayload := append(make([]byte, 16), jpegFixture(t, 320, 200)...)
	prvwUUID := box("uuid", append(append([]byte(nil), cr3PreviewUUID...), box("PRVW", prvwPayload)...))
	cr3 := append(box("ftyp", []byte("crx \x00\x00\x00\x01crx ")), prvwUUID...)
	cr3 = append(cr3, box("mdat", make([]byte, 512<<10))...)
	cr3Path := filepath.Join(dir, "sample.cr3")
	if err := os.WriteFile(cr3Path, cr3, 0o600); err != nil {
		t.Fatal(err)
	}
	cr3JPG, _, _, ok := fastRawPreview(context.Background(), cr3Path, ".cr3", 2048)
	if !ok {
		t.Fatal("fastRawPreview CR3 failed")
	}
	if w, h, wok := jpegDimensions(cr3JPG); !wok || w != 320 || h != 200 {
		t.Fatalf("CR3 preview dims = %dx%d (ok=%v), want 320x200", w, h, wok)
	}
}

func TestNaturalCompareAndPerPathSignalIsolation(t *testing.T) {
	if naturalCompare("IMG_2.JPG", "img_10.jpg") >= 0 {
		t.Fatal("ASCII naturalCompare failed on IMG_2 vs img_10")
	}
	if naturalCompare("照片2.jpg", "照片10.jpg") >= 0 {
		t.Fatal("Unicode naturalCompare failed on 照片2 vs 照片10")
	}
	if naturalCompare("DSC_002.JPG", "DSC_2.JPG") == 0 {
		t.Fatal("naturalCompare did not break tie stably")
	}

	// Verify O(1) LRU promotes touched entry and per-path signal is isolated.
	a := newApp()
	k1 := imageKey{path: "a.jpg", large: true, edge: 2048}
	k2 := imageKey{path: "b.jpg", large: true, edge: 2048}
	k3 := imageKey{path: "c.jpg", large: true, edge: 2048}
	a.putImage(k1, &imageEntry{bytes: 90 << 20})
	a.putImage(k2, &imageEntry{bytes: 90 << 20})
	// Touch k1 so k2 becomes the LRU tail.
	a.touchImageEntry(a.images[k1])
	a.putImage(k3, &imageEntry{bytes: 90 << 20})
	a.trimImages(true, k3)
	if a.images[k2] != nil || a.images[k1] == nil || a.images[k3] == nil {
		t.Fatalf("LRU eviction evicted wrong entry: k1=%v k2=%v k3=%v", a.images[k1] != nil, a.images[k2] != nil, a.images[k3] != nil)
	}

	sigA := a.imagePathSignal("a.jpg")
	sigB := a.imagePathSignal("b.jpg")
	a.notifyImagePath("a.jpg")
	if sigA.Peek() != 1 || sigB.Peek() != 0 {
		t.Fatalf("per-path signal leaked: sigA=%d sigB=%d", sigA.Peek(), sigB.Peek())
	}
}
