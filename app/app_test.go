package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func testPhoto(name, ext string, modified time.Time) photo {
	return photo{
		Path:     "/tmp/" + name,
		Name:     name,
		Ext:      ext,
		Modified: modified,
		Size:     int64(len(name) * 100),
		Meta:     metadata{ISO: "ISO 400", Width: 32, Height: 24},
	}
}

func seedPhotos(a *app, items ...photo) {
	a.photos = items
	a.invalidatePhotos()
	a.photosRevSig.Set(a.photosRevSig.Peek() + 1)
	if len(items) > 0 {
		a.selectedPathSig.Set(items[0].Path)
	} else {
		a.selectedPathSig.Set("")
	}
}

func TestDefaultViewIsMinimalSingleImage(t *testing.T) {
	a := newApp()
	if a.modeSig.Peek() != viewSingle || !a.infoOpenSig.Peek() || a.toolsOpenSig.Peek() || a.filterOpenSig.Peek() {
		t.Fatalf("default state = mode %v info=%v tools=%v filter=%v", a.modeSig.Peek(), a.infoOpenSig.Peek(), a.toolsOpenSig.Peek(), a.filterOpenSig.Peek())
	}
	tt := ui.NewTester(a.view, 900, 600)
	if !tt.HasText("打开一个文件夹开始浏览") || !tt.HasText("照片信息") {
		t.Fatalf("default UI texts = %v", tt.Texts())
	}
	if tt.HasText("排序：") || tt.HasText("ISO 范围") {
		t.Fatalf("collapsed controls leaked into default UI: %v", tt.Texts())
	}
}

func TestUpdateCheckIsAvailableInsideTools(t *testing.T) {
	a := newApp()
	checks := 0
	a.checkForUpdates = func() { checks++ }
	tt := ui.NewTester(a.view, 1100, 700)
	if tt.HasText("检查更新…") {
		t.Fatal("update entry leaked into the collapsed view")
	}
	if err := tt.Click("工具"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("检查更新…"); err != nil {
		t.Fatal(err)
	}
	if checks != 1 {
		t.Fatalf("update checks = %d", checks)
	}
}

func TestGridSelectionAndArrowNavigation(t *testing.T) {
	a := newApp()
	now := time.Now()
	seedPhotos(a, testPhoto("b.jpg", ".jpg", now), testPhoto("a.jpg", ".jpg", now.Add(-time.Hour)))
	tt := ui.NewTester(a.view, 900, 600)
	if err := tt.Click("网格"); err != nil {
		t.Fatal(err)
	}
	if a.modeSig.Peek() != viewGrid || !tt.HasText("单图") {
		t.Fatalf("grid toggle failed: mode=%v texts=%v", a.modeSig.Peek(), tt.Texts())
	}
	// Grid order is name ascending, so the first cell is a.jpg.
	if err := tt.Click("a.jpg"); err != nil {
		t.Fatal(err)
	}
	if got := a.selectedPath(); got != "/tmp/a.jpg" {
		t.Fatalf("grid selection = %q", got)
	}
	if err := tt.Click("单图"); err != nil {
		t.Fatal(err)
	}
	if a.modeSig.Peek() != viewSingle {
		t.Fatalf("single toggle failed: mode=%v", a.modeSig.Peek())
	}
	tt.Key(0, ui.KeyRight)
	if got := a.selectedPath(); got != "/tmp/b.jpg" {
		t.Fatalf("right arrow selected %q", got)
	}
	tt.Key(0, ui.KeyLeft)
	if got := a.selectedPath(); got != "/tmp/a.jpg" {
		t.Fatalf("left arrow selected %q", got)
	}
}

func TestFilteringAndSort(t *testing.T) {
	a := newApp()
	now := time.Now()
	seedPhotos(a,
		testPhoto("z.raw", ".arw", now.Add(3*time.Hour)),
		testPhoto("a.jpg", ".jpg", now.Add(time.Hour)),
		testPhoto("b.png", ".png", now),
	)
	a.filterExtSig.Set(".jpg")
	got := a.visiblePhotos()
	if len(got) != 1 || got[0].Name != "a.jpg" {
		t.Fatalf("extension filter = %+v", got)
	}
	a.resetFilters()
	a.filterOnlyRawSig.Set(true)
	got = a.visiblePhotos()
	if len(got) != 1 || got[0].Name != "z.raw" {
		t.Fatalf("raw filter = %+v", got)
	}
	a.resetFilters()
	a.sortSig.Set(sortModified)
	a.sortDescSig.Set(true)
	got = a.visiblePhotos()
	if got[0].Name != "z.raw" || got[2].Name != "b.png" {
		t.Fatalf("modified sort = %+v", got)
	}
}

func TestJPEGMetadataWithoutExifKeepsUnknowns(t *testing.T) {
	m := parseJPEGMetadata([]byte{0xff, 0xd8, 0xff, 0xd9}, metadata{Width: 100, Height: 80})
	if m.Width != 100 || m.Height != 80 || m.ISO != "" || m.Aperture != "" {
		t.Fatalf("metadata = %+v", m)
	}
}

func TestGridEnterOpensSelectionAndInfoFollows(t *testing.T) {
	a := newApp()
	now := time.Now()
	p1 := testPhoto("first.jpg", ".jpg", now)
	p2 := testPhoto("second.png", ".png", now)
	p2.Meta.ISO = "ISO 1600"
	seedPhotos(a, p1, p2)
	tt := ui.NewTester(a.view, 1000, 700)
	if err := tt.Click("网格"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyRight)
	if a.selectedPath() != "/tmp/second.png" || !tt.HasText("1600") {
		t.Fatalf("grid arrows/info selected %s: %v", a.selectedPath(), tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	if a.modeSig.Peek() != viewSingle || !tt.HasText("1600") {
		t.Fatalf("Enter did not open selected photo")
	}
}

func TestFilterSelectionAndEmptyRecovery(t *testing.T) {
	a := newApp()
	now := time.Now()
	seedPhotos(a, testPhoto("first.jpg", ".jpg", now), testPhoto("second.png", ".png", now))
	tt := ui.NewTester(a.view, 1000, 700)
	a.filterExtSig.Set(".png")
	tt.Frame()
	if a.selectedPath() != "/tmp/second.png" {
		t.Fatalf("filter selected %q", a.selectedPath())
	}
	a.sortDescSig.Set(true)
	tt.Frame()
	if a.selectedPath() != "/tmp/second.png" {
		t.Fatal("sorting changed selected file")
	}
	a.filterQuerySig.Set("no matches")
	tt.Frame()
	if a.selectedPath() != "" || !tt.HasText("没有符合条件的照片") {
		t.Fatalf("empty state = %v", tt.Texts())
	}
	if err := tt.Click("清除筛选"); err != nil {
		t.Fatal(err)
	}
	if a.selectedPath() == "" || a.currentFilter().active() {
		t.Fatal("empty recovery failed")
	}
}

func TestMenusChangeRealOrderingAndSuffix(t *testing.T) {
	a := newApp()
	now := time.Now()
	seedPhotos(a, testPhoto("p10.jpg", ".jpg", now), testPhoto("p2.png", ".png", now), testPhoto("p1.jpg", ".jpg", now))
	tt := ui.NewTester(a.view, 1100, 700)
	if got := a.visiblePhotos(); got[0].Name != "p1.jpg" || got[1].Name != "p2.png" {
		t.Fatalf("natural sort %v", got)
	}
	if err := tt.Click("工具"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("格式筛选"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("PNG"); err != nil {
		t.Fatal(err)
	}
	if got := a.visiblePhotos(); len(got) != 1 || got[0].Name != "p2.png" {
		t.Fatal("suffix menu did not filter")
	}
	if err := tt.Click("排序"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("ISO"); err != nil {
		t.Fatal(err)
	}
	if a.sortSig.Peek() != sortISO {
		t.Fatal("sort menu did not update")
	}
}

func TestMissingExifSortsLastBothDirections(t *testing.T) {
	a := newApp()
	seedPhotos(a, photo{Path: "a", Name: "a"}, photo{Path: "b", Name: "b", Meta: metadata{ISO: "ISO 400"}}, photo{Path: "c", Name: "c", Meta: metadata{ISO: "ISO 1600"}})
	a.sortSig.Set(sortISO)
	for _, descending := range []bool{false, true} {
		a.sortDescSig.Set(descending)
		got := a.visiblePhotos()
		if got[2].Path != "a" {
			t.Fatalf("unknown metadata not last: %v", got)
		}
	}
}

func TestTypingInFilterDoesNotInvokeViewShortcut(t *testing.T) {
	a := newApp()
	seedPhotos(a, testPhoto("g.jpg", ".jpg", time.Now()))
	tt := ui.NewTester(a.view, 1100, 700)
	for _, label := range []string{"工具", "筛选", "搜索文件名"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	tt.Type("g")
	if a.modeSig.Peek() != viewSingle || a.filterQuerySig.Peek() != "g" {
		t.Fatalf("typing invoked shortcut: mode %v query %q", a.modeSig.Peek(), a.filterQuerySig.Peek())
	}
}

func TestPickFilterAndExport(t *testing.T) {
	dir := t.TempDir()
	p1 := filepath.Join(dir, "keep.jpg")
	p2 := filepath.Join(dir, "skip.jpg")
	if err := os.WriteFile(p1, []byte("jpg-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p2, []byte("jpg-data-2"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newApp()
	a.setPhotos(dir, []photo{
		{Path: p1, Name: "keep.jpg", Ext: ".jpg"},
		{Path: p2, Name: "skip.jpg", Ext: ".jpg"},
	}, p1)
	a.togglePickCurrent()
	if !a.isPicked(p1) || a.pickedCount() != 1 {
		t.Fatalf("pick failed: count=%d", a.pickedCount())
	}
	a.onlyPickedSig.Set(true)
	got := a.visiblePhotos()
	if len(got) != 1 || got[0].Path != p1 {
		t.Fatalf("onlyPicked filter = %+v", got)
	}
	a.exportPickedAsync()
	exported := filepath.Join(dir, pickedExportDirName, "keep.jpg")
	data, err := os.ReadFile(exported)
	if err != nil || string(data) != "jpg-data" {
		t.Fatalf("exported = %q, err=%v", string(data), err)
	}
}

func TestFolderBrowserDirectListingAndNarrowSheet(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "Album2")
	sub10 := filepath.Join(root, "Album10")
	hidden := filepath.Join(root, ".hidden")
	for _, d := range []string{sub, sub10, hidden} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "a.nef"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.jpg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	subdirs, count, err := listSubdirsAndPhotoCount(root)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 || len(subdirs) != 2 || subdirs[0].Name != "Album2" || subdirs[1].Name != "Album10" {
		t.Fatalf("subdirs=%+v count=%d", subdirs, count)
	}

	// Narrow portrait viewport opens info in a bottom sheet without crashing.
	a := newApp()
	seedPhotos(a, testPhoto("portrait.jpg", ".jpg", time.Now()))
	a.infoOpenSig.Set(true)
	tt := ui.NewTester(a.view, 540, 900)
	if !tt.HasText("照片信息") || !tt.HasText("portrait.jpg") {
		t.Fatalf("narrow sheet texts = %v", tt.Texts())
	}
}
