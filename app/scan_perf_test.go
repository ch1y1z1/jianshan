package main

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestScanFolderDoesNotReadFileHeadersEagerly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "DSC_2906.JPG")
	if err := os.WriteFile(path, exifJPEG(t, binary.LittleEndian), 0o600); err != nil {
		t.Fatal(err)
	}
	items, err := scanFolder(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("len(items) = %d, want 1", len(items))
	}
	// Directory scanning must not synchronously open and read each file's bytes,
	// or opening a 452-photo camera card over Android USB/FUSE stalls for minutes.
	if items[0].MetaLoaded || items[0].Meta.Camera != "" || items[0].Meta.ISO != "" {
		t.Fatalf("scanFolder eagerly read file header metadata: loaded=%v meta=%+v", items[0].MetaLoaded, items[0].Meta)
	}
}

func TestReadPhotoMetadataAndDecodeReuse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "DSC_2906.JPG")
	if err := os.WriteFile(path, exifJPEG(t, binary.LittleEndian), 0o600); err != nil {
		t.Fatal(err)
	}
	meta, err := readPhotoMetadata(path, ".jpg")
	if err != nil {
		t.Fatal(err)
	}
	if meta.Camera != "ACME" || meta.ISO != "ISO 400" || meta.Orientation != 6 {
		t.Fatalf("readPhotoMetadata = %+v", meta)
	}
	img, decodedMeta, hasMeta, err := decodePhotoWithMeta(context.Background(), photo{Path: path, Name: "DSC_2906.JPG", Ext: ".jpg"}, 1024)
	if err != nil || img == nil {
		t.Fatalf("decodePhotoWithMeta err=%v img=%v", err, img)
	}
	if !hasMeta || decodedMeta.Camera != "ACME" || decodedMeta.ISO != "ISO 400" {
		t.Fatalf("decodePhotoWithMeta meta=%+v hasMeta=%v", decodedMeta, hasMeta)
	}
	if headerReadLimit(".jpg") > 64<<10 || headerReadLimit(".nef") > 256<<10 {
		t.Fatalf("unexpected header limits: jpg=%d nef=%d", headerReadLimit(".jpg"), headerReadLimit(".nef"))
	}
}

func TestRetryPhotoClearsCachedDecodeError(t *testing.T) {
	a := newApp()
	p := testPhoto("DSC_2906.JPG", ".jpg", time.Now())
	p2 := testPhoto("DSC_2907.JPG", ".jpg", time.Now())
	seedPhotos(a, p, p2)
	a.viewer.path = p.Path
	key := imageKey{path: p.Path, large: true}
	a.images[key] = &imageEntry{err: errors.New("read /storage/6B10-EB05/DCIM/101NZ_30/DSC_2906.JPG: input/output error")}

	tt := ui.NewTester(a.view, 900, 700)
	if !tt.HasText("无法显示这张图片") || !tt.HasText("重试") || !tt.HasText("外置读卡器连接可能已断开，插稳后可点重试") {
		t.Fatalf("error stage texts = %v", tt.Texts())
	}

	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
	if _, stillCached := a.images[key]; stillCached {
		t.Fatal("retryPhoto did not clear cached error entry")
	}

	// Navigating away and returning also clears a stale transient error.
	a.images[key] = &imageEntry{err: errors.New("read /storage/6B10-EB05/DCIM/101NZ_30/DSC_2906.JPG: input/output error")}
	a.selectRelative(1)
	tt.Frame()
	a.selectRelative(-1)
	tt.Frame()
	if _, stillCached := a.images[key]; stillCached {
		t.Fatal("navigating back did not clear stale decode error")
	}
}

func TestSortNeedsMetadata(t *testing.T) {
	for _, s := range []sortMode{sortName, sortModified, sortSize, sortType} {
		if s.needsMetadata() {
			t.Errorf("sort %v should not require EXIF metadata scan", s)
		}
	}
	for _, s := range []sortMode{sortCaptured, sortPixels, sortISO, sortAperture, sortShutter, sortFocal, sortCamera} {
		if !s.needsMetadata() {
			t.Errorf("sort %v should require EXIF metadata scan", s)
		}
	}
}

func TestApplyPhotoMetadataUpdatesInfo(t *testing.T) {
	a := newApp()
	p := photo{Path: "/tmp/a.jpg", Name: "a.jpg", Ext: ".jpg", Modified: time.Now()}
	seedPhotos(a, p)
	tt := ui.NewTester(a.view, 1000, 700)
	if tt.HasText("ISO 800") {
		t.Fatal("unexpected metadata before load")
	}
	a.applyPhotoMetadata(p.Path, metadata{Camera: "NIKON Z 30", ISO: "ISO 800", Width: 5568, Height: 3712})
	tt.Frame()
	if !a.photos[0].MetaLoaded || !tt.HasText("NIKON Z 30") || !tt.HasText("800") {
		t.Fatalf("info panel did not refresh after lazy EXIF update: texts=%v", tt.Texts())
	}
}
