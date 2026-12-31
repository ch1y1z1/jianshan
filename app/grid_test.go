package main

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestGridThumbnailControls(t *testing.T) {
	a := newApp()
	seedPhotos(a, testPhoto("photo.jpg", ".jpg", time.Now()))
	a.modeSig.Set(viewGrid)
	tt := ui.NewTester(a.view, 1000, 700)
	if err := tt.Click("增大缩略图"); err != nil {
		t.Fatal(err)
	}
	if a.gridSizeSig.Peek() <= defaultGridSize {
		t.Fatal("increase button did not resize thumbnails")
	}
	if err := tt.Click("减小缩略图"); err != nil {
		t.Fatal(err)
	}
	if a.gridSizeSig.Peek() != defaultGridSize {
		t.Fatal("decrease button did not resize thumbnails")
	}
	if !a.gridScroll(ui.ScrollEvent{Mods: ui.Ctrl, DY: -40}) {
		t.Fatal("Control-wheel was not handled")
	}
	tt.Frame()
	if a.gridSizeSig.Peek() <= defaultGridSize || a.selectedPath() != a.photos[0].Path || a.modeSig.Peek() != viewGrid {
		t.Fatal("resize lost the grid selection")
	}
	if a.gridScroll(ui.ScrollEvent{DY: 40}) {
		t.Fatal("ordinary scrolling was intercepted")
	}
	if err := tt.Click("复原缩略图"); err != nil {
		t.Fatal(err)
	}
	if a.gridSizeSig.Peek() != defaultGridSize {
		t.Fatal("reset did not restore the default size")
	}
}
