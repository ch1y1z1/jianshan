package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestPanelVisibilityPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings", "ui-settings.json")
	a := newApp()
	defer a.cancel()
	a.loadUISettings(path)
	if !a.infoOpenSig.Peek() || a.toolsOpenSig.Peek() {
		t.Fatal("missing settings changed initial defaults")
	}
	a.toggleInfo()
	a.setToolsOpen(true)

	b := newApp()
	defer b.cancel()
	b.loadUISettings(path)
	if b.infoOpenSig.Peek() || !b.toolsOpenSig.Peek() {
		t.Fatal("did not restore hidden info and open tools")
	}
	b.toggleInfo()
	b.setToolsOpen(false)
	a.loadUISettings(path)
	if !a.infoOpenSig.Peek() || a.toolsOpenSig.Peek() {
		t.Fatal("did not restore open info and hidden tools")
	}
	if err := os.WriteFile(path, []byte(`{"infoOpen":false,"toolsOpen":`), 0o600); err != nil {
		t.Fatal(err)
	}
	a.loadUISettings(path)
	if !a.infoOpenSig.Peek() || a.toolsOpenSig.Peek() {
		t.Fatal("damaged settings changed existing defaults")
	}
}

func TestSettingsDialogCacheBudgetAndThemePersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings", "ui-settings.json")
	a := newApp()
	defer a.cancel()
	a.loadUISettings(path)
	seedPhotos(a, testPhoto("photo.nef", ".nef", time.Now()))
	tt := ui.NewTester(a.view, 1100, 700)

	if err := tt.Click("设置"); err != nil {
		t.Fatalf("open settings: %v", err)
	}
	tt.Frame()
	if !a.settingsOpenSig.Peek() {
		t.Fatal("settings dialog did not open")
	}
	if err := tt.Click("2 GB"); err != nil {
		t.Fatalf("select 2 GB cache: %v", err)
	}
	if err := tt.Click("浅色"); err != nil {
		t.Fatalf("select light theme: %v", err)
	}
	tt.Frame()

	if a.cacheBudgetMBSig.Peek() != 2048 {
		t.Fatalf("cacheBudgetMB = %d, want 2048", a.cacheBudgetMBSig.Peek())
	}
	if a.preloadRadius() != 6 {
		t.Fatalf("preloadRadius = %d, want 6 for 2 GB cache", a.preloadRadius())
	}
	if a.themeModeSig.Peek() != 1 {
		t.Fatalf("themeMode = %d, want 1", a.themeModeSig.Peek())
	}

	// Verify persistence on reload.
	b := newApp()
	defer b.cancel()
	b.loadUISettings(path)
	if b.cacheBudgetMBSig.Peek() != 2048 || b.themeModeSig.Peek() != 1 {
		t.Fatalf("reloaded settings = cache %d theme %d, want 2048 / 1", b.cacheBudgetMBSig.Peek(), b.themeModeSig.Peek())
	}

	// Shrinking cache trims excess cached entries immediately.
	a.putImage(imageKey{path: "a.nef", large: true, edge: 2048}, &imageEntry{bytes: 200 << 20})
	a.putImage(imageKey{path: "b.nef", large: true, edge: 2048}, &imageEntry{bytes: 200 << 20})
	if err := tt.Click("256 MB"); err != nil {
		t.Fatalf("select 256 MB cache: %v", err)
	}
	tt.Frame()
	if a.cacheBytes[1] > 256<<20 {
		t.Fatalf("shrinking cache did not evict excess bytes: %d", a.cacheBytes[1])
	}

	// Clearing cache empties image cache and resets zoomEdgeSig cleanly.
	a.zoomEdgeSig.Set(zoomEdgeState{path: "a.nef", edge: 8192})
	if err := tt.Click("清空缓存"); err != nil {
		t.Fatalf("clear cache button: %v", err)
	}
	tt.Frame()
	if len(a.images) != 0 || a.zoomEdgeSig.Peek().edge != 0 {
		t.Fatalf("clear cache left %d entries, zoom=%+v", len(a.images), a.zoomEdgeSig.Peek())
	}

	// Cmd+, toggles settings closed from inside the modal dialog as well.
	tt.Key(ui.Cmd, ui.KeyComma)
	tt.Frame()
	if a.settingsOpenSig.Peek() {
		t.Fatal("Cmd+, did not close open settings dialog")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("unexpected untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected owned writes: %v", w)
	}
}
