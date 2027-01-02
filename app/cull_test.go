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
