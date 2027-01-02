package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
)

type uiSettings struct {
	InfoOpen      bool   `json:"infoOpen"`
	ToolsOpen     bool   `json:"toolsOpen"`
	LastDir       string `json:"lastDir,omitempty"`
	CacheBudgetMB int    `json:"cacheBudgetMB,omitempty"`
	ThemeMode     *int   `json:"themeMode,omitempty"`
	AutoAdvance   bool   `json:"autoAdvance,omitempty"`
}

func normalizeCacheBudgetMB(mb int) int {
	opts := platformCacheBudgetOptionsMB()
	if len(opts) == 0 {
		return platformDefaultCacheBudgetMB()
	}
	if mb <= 0 {
		return platformDefaultCacheBudgetMB()
	}
	best := opts[0]
	bestDiff := absInt(mb - best)
	for _, opt := range opts[1:] {
		if d := absInt(mb - opt); d < bestDiff {
			best, bestDiff = opt, d
		}
	}
	return best
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func formatCacheBudgetMB(mb int) string {
	if mb >= 1024 && mb%1024 == 0 {
		return fmt.Sprintf("%d GB", mb/1024)
	}
	return fmt.Sprintf("%d MB", mb)
}

func (a *app) previewCacheBudget() int64 {
	mb := normalizeCacheBudgetMB(a.cacheBudgetMBSig.Peek())
	return int64(mb) << 20
}

func (a *app) thumbnailCacheBudget() int64 {
	return min(max(a.previewCacheBudget()/4, thumbnailBudget), 256<<20)
}

func (a *app) preloadRadius() int {
	return platformPreloadRadiusForBudgetMB(normalizeCacheBudgetMB(a.cacheBudgetMBSig.Peek()))
}

func (a *app) cacheBudgetOptionIndex() int {
	cur := normalizeCacheBudgetMB(a.cacheBudgetMBSig.Peek())
	opts := platformCacheBudgetOptionsMB()
	for i, opt := range opts {
		if opt == cur {
			return i
		}
	}
	return 0
}

func (a *app) setCacheBudgetMB(mb int) {
	norm := normalizeCacheBudgetMB(mb)
	if a.cacheBudgetMBSig.Peek() == norm {
		return
	}
	a.cacheBudgetMBSig.Set(norm)
	a.trimImages(true, imageKey{})
	a.trimImages(false, imageKey{})
	a.cacheStatsRevSig.Set(a.cacheStatsRevSig.Peek() + 1)
	a.saveUISettings()
}

func (a *app) setThemeMode(mode int) {
	if mode < 0 || mode > 2 {
		return
	}
	if a.themeModeSig.Peek() == mode {
		return
	}
	a.themeModeSig.Set(mode)
	a.saveUISettings()
}

func (a *app) toggleAutoAdvance() {
	a.autoAdvanceSig.Set(!a.autoAdvanceSig.Peek())
	a.saveUISettings()
}

func (a *app) openSettings() {
	a.cacheStatsRevSig.Set(a.cacheStatsRevSig.Peek() + 1)
	a.settingsOpenSig.Set(true)
}

func (a *app) toggleSettings() {
	if a.settingsOpenSig.Peek() {
		a.settingsOpenSig.Set(false)
		return
	}
	a.openSettings()
}

func (a *app) clearImageCache() {
	a.clearImages()
	a.drainPreviewQueues()
	globalRawIndex.clear()
	if c := currentThumbDiskCache(); c != nil {
		if a.win == nil {
			c.Clear()
		} else {
			c.ClearAsync()
		}
	}
	a.zoomEdgeSig.Set(zoomEdgeState{})
	a.cacheStatsRevSig.Set(a.cacheStatsRevSig.Peek() + 1)
	a.imageRevSig.Set(a.imageRevSig.Peek() + 1)
	a.setStatus("已清空图片缓存", false)
}

func (a *app) loadUISettings(path string) {
	a.uiSettingsPath = path
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		log.Printf("无法读取界面设置：%v", err)
		return
	}
	settings := uiSettings{
		InfoOpen:      a.infoOpenSig.Peek(),
		ToolsOpen:     a.toolsOpenSig.Peek(),
		LastDir:       a.lastDir,
		CacheBudgetMB: a.cacheBudgetMBSig.Peek(),
		AutoAdvance:   a.autoAdvanceSig.Peek(),
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		log.Printf("无法解析界面设置：%v", err)
		return
	}
	a.infoOpenSig.Set(settings.InfoOpen)
	a.toolsOpenSig.Set(settings.ToolsOpen)
	a.lastDir = settings.LastDir
	if settings.CacheBudgetMB > 0 {
		a.cacheBudgetMBSig.Set(normalizeCacheBudgetMB(settings.CacheBudgetMB))
	}
	if settings.ThemeMode != nil && *settings.ThemeMode >= 0 && *settings.ThemeMode <= 2 {
		a.themeModeSig.Set(*settings.ThemeMode)
	}
	a.autoAdvanceSig.Set(settings.AutoAdvance)
}

func (a *app) saveUISettings() {
	if a.uiSettingsPath == "" {
		return
	}
	theme := a.themeModeSig.Peek()
	data, err := json.MarshalIndent(uiSettings{
		InfoOpen:      a.infoOpenSig.Peek(),
		ToolsOpen:     a.toolsOpenSig.Peek(),
		LastDir:       a.lastDir,
		CacheBudgetMB: normalizeCacheBudgetMB(a.cacheBudgetMBSig.Peek()),
		ThemeMode:     &theme,
		AutoAdvance:   a.autoAdvanceSig.Peek(),
	}, "", "  ")
	if err != nil {
		log.Printf("无法保存界面设置：%v", err)
		return
	}
	a.settingsMu.Lock()
	a.settingsSeq++
	a.settingsPending = data
	a.settingsMu.Unlock()
	// Run synchronously in headless tests (win == nil); run off the UI thread
	// in real windows so toggling settings or switching folders never stalls UI.
	if a.win == nil {
		a.flushUISettings()
		return
	}
	go a.flushUISettings()
}

func (a *app) flushUISettings() {
	path := a.uiSettingsPath
	if path == "" {
		return
	}
	a.settingsWriteMu.Lock()
	defer a.settingsWriteMu.Unlock()

	a.settingsMu.Lock()
	data := a.settingsPending
	seq := a.settingsSeq
	a.settingsPending = nil
	a.settingsMu.Unlock()
	if len(data) == 0 || seq <= a.settingsLastSeq {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Printf("无法保存界面设置：%v", err)
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".ui-settings-*.tmp")
	if err != nil {
		log.Printf("无法保存界面设置：%v", err)
		return
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		log.Printf("无法保存界面设置：%v", err)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		log.Printf("无法保存界面设置：%v", err)
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		log.Printf("无法保存界面设置：%v", err)
		return
	}
	a.settingsLastSeq = seq
}

func (a *app) toggleInfo() {
	a.infoOpenSig.Set(!a.infoOpenSig.Peek())
	a.saveUISettings()
}

func (a *app) setToolsOpen(open bool) {
	if a.toolsOpenSig.Peek() != open {
		a.toolsOpenSig.Set(open)
		a.saveUISettings()
	}
}
