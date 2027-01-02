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

func TestSingleToGridScrollsToSelectedPhoto(t *testing.T) {
	a := newApp()
	now := time.Now()
	items := make([]photo, 0, 100)
	for i := 1; i <= 100; i++ {
		items = append(items, testPhoto(fmt.Sprintf("img_%03d.jpg", i), ".jpg", now))
	}
	seedPhotos(a, items...)
	a.modeSig.Set(viewSingle)
	tt := ui.NewTester(a.view, 1100, 560)

	// Test five positions: top (0), non-zero in row 0 (2), early-middle (14),
	// deep-middle (64), and the very last item (99).
	for _, target := range []struct {
		idx         int
		name        string
		expectTopIn bool
		checkNoRow0 bool
	}{
		{0, "img_001.jpg", true, false},
		{2, "img_003.jpg", true, false},
		{14, "img_015.jpg", false, false},
		{64, "img_065.jpg", false, true},
		{99, "img_100.jpg", false, true},
	} {
		a.modeSig.Set(viewSingle)
		a.selectVisible(a.visiblePhotos(), target.idx)
		tt.Frame()

		requested := map[string]bool{}
		a.onImageRequest = func(path string, large bool) {
			if !large {
				requested[path] = true
			}
		}

		// Switch from single view to grid view.
		a.toggleGrid()
		tt.Frame() // frame 1: computes real column count, AfterFrame stage 0 calls ScrollTo
		tt.Frame() // frame 2: jumps to target row & drops row 0, AfterFrame stage 1 flips scrollReady
		tt.Frame() // frame 3: target viewport cells decode thumbnails

		a.onImageRequest = nil

		bounds := a.gridEl.Bounds()
		tile, ok := tt.Find(target.name)
		if !ok {
			t.Fatalf("target %s (idx %d) not visible after switching to grid", target.name, target.idx)
		}
		if tile.Y < bounds.Y-1 || tile.Y+tile.H > bounds.Y+bounds.H+1 {
			t.Fatalf("target %s tile %+v outside grid viewport %+v", target.name, tile, bounds)
		}
		if !target.expectTopIn {
			// Overscan may keep nearby off-screen rows mounted above bounds.Y, so
			// verify img_001.jpg is not actually visible inside the viewport.
			if topTile, topFound := tt.Find("img_001.jpg"); topFound && topTile.Y+topTile.H > bounds.Y+1 {
				t.Fatalf("grid stayed at top when switching to %s (idx %d): topTile=%+v bounds=%+v", target.name, target.idx, topTile, bounds)
			}
		}
		if target.checkNoRow0 {
			if requested[items[0].Path] {
				t.Fatalf("row-0 tile %s was prematurely requested when jumping to %s", items[0].Name, target.name)
			}
			if !requested[items[target.idx].Path] {
				t.Fatalf("target tile %s was not requested after scrollReady flipped", target.name)
			}
		}
	}

	// Verify staying in grid view and reversing sort order scrolls the selected
	// item (img_100.jpg, now at index 0) back into view.
	a.sortDescSig.Set(true)
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("img_100.jpg"); !ok {
		t.Fatal("selected photo not scrolled into view after changing sort order in grid")
	}

	// Verify arrow navigation and Enter activation after landing in grid.
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if got := a.selectedPath(); got != items[98].Path {
		t.Fatalf("Right arrow in descending grid selected %q, want %q", got, items[98].Path)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if a.modeSig.Peek() != viewSingle {
		t.Fatal("Enter in grid did not open single view")
	}

	// Verify button click entry ("网格") also scrolls to selected photo.
	a.sortDescSig.Set(false)
	a.selectVisible(a.visiblePhotos(), 70)
	tt.Frame()
	if err := tt.Click("网格"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("img_071.jpg"); !ok {
		t.Fatal("clicking 网格 button did not scroll to img_071.jpg")
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("unexpected untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected owned writes: %v", w)
	}
}

func TestQueueFullDropAndPruneCancelWakeSignals(t *testing.T) {
	a := newApp()
	now := time.Now()
	items := []photo{
		testPhoto("a.jpg", ".jpg", now),
		testPhoto("b.jpg", ".jpg", now),
		testPhoto("c.jpg", ".jpg", now),
	}
	seedPhotos(a, items...)

	// 1. Even with 100 off-screen stale dropped paths mixed in, wakeDroppedPaths
	//    drains all of them so the in-viewport path is never starved.
	for i := 0; i < 100; i++ {
		p := fmt.Sprintf("/offscreen_%03d.jpg", i)
		_ = a.imagePathSignal(p)
		a.droppedPaths[p] = struct{}{}
	}
	sigA := a.imagePathSignal(items[0].Path)
	a.droppedPaths[items[0].Path] = struct{}{}
	a.wakeDroppedPaths()
	if sigA.Peek() != 1 || len(a.droppedPaths) != 0 {
		t.Fatalf("wakeDroppedPaths failed: sig=%d remaining=%d", sigA.Peek(), len(a.droppedPaths))
	}

	// 2. pruneImageCache cancels pending entries AND moves kept droppedPaths into
	//    pendingWakePaths, waking reused in-viewport tiles via AfterFrame with
	//    zero OwnedWrites.
	a.modeSig.Set(viewGrid)
	tt := ui.NewTester(a.view, 1000, 600)
	tt.Frame()

	reRequested := map[string]bool{}
	a.onImageRequest = func(path string, large bool) {
		if !large {
			reRequested[path] = true
		}
	}
	// Simulate both a pending entry (a.jpg) and a queue-full dropped entry (b.jpg).
	a.putImage(imageKey{path: items[0].Path, large: false, edge: thumbnailEdge}, &imageEntry{pending: true})
	a.droppedPaths[items[1].Path] = struct{}{}
	beforeRevA := a.imagePathSignal(items[0].Path).Peek()
	beforeRevB := a.imagePathSignal(items[1].Path).Peek()

	a.sortDescSig.Set(true)
	tt.Frame() // computeVisible -> pruneImageCache queues pendingWakePaths -> AfterFrame flushes
	tt.Frame() // woken cells re-run ui.Dynamic and re-request thumbnails

	if afterRev := a.imagePathSignal(items[0].Path).Peek(); afterRev <= beforeRevA {
		t.Fatalf("pruneImageCache did not wake reused pending cell: before=%d after=%d", beforeRevA, afterRev)
	}
	if afterRev := a.imagePathSignal(items[1].Path).Peek(); afterRev <= beforeRevB {
		t.Fatalf("pruneImageCache did not wake kept dropped cell: before=%d after=%d", beforeRevB, afterRev)
	}
	if !reRequested[items[0].Path] || !reRequested[items[1].Path] {
		t.Fatalf("reused in-viewport cells did not re-request thumbnails: %+v", reRequested)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("unexpected untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected owned writes: %v", w)
	}
}

func TestGridReentryResetsZoomEdgeForNextPhoto(t *testing.T) {
	a := newApp()
	now := time.Now()
	p1 := testPhoto("first.jpg", ".jpg", now)
	p2 := testPhoto("second.jpg", ".jpg", now)
	p2.Meta = metadata{Width: 6000, Height: 4000}
	seedPhotos(a, p1, p2)

	// Simulate p1 having zoomed all the way to the platform cap.
	a.zoomEdgeSig.Set(zoomEdgeState{path: p1.Path, edge: platformMaxPreviewEdge()})
	a.modeSig.Set(viewGrid)
	tt := ui.NewTester(a.view, 1000, 600)
	tt.Frame()

	// Select p2 in grid and switch back to single view via toggleGrid.
	a.selectedPathSig.Set(p2.Path)
	a.toggleGrid()
	if cur := a.zoomEdgeSig.Peek(); cur.edge != 0 {
		t.Fatalf("toggleGrid did not reset zoomEdgeSig: %+v", cur)
	}

	// Even if zoomEdgeSig still held another photo's max edge, zooming p2 must
	// still update zoomEdgeSig because it tracks path as well as edge.
	a.zoomEdgeSig.Set(zoomEdgeState{path: p1.Path, edge: platformMaxPreviewEdge()})
	a.viewer = imageViewport{
		path:     p2.Path,
		viewport: ui.Rect{W: 1000, H: 600},
		width:    2048,
		height:   1365,
		scale:    2.0,
	}
	a.notifyViewport()
	if got := a.zoomEdgeSig.Peek(); got.path != p2.Path || got.edge <= 0 {
		t.Fatalf("notifyViewport did not update zoomEdgeSig for new photo: %+v", got)
	}
	// Resetting zoom back to fit clears zoomEdgeSig so clearing cache and
	// re-zooming the same photo still triggers high-res decoding.
	a.viewer.reset()
	a.notifyViewport()
	if got := a.zoomEdgeSig.Peek(); got.edge != 0 {
		t.Fatalf("resetting zoom did not clear zoomEdgeSig: %+v", got)
	}
}
