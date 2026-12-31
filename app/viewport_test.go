package main

import (
	"image"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestPhotoViewportInteractions(t *testing.T) {
	a := newApp()
	p1 := testPhoto("photo.jpg", ".jpg", time.Now())
	p2 := testPhoto("photo2.jpg", ".jpg", time.Now().Add(time.Minute))
	seedPhotos(a, p1, p2)
	a.images[imageKey{path: p1.Path, large: true}] = &imageEntry{bitmap: ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1200, 800)))}
	a.images[imageKey{path: p2.Path, large: true}] = &imageEntry{bitmap: ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1200, 800)))}
	tt := ui.NewTester(a.view, 1000, 700)
	tt.Frame()
	r, ok := tt.Find("图片预览")
	if !ok {
		t.Fatal("photo canvas is absent")
	}
	fit := a.viewer.currentScale()
	tt.SendScroll(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}, ui.ScrollEvent{DY: -80})
	if a.viewer.currentScale() <= fit {
		t.Fatal("wheel did not zoom the photo")
	}
	if err := tt.Click("适合窗口"); err != nil {
		t.Fatal(err)
	}
	if a.viewer.scale != 0 {
		t.Fatal("fit did not restore automatic scaling")
	}

	// Control-drag zooms to the selected part, retaining its center.
	imageRect := a.viewer.imageRect()
	x, y := imageRect.X+imageRect.W/4, imageRect.Y+imageRect.H/4
	for _, ev := range []ui.PointerEvent{
		{Kind: ui.PointerPress, X: x, Y: y, Mods: ui.Ctrl},
		{Kind: ui.PointerMove, X: x + imageRect.W/3, Y: y + imageRect.H/3, Mods: ui.Ctrl},
		{Kind: ui.PointerRelease, X: x + imageRect.W/3, Y: y + imageRect.H/3, Mods: ui.Ctrl},
	} {
		if !a.photoPointer(ev) {
			t.Fatal("box gesture was not handled")
		}
	}
	if a.viewer.currentScale() <= fit || a.viewer.boxing || a.viewer.pressed {
		t.Fatal("box zoom did not finish")
	}
	tt.Key(0, ui.Key0)
	if a.viewer.scale != 0 || a.viewer.pan != (ui.Point{}) {
		t.Fatal("0 did not reset the view")
	}

	// Touch pinch zooms, and touch double-tap toggles zoom without leaving single view.
	a.photoPinch(ui.Pinch{X: r.W / 2, Y: r.H / 2, Scale: 1.5})
	if !a.viewer.isZoomed() {
		t.Fatal("pinch did not zoom the photo")
	}
	a.photoPointer(ui.PointerEvent{Kind: ui.PointerPress, X: r.W / 2, Y: r.H / 2, Pointer: ui.PointerTouch, Clicks: 2})
	a.photoPointer(ui.PointerEvent{Kind: ui.PointerRelease, X: r.W / 2, Y: r.H / 2, Pointer: ui.PointerTouch, Clicks: 2})
	if a.viewer.isZoomed() || a.modeSig.Peek() != viewSingle {
		t.Fatal("touch double-tap did not reset zoom in single view")
	}

	// Touch swipe left at fit scale advances to next photo.
	a.photoPointer(ui.PointerEvent{Kind: ui.PointerPress, X: 300, Y: 200, Pointer: ui.PointerTouch})
	a.photoPointer(ui.PointerEvent{Kind: ui.PointerMove, X: 180, Y: 205, Pointer: ui.PointerTouch})
	a.photoPointer(ui.PointerEvent{Kind: ui.PointerRelease, X: 180, Y: 205, Pointer: ui.PointerTouch})
	if a.selectedPath() != p2.Path {
		t.Fatalf("touch swipe selected %q, want %q", a.selectedPath(), p2.Path)
	}
	// Swipe back right.
	a.photoPointer(ui.PointerEvent{Kind: ui.PointerPress, X: 180, Y: 200, Pointer: ui.PointerTouch})
	a.photoPointer(ui.PointerEvent{Kind: ui.PointerMove, X: 300, Y: 202, Pointer: ui.PointerTouch})
	a.photoPointer(ui.PointerEvent{Kind: ui.PointerRelease, X: 300, Y: 202, Pointer: ui.PointerTouch})
	if a.selectedPath() != p1.Path {
		t.Fatalf("touch swipe right selected %q, want %q", a.selectedPath(), p1.Path)
	}
	tt.Frame()

	// Mouse double click returns to grid, and grid double click reopens single view.
	r, ok = tt.Find("图片预览")
	if !ok {
		t.Fatal("photo canvas is absent before double click")
	}
	tt.PressButton(r.Center(), 0, 1)
	tt.ReleaseButton(r.Center(), 0)
	tt.PressButton(r.Center(), 0, 2)
	tt.ReleaseButton(r.Center(), 0)
	if a.modeSig.Peek() != viewGrid {
		t.Fatalf("double click did not return to the grid: r=%+v viewer=%+v", r, a.viewer)
	}
	cell, ok := tt.Find("photo.jpg")
	if !ok {
		t.Fatal("grid cell photo.jpg is absent")
	}
	tt.PressButton(cell.Center(), 0, 1)
	tt.ReleaseButton(cell.Center(), 0)
	tt.PressButton(cell.Center(), 0, 2)
	tt.ReleaseButton(cell.Center(), 0)
	if a.modeSig.Peek() != viewSingle {
		t.Fatal("grid double click did not reopen the photo")
	}
	if len(tt.Untracked()) > 0 || len(tt.OwnedWrites()) > 0 {
		t.Fatalf("reactive warnings: untracked=%v owned=%v", tt.Untracked(), tt.OwnedWrites())
	}
}
