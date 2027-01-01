package main

import (
	"fmt"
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

func TestGridWheelScrollAndScrollbarDrag(t *testing.T) {
	a := newApp()
	now := time.Now()
	items := make([]photo, 0, 80)
	for i := 1; i <= 80; i++ {
		items = append(items, testPhoto(fmt.Sprintf("img_%03d.jpg", i), ".jpg", now))
	}
	seedPhotos(a, items...)
	// Keep default macOS split-view info panel open to verify scrollbar hit
	// testing does not conflict with the split handle.
	a.infoOpenSig.Set(true)
	a.modeSig.Set(viewGrid)

	tt := ui.NewTester(a.view, 1100, 500)
	firstBefore, ok := tt.Find("img_001.jpg")
	if !ok {
		t.Fatal("first grid tile not visible initially")
	}

	bounds := a.gridEl.Bounds()
	center := ui.Point{X: bounds.X + bounds.W/2, Y: bounds.Y + bounds.H/2}

	// 1. Discrete mouse wheel (Precise: false) uses GridView's native wheeler
	// glide when appScroll is false.
	tt.SendScroll(center, ui.ScrollEvent{DY: 120, Precise: false})
	tt.Advance(250 * time.Millisecond)
	if firstAfterWheel, stillVisible := tt.Find("img_001.jpg"); stillVisible && firstAfterWheel.Y >= firstBefore.Y-1 {
		t.Fatalf("grid did not scroll on discrete mouse wheel: before=%+v after=%+v", firstBefore, firstAfterWheel)
	}

	// 2. Precise trackpad scroll returns to top and scrolls down again.
	tt.SendScroll(center, ui.ScrollEvent{DY: -600, Precise: true})
	tt.Frame()
	topPos, ok := tt.Find("img_001.jpg")
	if !ok {
		t.Fatal("first grid tile did not return to top on precise scroll")
	}
	tt.SendScroll(center, ui.ScrollEvent{DY: 300, Precise: true})
	tt.Frame()
	if firstAfterPrecise, stillVisible := tt.Find("img_001.jpg"); stillVisible && firstAfterPrecise.Y >= topPos.Y-1 {
		t.Fatalf("grid did not scroll on precise trackpad scroll: before=%+v after=%+v", topPos, firstAfterPrecise)
	}

	// 3. Dragging the right-edge vertical scrollbar thumb all the way down must
	// reach the tail of the list (not merely click one page on the track).
	tt.SendScroll(center, ui.ScrollEvent{DY: -600, Precise: true})
	tt.Frame()
	tt.MoveTo(center)
	barX := bounds.X + bounds.W - 5
	barStartY := bounds.Y + 12
	barEndY := bounds.Y + bounds.H - 12
	tt.MoveTo(ui.Point{X: barX, Y: barStartY})
	tt.PressButton(ui.Point{X: barX, Y: barStartY}, 0, 1)
	tt.MoveTo(ui.Point{X: barX, Y: barEndY})
	tt.ReleaseButton(ui.Point{X: barX, Y: barEndY}, 0)
	tt.Frame()
	if _, lastVisible := tt.Find("img_080.jpg"); !lastVisible {
		t.Fatalf("dragging grid scrollbar thumb to bottom did not reach last item: bounds=%+v", bounds)
	}

	// 4. Ctrl+wheel over the grid resizes thumbnails without scrolling back up.
	tt.SendScroll(center, ui.ScrollEvent{DY: -10000, Precise: true})
	tt.Frame()
	posBeforeZoom, ok := tt.Find("img_001.jpg")
	if !ok {
		t.Fatal("first tile missing after scrolling back to top")
	}
	sizeBefore := a.gridSizeSig.Peek()
	tt.SendScroll(center, ui.ScrollEvent{Mods: ui.Ctrl, DY: -60})
	tt.Frame()
	if a.gridSizeSig.Peek() <= sizeBefore {
		t.Fatalf("Ctrl+wheel did not resize thumbnails: before=%v after=%v", sizeBefore, a.gridSizeSig.Peek())
	}
	if posAfterZoom, stillVisible := tt.Find("img_001.jpg"); !stillVisible || posAfterZoom.Y < posBeforeZoom.Y-2 {
		t.Fatalf("Ctrl+wheel unexpectedly scrolled the grid: before=%+v after=%+v", posBeforeZoom, posAfterZoom)
	}
}
