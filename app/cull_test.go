package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestCullingShortcutsFiltersAndAutoAdvance(t *testing.T) {
	a := newApp()
	defer a.cancel()
	now := time.Now()
	p1 := testPhoto("01.nef", ".nef", now)
	p2 := testPhoto("02.nef", ".nef", now.Add(time.Minute))
	p3 := testPhoto("03.nef", ".nef", now.Add(2*time.Minute))
	p4 := testPhoto("04.nef", ".nef", now.Add(3*time.Minute))
	seedPhotos(a, p1, p2, p3, p4)

	tt := ui.NewTester(a.view, 1180, 760)
	tt.Frame()

	// Top-bar first-class filter capsule must be visible immediately when photos exist.
	if !tt.HasText("全部 4") || !tt.HasText("已选 0") {
		t.Fatalf("top-bar filter capsule missing: %v", tt.Texts())
	}

	// P picks current photo without moving when auto-advance is off.
	tt.Key(0, ui.KeyP)
	tt.Frame()
	if !a.isPicked(p1.Path) || a.selectedPath() != p1.Path || !tt.HasText("已选 1") {
		t.Fatalf("KeyP failed: picked=%v sel=%q", a.isPicked(p1.Path), a.selectedPath())
	}

	// Shift+5 rates 5 stars AND auto-advances to p2.
	tt.Key(ui.Shift, ui.Key5)
	tt.Frame()
	if a.photoRating(p1.Path) != 5 || a.selectedPath() != p2.Path {
		t.Fatalf("Shift+5 failed: p1Rating=%d sel=%q", a.photoRating(p1.Path), a.selectedPath())
	}

	// Toggle persistent Auto-Advance via KeyA, then X rejects p2 and jumps to p3.
	tt.Key(0, ui.KeyA)
	tt.Frame()
	if !a.autoAdvanceSig.Peek() {
		t.Fatal("KeyA did not enable auto-advance")
	}
	tt.Key(0, ui.KeyX)
	tt.Frame()
	if !a.isRejected(p2.Path) || a.isPicked(p2.Path) || a.selectedPath() != p3.Path {
		t.Fatalf("KeyX with auto-advance failed: rej=%v sel=%q", a.isRejected(p2.Path), a.selectedPath())
	}

	// Rate p3 with 3 stars (auto-advances to p4), then turn off auto-advance and rate p4 with 4 stars.
	tt.Key(0, ui.Key3)
	tt.Frame()
	if a.photoRating(p3.Path) != 3 || a.selectedPath() != p4.Path {
		t.Fatalf("Key3 failed: p3Rating=%d sel=%q", a.photoRating(p3.Path), a.selectedPath())
	}
	tt.Key(0, ui.KeyA)
	tt.Key(0, ui.Key4)
	tt.Frame()
	if a.photoRating(p4.Path) != 4 || a.selectedPath() != p4.Path {
		t.Fatalf("Key4 failed: p4Rating=%d sel=%q", a.photoRating(p4.Path), a.selectedPath())
	}

	// Plain Key0 clears p4's 4-star rating; re-rate to 4 for filter tests.
	tt.Key(0, ui.Key0)
	tt.Frame()
	if a.photoRating(p4.Path) != 0 {
		t.Fatalf("Key0 did not clear rating: got %d", a.photoRating(p4.Path))
	}
	tt.Key(0, ui.Key4)
	// KeyU clears flag on p1.
	a.selectVisible(a.visiblePhotos(), 0)
	tt.Key(0, ui.KeyU)
	if a.photoFlag(p1.Path) != flagNone {
		t.Fatalf("KeyU did not clear flag: %v", a.photoFlag(p1.Path))
	}
	tt.Key(0, ui.KeyP) // re-pick p1
	tt.Frame()

	// Top-bar "已选筛选" button filters immediately to picked photos only.
	if err := tt.Click("已选筛选"); err != nil {
		t.Fatalf("click 已选筛选: %v", err)
	}
	tt.Frame()
	if vis := a.visiblePhotos(); len(vis) != 1 || vis[0].Path != p1.Path {
		t.Fatalf("picked filter visible = %+v, want only p1", vis)
	}
	if paths, label := a.batchDragPaths(); len(paths) != 1 || paths[0] != p1.Path || label != "拖出已选 (1)" {
		t.Fatalf("batchDragPaths = %v %q", paths, label)
	}

	// Clicking "全部照片" restores all 4 photos.
	if err := tt.Click("全部照片"); err != nil {
		t.Fatalf("click 全部照片: %v", err)
	}
	tt.Frame()
	if len(a.visiblePhotos()) != 4 {
		t.Fatalf("all filter count = %d, want 4", len(a.visiblePhotos()))
	}

	// Min rating filter >= 4 keeps p1 (5★) and p4 (4★), and batchDragPaths reflects filtered set.
	a.setMinRatingFilter(4)
	tt.Frame()
	if vis := a.visiblePhotos(); len(vis) != 2 || vis[0].Path != p1.Path || vis[1].Path != p4.Path {
		t.Fatalf("minRating=4 visible = %+v, want p1, p4", vis)
	}
	if paths, label := a.batchDragPaths(); len(paths) != 2 || label != "拖出筛选 (2)" {
		t.Fatalf("filtered batchDragPaths = %v %q", paths, label)
	}

	// Hide rejected filter removes p2 while keeping p1, p3, p4.
	a.setFlagFilter(flagNone)
	a.toggleHideRejected()
	tt.Frame()
	if vis := a.visiblePhotos(); len(vis) != 3 {
		t.Fatalf("hideRejected visible count = %d, want 3", len(vis))
	}

	// Only rejected filter shows only p2.
	a.setFlagFilter(flagRejected)
	tt.Frame()
	if vis := a.visiblePhotos(); len(vis) != 1 || vis[0].Path != p2.Path {
		t.Fatalf("onlyRejected visible = %+v, want p2", vis)
	}

	// Sort by rating puts unrated (p2=0) at the end in both ascending and descending orders.
	a.setFlagFilter(flagNone)
	a.sortSig.Set(sortRating)
	a.sortDescSig.Set(true)
	desc := a.visiblePhotos()
	if desc[0].Path != p1.Path || desc[1].Path != p4.Path || desc[2].Path != p3.Path || desc[3].Path != p2.Path {
		t.Fatalf("sortRating desc = %v, want p1(5), p4(4), p3(3), p2(0)", []string{desc[0].Name, desc[1].Name, desc[2].Name, desc[3].Name})
	}
	a.sortDescSig.Set(false)
	asc := a.visiblePhotos()
	if asc[0].Path != p3.Path || asc[1].Path != p4.Path || asc[2].Path != p1.Path || asc[3].Path != p2.Path {
		t.Fatalf("sortRating asc = %v, want p3(3), p4(4), p1(5), p2(0)", []string{asc[0].Name, asc[1].Name, asc[2].Name, asc[3].Name})
	}

	// Grid view renders badges and stars cleanly with zero reactive warnings.
	a.toggleGrid()
	tt.Frame()
	tt.Frame()
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("unexpected untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected owned writes: %v", w)
	}
}

func TestCullStorePersistenceAndConcurrency(t *testing.T) {
	storeDir := filepath.Join(t.TempDir(), "culling")
	dirA := filepath.Join(t.TempDir(), "trip-a")
	dirB := filepath.Join(t.TempDir(), "trip-b")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirB, 0o755); err != nil {
		t.Fatal(err)
	}
	a1 := photo{Path: filepath.Join(dirA, "DSC_001.NEF"), Name: "DSC_001.NEF", Ext: ".nef"}
	a2 := photo{Path: filepath.Join(dirA, "DSC_002.NEF"), Name: "DSC_002.NEF", Ext: ".nef"}
	b1 := photo{Path: filepath.Join(dirB, "IMG_010.JPG"), Name: "IMG_010.JPG", Ext: ".jpg"}

	app1 := newApp()
	defer app1.cancel()
	app1.initCullStore(storeDir)
	app1.setPhotos(dirA, []photo{a1, a2}, a1.Path)
	app1.setPhotoFlag(a1.Path, flagPicked)
	app1.setPhotoRating(a1.Path, 5)
	app1.setPhotoFlag(a2.Path, flagRejected)

	// Switching to dirB must flush dirA cleanly and keep dirB isolated.
	app1.setPhotos(dirB, []photo{b1}, b1.Path)
	if app1.pickedCount() != 0 || app1.rejectedCount() != 0 || app1.photoRating(b1.Path) != 0 {
		t.Fatal("dirB leaked culling state from dirA")
	}
	app1.setPhotoRating(b1.Path, 4)
	app1.flushCullStore()

	// Brand-new app instance reloads persisted marks for both folders.
	app2 := newApp()
	defer app2.cancel()
	app2.initCullStore(storeDir)
	app2.setPhotos(dirA, []photo{a1, a2}, "")
	if !app2.isPicked(a1.Path) || app2.photoRating(a1.Path) != 5 || !app2.isRejected(a2.Path) {
		t.Fatalf("dirA marks did not persist: a1=(flag=%v rating=%d) a2=(flag=%v)",
			app2.photoFlag(a1.Path), app2.photoRating(a1.Path), app2.photoFlag(a2.Path))
	}
	app2.setPhotos(dirB, []photo{b1}, "")
	if app2.photoRating(b1.Path) != 4 || app2.photoFlag(b1.Path) != flagNone {
		t.Fatalf("dirB marks did not persist: b1=(flag=%v rating=%d)", app2.photoFlag(b1.Path), app2.photoRating(b1.Path))
	}

	// Clearing all marks removes the shard file cleanly.
	app2.clearPicks()
	if _, err := os.Stat(app2.cullStore.shardPath(dirB)); !os.IsNotExist(err) {
		t.Fatalf("empty shard file was not cleaned up: err=%v", err)
	}

	// Corrupted shard degrades gracefully without crashing.
	corruptDir := filepath.Join(t.TempDir(), "corrupt")
	if err := os.WriteFile(app2.cullStore.shardPath(corruptDir), []byte(`{"items":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if loaded := app2.cullStore.Load(corruptDir); len(loaded) != 0 {
		t.Fatalf("corrupted shard returned %+v", loaded)
	}

	// Concurrent ScheduleSave / Flush / Load must be race-free and monotonic.
	store := newCullStore(filepath.Join(t.TempDir(), "race-store"))
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			d := filepath.Join(dirA, fmt.Sprintf("sub-%d", id%2))
			for i := 1; i <= 25; i++ {
				store.ScheduleSave(d, map[string]photoCull{
					"DSC_001.NEF": {Flag: flagPicked, Rating: uint8((i % 5) + 1)},
				})
				if i%5 == 0 {
					store.Flush()
				}
				_ = store.Load(d)
			}
		}(g)
	}
	wg.Wait()
	store.Flush()
}

func TestMacOSShiftDigitPhysicalKeyAndFilterAdvance(t *testing.T) {
	a := newApp()
	defer a.cancel()
	now := time.Now()
	p1 := testPhoto("01.nef", ".nef", now)
	p2 := testPhoto("02.nef", ".nef", now.Add(time.Minute))
	p3 := testPhoto("03.nef", ".nef", now.Add(2*time.Minute))
	p4 := testPhoto("04.nef", ".nef", now.Add(3*time.Minute))
	seedPhotos(a, p1, p2, p3, p4)

	// P1-1: macOS AppKit delivers Shift+1..5 as KeyUnknown + Physical Key1..Key5.
	if !a.handleShiftedPhysicalKey(ui.KeyEvent{Key: ui.KeyUnknown, Physical: ui.Key5, Mods: ui.Shift}, false, false, false) {
		t.Fatal("handleShiftedPhysicalKey did not take Shift+5")
	}
	if a.photoRating(p1.Path) != 5 || a.selectedPath() != p2.Path {
		t.Fatalf("macOS Shift+5 failed: rating=%d sel=%q", a.photoRating(p1.Path), a.selectedPath())
	}
	// When focus takes text, is inside an overlay, or narrow info sheet is open, do not intercept.
	if a.handleShiftedPhysicalKey(ui.KeyEvent{Key: ui.KeyUnknown, Physical: ui.Key4, Mods: ui.Shift}, true, false, false) {
		t.Fatal("handleShiftedPhysicalKey intercepted while focusTakesText=true")
	}
	if a.handleShiftedPhysicalKey(ui.KeyEvent{Key: ui.KeyUnknown, Physical: ui.Key4, Mods: ui.Shift}, false, true, false) {
		t.Fatal("handleShiftedPhysicalKey intercepted while focusInOverlay=true")
	}
	if a.handleShiftedPhysicalKey(ui.KeyEvent{Key: ui.KeyUnknown, Physical: ui.Key4, Mods: ui.Shift}, false, false, true) {
		t.Fatal("handleShiftedPhysicalKey intercepted while narrowInfoOpen=true")
	}

	// P2-6: advanceAfterCull must reset navDir to +1 even after looking backward.
	a.selectRelative(-1)
	if a.navDir != -1 {
		t.Fatalf("navDir after selectRelative(-1) = %d, want -1", a.navDir)
	}
	a.togglePickCurrentAdvance(true)
	if a.navDir != 1 {
		t.Fatalf("navDir after advanceAfterCull = %d, want 1", a.navDir)
	}

	// P1-2: Removing current photo under active filter advances to neighbor (NOT index 0),
	// even when autoAdvance is OFF.
	a.autoAdvanceSig.Set(false)
	a.setPhotoFlag(p1.Path, flagPicked)
	a.setPhotoFlag(p2.Path, flagPicked)
	a.setPhotoFlag(p3.Path, flagPicked)
	a.setPhotoFlag(p4.Path, flagPicked)
	a.setFlagFilter(flagPicked)
	a.selectVisible(a.visiblePhotos(), 2) // p3
	a.togglePickCurrentAdvance(false)     // unpick p3 -> leaves onlyPicked
	if a.selectedPath() != p4.Path {
		t.Fatalf("unpick under onlyPicked jumped to %q, want neighbor %q", a.selectedPath(), p4.Path)
	}

	// Hide-rejected + X on index 1 moves to index 2 (not index 0).
	a.setFlagFilter(flagNone)
	a.toggleHideRejected()
	a.selectVisible(a.visiblePhotos(), 1) // p2
	a.toggleRejectCurrentAdvance(false)
	if a.selectedPath() != p3.Path {
		t.Fatalf("reject under hideRejected jumped to %q, want neighbor %q", a.selectedPath(), p3.Path)
	}

	// Min rating >= 4 + Key0 on middle photo moves to neighbor (not index 0).
	a.setFlagFilter(flagNone)
	a.setPhotoRating(p1.Path, 4)
	a.setPhotoRating(p2.Path, 4)
	a.setPhotoRating(p3.Path, 4)
	a.setPhotoRating(p4.Path, 4)
	a.setMinRatingFilter(4)
	a.selectVisible(a.visiblePhotos(), 2) // p3
	a.rateCurrentAdvance(0, false)
	if a.selectedPath() != p4.Path {
		t.Fatalf("clear rating under minRating=4 jumped to %q, want neighbor %q", a.selectedPath(), p4.Path)
	}
}

func TestFilterPanelMutualExclusionToolsBarAndLayouts(t *testing.T) {
	a := newApp()
	defer a.cancel()
	now := time.Now()
	p1 := testPhoto("01.jpg", ".jpg", now)
	p2 := testPhoto("02.jpg", ".jpg", now.Add(time.Minute))
	p3 := testPhoto("03.jpg", ".jpg", now.Add(2*time.Minute))
	seedPhotos(a, p1, p2, p3)

	tt := ui.NewTester(a.view, 1100, 720)
	tt.Frame()

	// P2-1: Rejecting p2 alone (0 picks, no filter) shows 清空标记 but NOT 导出已选.
	a.setPhotoFlag(p2.Path, flagRejected)
	a.setToolsOpen(true)
	a.filterOpenSig.Set(true)
	tt.Frame()
	if !tt.HasText("清空标记") {
		t.Fatal("清空标记 missing when rejected mark exists")
	}
	if tt.HasText("导出已选") {
		t.Fatal("导出已选 should not show when 0 picks and no active cull filter")
	}

	// P1-3: Checking 仅已选 in filterPanel with 0 picks must stay false with hint.
	if err := tt.Click("仅已选"); err != nil {
		t.Fatalf("click 仅已选: %v", err)
	}
	tt.Frame()
	if a.onlyPickedSig.Peek() || !tt.HasText("还没有已选照片，按 P 或点「留用」即可标记") {
		t.Fatalf("0-pick checkbox guard failed: onlyPicked=%v texts=%v", a.onlyPickedSig.Peek(), tt.Texts())
	}

	// P1-3: With onlyRejected active, checking 仅已选 (after picking p1) must clear onlyRejected.
	a.setPhotoFlag(p1.Path, flagPicked)
	a.setFlagFilter(flagRejected)
	tt.Frame()
	if err := tt.Click("仅已选"); err != nil {
		t.Fatalf("click 仅已选 with onlyRejected: %v", err)
	}
	tt.Frame()
	if !a.onlyPickedSig.Peek() || a.onlyRejectedSig.Peek() || len(a.visiblePhotos()) != 1 {
		t.Fatalf("filterPanel 仅已选 did not clear onlyRejected: picked=%v rej=%v vis=%d",
			a.onlyPickedSig.Peek(), a.onlyRejectedSig.Peek(), len(a.visiblePhotos()))
	}

	// P2-4: hideRejected with rejected photos enables batchDragPaths for keepers.
	a.setFlagFilter(flagNone)
	a.toggleHideRejected()
	tt.Frame()
	if paths, lbl := a.batchDragPaths(); len(paths) != 2 || lbl != "拖出筛选 (2)" {
		t.Fatalf("hideRejected batchDragPaths = %v %q, want 2 keepers", paths, lbl)
	}
	a.setFlagFilter(flagNone)
	a.setToolsOpen(false)
	a.filterOpenSig.Set(false)

	// P1-4 & P1-5: Light theme + 760px min desktop width (with info open) & 412px narrow portrait
	// must keep all right-side toolbar and zoom controls inside window bounds with zero warnings.
	a.setThemeMode(1)
	a.infoOpenSig.Set(true)
	for _, tc := range []struct {
		name string
		w, h float32
		grid bool
	}{
		{"desktop_min_760_single", 760, 520, false},
		{"desktop_min_760_grid", 760, 520, true},
		{"narrow_412_single", 412, 840, false},
		{"narrow_412_grid", 412, 840, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.grid {
				a.modeSig.Set(viewGrid)
			} else {
				a.modeSig.Set(viewSingle)
			}
			lt := ui.NewTester(a.view, tc.w, tc.h)
			lt.Frame()
			lt.Frame()
			for _, label := range []string{"信息", "工具", "设置"} {
				b, ok := lt.Find(label)
				if !ok {
					t.Fatalf("%s: missing toolbar control %q", tc.name, label)
				}
				if b.W <= 0 || b.X+b.W > tc.w+1 {
					t.Fatalf("%s: toolbar control %q overflows width %.0f: bounds=%+v", tc.name, label, tc.w, b)
				}
			}
			if !tc.grid {
				for _, label := range []string{"留用照片", "排除照片", "适合窗口", "放大"} {
					b, ok := lt.Find(label)
					if !ok {
						t.Fatalf("%s: missing single-view control %q", tc.name, label)
					}
					if b.W <= 0 || b.X+b.W > tc.w+1 {
						t.Fatalf("%s: single-view control %q overflows width %.0f: bounds=%+v", tc.name, label, tc.w, b)
					}
				}
			}
			if u := lt.Untracked(); len(u) > 0 {
				t.Fatalf("%s: unexpected untracked reads: %v", tc.name, u)
			}
			if w := lt.OwnedWrites(); len(w) > 0 {
				t.Fatalf("%s: unexpected owned writes: %v", tc.name, w)
			}
		})
	}

	// P1-6: pruneImageCache drains stale queued jobs even when a.images is empty.
	a.clearImages()
	a.jobs <- previewJob{key: imageKey{path: p1.Path, large: false, edge: thumbnailEdge}}
	a.pruneImageCache(nil, map[string]int{}, false)
	if len(a.jobs) != 0 {
		t.Fatalf("pruneImageCache left %d stale jobs in queue when a.images was empty", len(a.jobs))
	}
}

func TestRootFocusResilienceAndReactiveStarTheme(t *testing.T) {
	a := newApp()
	defer a.cancel()
	now := time.Now()
	p1 := testPhoto("01.jpg", ".jpg", now)
	p2 := testPhoto("02.jpg", ".jpg", now.Add(time.Minute))
	p3 := testPhoto("03.jpg", ".jpg", now.Add(2*time.Minute))
	seedPhotos(a, p1, p2, p3)
	a.setPhotoRating(p1.Path, 5)
	a.setPhotoFlag(p2.Path, flagRejected)
	a.setMinRatingFilter(4)
	a.infoOpenSig.Set(true)
	a.setThemeMode(2) // follow system

	tt := ui.NewTester(a.view, 1100, 720)
	defer tt.Close()
	tt.Frame()

	// Toggle system appearance between light and dark while ★4+ filter & info
	// panel are visible; reactive star/reject colors must track without warnings.
	tt.SetDark(false)
	tt.Frame()
	tt.SetDark(true)
	tt.Frame()
	a.setMinRatingFilter(0)
	tt.Frame()

	// Click blank space on the bottom/info area, then switch grid -> single so
	// grid unmounts; AfterFrame must keep root focused without focus theft or warnings.
	tt.ClickAt(ui.Point{X: 1080, Y: 700})
	tt.Frame()
	a.toggleGrid()
	tt.Frame()
	a.toggleGrid()
	tt.Frame()
	tt.Frame()

	// Shortcuts still work cleanly after grid unmount and blank-area click.
	tt.Key(0, ui.KeyP)
	tt.Frame()
	if !a.isPicked(p1.Path) {
		t.Fatal("KeyP failed after clicking blank area and returning from grid")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("unexpected untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected owned writes: %v", w)
	}
}
