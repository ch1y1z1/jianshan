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
	a.infoOpenSig.Set(false)
	a.modeSig.Set(viewGrid)

	tt := ui.NewTester(a.view, 900, 500)
	firstBefore, ok := tt.Find("img_001.jpg")
	if !ok {
		t.Fatal("first grid tile not visible initially")
	}

	// Ordinary vertical wheel scrolling must scroll the grid instead of being
	// swallowed by Ctrl+wheel thumbnail zoom handling.
	center := ui.Point{X: 400, Y: 250}
	tt.SendScroll(center, ui.ScrollEvent{DY: 300, Precise: true})
	tt.Frame()
	if firstAfter, stillVisible := tt.Find("img_001.jpg"); stillVisible && firstAfter.Y >= firstBefore.Y-1 {
		t.Fatalf("grid did not scroll on vertical wheel: before=%+v after=%+v", firstBefore, firstAfter)
	}

	// Scroll back to top, then verify dragging the vertical scrollbar scrolls too.
	tt.SendScroll(center, ui.ScrollEvent{DY: -600, Precise: true})
	tt.Frame()
	topPos, ok := tt.Find("img_001.jpg")
	if !ok {
		t.Fatal("first grid tile did not return to top")
	}
	bounds := a.gridEl.Bounds()
	// Hover over the grid so overlay scrollbars become active, then drag the
	// right-edge vertical scrollbar thumb downward.
	tt.MoveTo(center)
	barX := bounds.X + bounds.W - 5
	barStartY := bounds.Y + 30
	barEndY := bounds.Y + bounds.H - 40
	tt.MoveTo(ui.Point{X: barX, Y: barStartY})
	tt.PressButton(ui.Point{X: barX, Y: barStartY}, 0, 1)
	tt.MoveTo(ui.Point{X: barX, Y: barEndY})
	tt.ReleaseButton(ui.Point{X: barX, Y: barEndY}, 0)
	tt.Frame()
	if afterDrag, stillVisible := tt.Find("img_001.jpg"); stillVisible && afterDrag.Y >= topPos.Y-1 {
		t.Fatalf("dragging grid scrollbar did not scroll: before=%+v after=%+v bounds=%+v", topPos, afterDrag, bounds)
	}

	// Ctrl+wheel over the grid must still resize thumbnails via the wrapper.
	sizeBefore := a.gridSizeSig.Peek()
	tt.SendScroll(center, ui.ScrollEvent{Mods: ui.Ctrl, DY: -60})
	tt.Frame()
	if a.gridSizeSig.Peek() <= sizeBefore {
		t.Fatalf("Ctrl+wheel did not resize thumbnails: before=%v after=%v", sizeBefore, a.gridSizeSig.Peek())
	}
}
