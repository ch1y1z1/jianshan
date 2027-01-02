package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"
)

func (a *app) view() {
	c := ui.Current()
	ui.Effect(func() {
		a.applyTheme(c)
	})
	// Load single-photo EXIF & stat on demand when the info panel is visible.
	ui.Effect(func() {
		if !a.infoOpenSig.Get() {
			return
		}
		if p, ok := a.selectedPhotoTracked(); ok && (!p.MetaLoaded || p.StatPending) {
			a.ensurePhotoMetadataAsync(p)
		}
	})
	// Populate folder-wide EXIF only when an EXIF sort or ISO filter is active,
	// and folder-wide file stats only when sorting by size or modification time.
	ui.Effect(func() {
		_ = a.photosRevSig.Get()
		sm := a.sortSig.Get()
		if sm.needsMetadata() || a.filterHasISOSig.Get() {
			a.ensureFolderMetadataAsync()
		}
		if sm.needsStat() {
			a.ensureFolderStatAsync()
		}
	})
	// Reconcile selection whenever the visible photo list changes.
	ui.Effect(func() {
		items := a.visiblePhotosTracked()
		if a.currentVisibleIndex(items) < 0 {
			if len(items) == 0 {
				a.selectedPathSig.OwnedWrite().Set("")
			} else {
				a.selectedPathSig.OwnedWrite().Set(items[0].Path)
			}
		}
	})

	var root ui.Element
	narrow := ui.NewMemo(func() bool {
		w := c.Size().Get().Width
		return w > 0 && w < 760
	})
	compactBar := ui.NewMemo(func() bool {
		w := c.Size().Get().Width
		return w > 0 && w < 960
	})
	compactStage := ui.NewMemo(func() bool {
		w := c.Size().Get().Width
		if w <= 0 {
			return false
		}
		if w < 760 {
			return true
		}
		stageW := w
		if a.infoOpenSig.Get() {
			stageW = w * (100 - a.infoPercentSig.Get()) / 100
		}
		return stageW < 760
	})

	ui.AfterFrame(func() {
		a.flushPendingWakes()
		a.flushPendingPixelReleases()
		// If a focused descendant unmounted (e.g. leaving grid view or closing a
		// banner) and no overlay holds focus, silently return focus to root so
		// macOS Shift+1..5 / Shift+= physical-key handling stays active.
		if root.Valid() && !root.FocusWithin() && !c.FocusInOverlay() &&
			!a.settingsOpenSig.Peek() && !a.folderBrowserOpenSig.Peek() &&
			!(narrow.Peek() && a.infoOpenSig.Peek()) {
			root.Focus(ui.FocusOptions{NoRing: true, PreventScroll: true})
		}
	})

	root = ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
	).TabStop(false).AutoFocus(ui.FocusOptions{NoRing: true}).OnFileDrop(func(files []string) {
		if len(files) > 0 {
			a.loadFolderAsync(files[0])
		}
	}).OnKey(func(k ui.KeyEvent) bool {
		return a.handleShiftedPhysicalKey(k, c.FocusTakesText(), c.FocusInOverlay(), narrow.Peek() && a.infoOpenSig.Peek())
	})

	root.Children(func() {
		ui.Shortcut(ui.Cmd, ui.KeyO, a.openFolder)
		if !isAndroid {
			ui.Shortcut(ui.Cmd, ui.KeyComma, a.toggleSettings)
		}
		ui.Shortcut(0, ui.KeyG, a.toggleGrid)
		ui.Shortcut(0, ui.KeyI, a.toggleInfo)
		ui.Shortcut(0, ui.KeyP, func() { a.togglePickCurrentAdvance(false) })
		ui.Shortcut(ui.Shift, ui.KeyP, func() { a.togglePickCurrentAdvance(true) })
		ui.Shortcut(0, ui.KeyX, func() { a.toggleRejectCurrentAdvance(false) })
		ui.Shortcut(ui.Shift, ui.KeyX, func() { a.toggleRejectCurrentAdvance(true) })
		ui.Shortcut(0, ui.KeyU, func() { a.clearFlagCurrentAdvance(false) })
		ui.Shortcut(ui.Shift, ui.KeyU, func() { a.clearFlagCurrentAdvance(true) })
		ui.Shortcut(0, ui.KeyA, a.toggleAutoAdvance)
		for i, k := range []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5} {
			rating := uint8(i + 1)
			ui.Shortcut(0, k, func() { a.rateCurrentAdvance(rating, false) })
			ui.Shortcut(ui.Shift, k, func() { a.rateCurrentAdvance(rating, true) })
		}
		ui.Shortcut(0, ui.Key0, func() {
			if a.modeSig.Peek() == viewSingle && a.viewer.isZoomed() && a.photoRating(a.selectedPath()) == 0 {
				a.viewer.reset()
				a.notifyViewport()
				return
			}
			a.rateCurrentAdvance(0, false)
		})
		ui.Shortcut(0, ui.KeyLeft, func() {
			if a.modeSig.Peek() == viewSingle && !a.folderBrowserOpenSig.Peek() {
				a.selectRelative(-1)
			}
		})
		ui.Shortcut(0, ui.KeyRight, func() {
			if a.modeSig.Peek() == viewSingle && !a.folderBrowserOpenSig.Peek() {
				a.selectRelative(1)
			}
		})
		// Mount Escape/Android-Back handling whenever something can be dismissed;
		// on Android grid root with no overlays, leave Back unhandled so the
		// system can leave the app cleanly.
		ui.Show(func() bool {
			if !isAndroid {
				return true
			}
			return a.settingsOpenSig.Get() || a.folderBrowserOpenSig.Get() || a.toolsOpenSig.Get() || (narrow.Get() && a.infoOpenSig.Get()) || a.modeSig.Get() == viewSingle
		}, func() {
			ui.Shortcut(0, ui.KeyEscape, func() {
				switch {
				case a.settingsOpenSig.Peek():
					a.settingsOpenSig.Set(false)
				case a.folderBrowserOpenSig.Peek():
					a.folderBrowserOpenSig.Set(false)
				case a.viewer.pressed:
					a.viewer.pressed, a.viewer.boxing = false, false
					a.notifyViewport()
				case a.toolsOpenSig.Peek():
					a.setToolsOpen(false)
					a.filterOpenSig.Set(false)
				case narrow.Peek() && a.infoOpenSig.Peek():
					a.toggleInfo()
				case a.modeSig.Peek() == viewSingle:
					a.toggleGrid()
				default:
					a.toggleGrid()
				}
			})
		})
		ui.Show(func() bool { return a.modeSig.Get() == viewSingle }, func() {
			for _, mods := range []ui.Modifiers{0, ui.Cmd} {
				ui.Shortcut(mods, ui.KeyEqual, func() { a.viewer.zoomCenter(1.25); a.notifyViewport() })
				ui.Shortcut(mods|ui.Shift, ui.KeyEqual, func() { a.viewer.zoomCenter(1.25); a.notifyViewport() })
				ui.Shortcut(mods, ui.KeyMinus, func() { a.viewer.zoomCenter(.8); a.notifyViewport() })
			}
			ui.Shortcut(ui.Cmd, ui.Key0, func() { a.viewer.reset(); a.notifyViewport() })
		})

		a.compactToolbar(c, narrow, compactBar)
		// On narrow screens (e.g. portrait mobile/tablet), place the culling
		// filter capsule on its own clean row so neither bar overflows.
		ui.Show(func() bool {
			if !narrow.Get() {
				return false
			}
			_ = a.photosRevSig.Get()
			return len(a.photos) > 0
		}, func() {
			ui.Row().Style(
				s.Shrink(0),
				s.Padding(5, 10),
				s.Gap(6),
				s.Wrap(true),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Background(s.Palette.Background),
				s.BorderWidth(0, 0, 1, 0),
				s.BorderColor(s.Palette.Border),
			).Children(func() {
				a.cullFilterCapsule(compactBar)
				ui.Text(func() string {
					items := a.visiblePhotosTracked()
					if a.modeSig.Get() == viewSingle && len(items) > 0 {
						return fmt.Sprintf("%d / %d", a.currentVisibleIndexTracked(items)+1, len(items))
					}
					return fmt.Sprintf("%d 张", len(items))
				}).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.NoWrap(true))
			})
		})
		ui.Show(a.toolsOpenSig, func() {
			a.toolsBar()
		})
		ui.Show(func() bool { return a.statusSig.Get() != "" }, func() {
			ui.Row().Style(s.Padding(6, 16), s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(a.statusSig).Style(
					s.TextColor(func() s.Color {
						if a.statusErrorSig.Get() {
							return s.Palette.Danger
						}
						return s.Palette.Accent
					}),
					s.Grow(1),
					s.NoWrap(true),
					s.MaxLines(1),
				).Tooltip(a.statusSig)
				ui.Button("关闭").OnClick(func() { a.statusSig.Set("") })
			})
		})

		ui.Box().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
			ui.Show(narrow, func() {
				a.photoContent(c, narrow, compactStage)
			}, func() {
				ui.SplitPercent(a.infoPercentSig, func() { a.photoContent(c, narrow, compactStage) }, func() { a.infoPanel() }).
					Second().
					Collapsed(func() bool { return !a.infoOpenSig.Get() }).
					Style(s.Width(s.Fill), s.Height(s.Fill))
			})
		})

		// On narrow screens (e.g., portrait Android Pad), present photo info in
		// a native-feeling bottom sheet instead of squeezing the image area.
		ui.Show(narrow, func() {
			mobile.Sheet(a.infoOpenSig, mobile.SheetOptions{
				Detents: []float32{0.55, 0.9},
				Label:   "照片信息",
			}, func() {
				a.infoPanel()
			})
		})

		// Android zero-copy folder browser sheet.
		mobile.Sheet(a.folderBrowserOpenSig, mobile.SheetOptions{
			Detents:  []float32{0.78, 0.94},
			MaxWidth: 720,
			Label:    "选择照片文件夹",
		}, func() {
			a.folderBrowserSheet()
		})

		// Settings dialog (desktop modal / narrow bottom sheet).
		ui.Show(narrow, func() {
			mobile.Sheet(a.settingsOpenSig, mobile.SheetOptions{
				Detents: []float32{0.65, 0.9},
				Label:   "设置",
			}, func() {
				ui.Column().Style(s.Width(s.Fill), s.Padding(18), s.Gap(14)).Children(func() {
					a.settingsContent()
				})
			})
		}, func() {
			ui.Dialog(a.settingsOpenSig, func(panel ui.Element) {
				panel.Style(s.Width(480), s.Padding(20), s.Gap(14))
				if !isAndroid {
					panel.OverlayShortcut(ui.Cmd, ui.KeyComma, func() { a.settingsOpenSig.Set(false) })
				}
				a.settingsContent()
			})
		})
	})
}

func (a *app) handleShiftedPhysicalKey(k ui.KeyEvent, focusTakesText, focusInOverlay, narrowInfoOpen bool) bool {
	// On macOS, AppKit's charactersIgnoringModifiers still applies Shift to
	// digits/punctuation ("!@#$%", "+"), so MyGo delivers KeyUnknown with the
	// physical key position instead of matching ui.Shortcut(Shift, Key1..5).
	if focusTakesText || focusInOverlay || narrowInfoOpen || a.settingsOpenSig.Peek() || a.folderBrowserOpenSig.Peek() {
		return false
	}
	if k.Key == ui.KeyUnknown && k.Mods == ui.Shift {
		if k.Physical >= ui.Key1 && k.Physical <= ui.Key5 {
			a.rateCurrentAdvance(uint8(k.Physical-ui.Key1+1), true)
			return true
		}
		if k.Physical == ui.KeyEqual && a.modeSig.Peek() == viewSingle {
			a.viewer.zoomCenter(1.25)
			a.notifyViewport()
			return true
		}
	}
	return false
}

func starGoldColor(c *ui.Context) s.Color {
	if c != nil && !c.Theme().Dark {
		return s.Hex("#8c6612")
	}
	return s.Hex("#d7be82")
}

func rejectRedColor(c *ui.Context) s.Color {
	if c != nil && !c.Theme().Dark {
		return s.Hex("#b84444")
	}
	return s.Hex("#d97a7a")
}

func makeDarkTheme() *ui.Theme {
	t := ui.DarkTheme()
	t.Background = s.Hex("#17191b")
	t.Surface = s.Hex("#1b1d20")
	t.SurfaceHover = s.Hex("#292d31")
	t.SurfacePressed = s.Hex("#303732")
	t.Border = s.Hex("#2b302f")
	t.Text = s.Hex("#eceeeb")
	t.TextMuted = s.Hex("#96a099")
	t.Accent = s.Hex("#a9c7ae")
	t.AccentText = s.Hex("#142119")
	t.Spacing, t.Radius = 4, 5
	return t
}

func makeLightTheme() *ui.Theme {
	t := ui.LightTheme()
	t.Background = s.Hex("#f7f8f6")
	t.Surface = s.Hex("#eef0ec")
	t.Border = s.Hex("#dfe5de")
	t.Text = s.Hex("#243029")
	t.TextMuted = s.Hex("#6f7c72")
	t.Accent = s.Hex("#486d52")
	t.Spacing, t.Radius = 4, 5
	return t
}

func (a *app) applyTheme(c *ui.Context) {
	switch a.themeModeSig.Get() {
	case 1:
		c.SetTheme(makeLightTheme())
		if a.win != nil {
			mygo.SystemBars.SetStyle(mygo.BarStyleDark)
		}
	case 2:
		c.SetThemes(makeLightTheme(), makeDarkTheme())
		if a.win != nil {
			mygo.SystemBars.SetStyle(mygo.BarStyleAuto)
		}
	default:
		c.SetTheme(makeDarkTheme())
		if a.win != nil {
			mygo.SystemBars.SetStyle(mygo.BarStyleLight)
		}
	}
}

func iconBtnDims() (float32, float32) {
	if isAndroid {
		return 40, 38
	}
	return 30, 28
}

func iconButton(label string, icon *ui.SVG, active func() bool) ui.Element {
	w, h := iconBtnDims()
	b := ui.ButtonBase().Style(
		s.Width(w),
		s.Height(h),
		s.Radius(5),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.TextColor(func() s.Color {
			if active != nil && active() {
				return s.Palette.Accent
			}
			return s.Palette.TextMuted
		}),
		s.Background(func() s.Color {
			if active != nil && active() {
				return s.Palette.Accent.Alpha(.12)
			}
			return s.Transparent
		}),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
		s.Pressed(s.Background(s.Palette.SurfacePressed)),
	).Label(label).Tooltip(label)
	b.Children(func() {
		ui.Icon(icon).Style(s.Width(17), s.Height(17))
	})
	return b
}

func (a *app) compactToolbar(c *ui.Context, narrow, compactBar *ui.Memo[bool]) {
	minH := float32(44)
	if isAndroid {
		minH = 52
	}
	tb := ui.Row().Style(
		s.Height(func() s.Length { return s.Length(max(minH, c.TitleBar().Get().Height)) }),
		s.Shrink(0),
		s.Padding(func() s.Edges {
			t := c.TitleBar().Get()
			return s.Edges{Top: 0, Right: max(10, t.Right+8), Bottom: 0, Left: max(10, t.Left+10)}
		}),
		s.Gap(4),
		s.Align(s.Center),
		s.Background(s.Palette.Background),
		s.BorderWidth(0, 0, 1, 0),
		s.BorderColor(s.Palette.Border),
	)
	if !isAndroid {
		tb.DragWindow()
	}
	tb.Children(func() {
		folder := ui.ButtonBase().Style(
			s.Gap(6),
			s.Padding(6, 7),
			s.Radius(5),
			s.Shrink(1),
			s.MinWidth(52),
			s.MaxWidth(func() s.Length {
				if narrow.Get() || compactBar.Get() {
					return 120
				}
				return 220
			}),
			s.Align(s.Center),
			s.Hover(s.Background(s.Palette.SurfaceHover)),
			s.Pressed(s.Background(s.Palette.SurfacePressed)),
		).Label("打开文件夹").Tooltip(func() string {
			dir := a.dirSig.Get()
			if isAndroid {
				if dir == "" {
					return "打开文件夹"
				}
				return dir
			}
			return dir + "  ⌘O"
		}).OnClick(a.openFolder)
		folder.Children(func() {
			ui.Icon(iconFolder).Style(s.Width(16), s.Height(16), s.Shrink(0), s.TextColor(s.Palette.TextMuted))
			ui.Text(a.updateFolderLabelTracked).Style(s.FontSize(13), s.NoWrap(true), s.MaxLines(1), s.MinWidth(0))
		})
		ui.Show(a.loadingSig, func() {
			ui.Spinner().Style(s.Width(14), s.Height(14)).Label("读取文件夹")
		})
		ui.Spacer()
		ui.Show(func() bool { return !narrow.Get() }, func() {
			a.cullFilterCapsule(compactBar)
		})
		ui.Show(func() bool {
			if narrow.Get() || compactBar.Get() {
				return false
			}
			_ = a.photosRevSig.Get()
			return len(a.photos) > 0
		}, func() {
			ui.Text(func() string {
				items := a.visiblePhotosTracked()
				if a.modeSig.Get() == viewSingle && len(items) > 0 {
					return fmt.Sprintf("%d / %d", a.currentVisibleIndexTracked(items)+1, len(items))
				}
				return fmt.Sprintf("%d 张", len(items))
			}).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.NoWrap(true), s.Margin(0, 4, 0, 0))
		})
		ui.Show(func() bool {
			f := a.trackFilter()
			return strings.TrimSpace(f.Query) != "" || f.Ext != "" || f.HasISO || f.OnlyRaw
		}, func() {
			ui.Button("筛选中").Style(s.FontSize(11), s.Padding(3, 7), s.TextColor(s.Palette.Accent)).OnClick(func() {
				a.setToolsOpen(true)
				a.filterOpenSig.Set(true)
			})
		})
		ui.Show(func() bool { return a.modeSig.Get() == viewSingle }, func() {
			iconButton("网格", iconGrid, nil).OnClick(a.toggleGrid)
		}, func() {
			ui.Show(func() bool { return !narrow.Get() && !compactBar.Get() }, func() {
				iconButton("减小缩略图", iconMinus, nil).
					Tooltip("减小缩略图 · Ctrl + 滚轮向下").
					Disabled(func() bool { return a.gridSizeSig.Get() <= minGridSize }).
					OnClick(func() { a.resizeThumbnails(a.gridSizeSig.Peek() - gridSizeStep) })
				iconButton("增大缩略图", iconPlus, nil).
					Tooltip("增大缩略图 · Ctrl + 滚轮向上").
					Disabled(func() bool { return a.gridSizeSig.Get() >= maxGridSize }).
					OnClick(func() { a.resizeThumbnails(a.gridSizeSig.Peek() + gridSizeStep) })
				iconButton("复原缩略图", iconReset, nil).
					Tooltip("复原缩略图大小").
					OnClick(a.resetThumbnails)
			})
			iconButton("单图", iconSingle, nil).OnClick(a.toggleGrid)
		})
		iconButton("信息", iconInfo, a.infoOpenSig.Get).OnClick(a.toggleInfo)
		iconButton("工具", iconTools, a.toolsOpenSig.Get).OnClick(func() { a.setToolsOpen(!a.toolsOpenSig.Peek()) })
		settingsBtn := iconButton("设置", iconSettings, a.settingsOpenSig.Get).OnClick(a.toggleSettings)
		if !isAndroid {
			settingsBtn.Tooltip("设置  ⌘,")
		}
	})
}

func (a *app) toolsBar() {
	ui.Column().Style(
		s.Shrink(0),
		s.Background(s.Palette.Surface),
		s.BorderWidth(0, 0, 1, 0),
		s.BorderColor(s.Palette.Border),
	).Children(func() {
		ui.Row().Style(s.Padding(6, 14), s.Gap(8), s.Wrap(true), s.Align(s.Center)).Children(func() {
			ui.Dynamic(func() {
				curSort := a.sortSig.Get()
				desc := a.sortDescSig.Get()
				direction := "↑"
				if desc {
					direction = "↓"
				}
				ui.MenuButton(curSort.label()+" "+direction, func(m *ui.Menu) {
					for _, sm := range sortModes {
						mode := sm
						m.Item(mode.label()).Checked(a.sortSig.Peek() == mode).OnClick(func() {
							a.chooseSort(mode)
						})
					}
					m.Separator()
					m.Item("升序").Checked(!a.sortDescSig.Peek()).OnClick(func() { a.sortDescSig.Set(false) })
					m.Item("降序").Checked(a.sortDescSig.Peek()).OnClick(func() { a.sortDescSig.Set(true) })
				}).Label("排序")
			})
			a.formatMenu()
			ui.Button("筛选").OnClick(func() { a.filterOpenSig.Set(!a.filterOpenSig.Peek()) })
			ui.Show(func() bool { return a.trackFilter().active() }, func() {
				ui.Button("清除筛选").OnClick(a.resetFilters)
			})
			ui.Show(func() bool {
				_ = a.pickedRevSig.Get()
				_ = a.photosRevSig.Get()
				_ = a.trackFilter()
				cnt, _ := a.batchDragSummary()
				return cnt > 0
			}, func() {
				ui.Button("导出已选").Disabled(a.exportingSig).OnClick(a.exportPickedAsync)
			})
			ui.Show(func() bool {
				_ = a.pickedRevSig.Get()
				return a.hasAnyCullMarks()
			}, func() {
				ui.Button("清空标记").OnClick(a.clearPicks)
			})
			ui.Spacer()
			if a.checkForUpdates != nil {
				ui.Button("检查更新…").OnClick(a.checkForUpdates)
			}
			ui.MenuButton("外观", func(m *ui.Menu) {
				for i, label := range []string{"深色", "浅色", "跟随系统"} {
					idx := i
					m.Item(label).Checked(a.themeModeSig.Peek() == idx).OnClick(func() {
						a.setThemeMode(idx)
					})
				}
			})
		})
		ui.Show(a.filterOpenSig, func() {
			a.filterPanel()
		})
	})
}

func (a *app) formatMenu() {
	ui.Dynamic(func() {
		_ = a.photosRevSig.Get()
		curExt := a.filterExtSig.Get()
		label := "格式"
		if curExt != "" {
			label = strings.ToUpper(strings.TrimPrefix(curExt, "."))
		}
		ui.MenuButton(label, func(m *ui.Menu) {
			m.Item("全部格式").Checked(a.filterExtSig.Peek() == "").OnClick(func() {
				a.filterExtSig.Set("")
			})
			for _, ext := range a.extensionOptions() {
				e := ext
				m.Item(strings.ToUpper(strings.TrimPrefix(e, "."))).Checked(a.filterExtSig.Peek() == e).OnClick(func() {
					a.filterExtSig.Set(e)
				})
			}
		}).Label("格式筛选")
	})
}

func (a *app) filterPanel() {
	// Route flag checkboxes through synced proxy signals so toggling them from
	// the filter panel obeys the exact same mutual-exclusion rules and 0-pick
	// guard as the top-bar culling capsule.
	onlyPickedBox := ui.NewSignal(a.onlyPickedSig.Peek())
	ui.Watch(onlyPickedBox.Get, func(on, _ bool) {
		if on == a.onlyPickedSig.Peek() {
			return
		}
		if on && a.pickedCount() == 0 {
			onlyPickedBox.Set(false)
			a.setStatus("还没有已选照片，按 P 或点「留用」即可标记", false)
			return
		}
		if on {
			a.setFlagFilter(flagPicked)
		} else {
			a.onlyPickedSig.Set(false)
		}
	})
	ui.Watch(a.onlyPickedSig.Get, func(on, _ bool) {
		if onlyPickedBox.Peek() != on {
			onlyPickedBox.Set(on)
		}
	})

	hideRejectedBox := ui.NewSignal(a.hideRejectedSig.Peek())
	ui.Watch(hideRejectedBox.Get, func(on, _ bool) {
		if on == a.hideRejectedSig.Peek() {
			return
		}
		a.toggleHideRejected()
	})
	ui.Watch(a.hideRejectedSig.Get, func(on, _ bool) {
		if hideRejectedBox.Peek() != on {
			hideRejectedBox.Set(on)
		}
	})

	ui.Column().Style(s.Padding(0, 14, 10), s.Gap(6)).Children(func() {
		ui.Row().Style(s.Gap(10), s.Wrap(true), s.Align(s.Center)).Children(func() {
			ui.SearchField(a.filterQuerySig).Placeholder("搜索文件名").Label("搜索文件名").Style(s.Width(200))
			ui.Checkbox(a.filterOnlyRawSig, "仅 RAW")
			ui.Checkbox(onlyPickedBox, "仅已选")
			ui.Checkbox(hideRejectedBox, "隐藏已排除")
			ui.Checkbox(a.filterHasISOSig, "ISO 范围")
			ui.TextInput(a.isoMinTextSig).Label("最小 ISO").Placeholder("最小").Disabled(func() bool { return !a.filterHasISOSig.Get() }).Style(s.Width(70))
			ui.Text("—").Style(s.TextColor(s.Palette.TextMuted))
			ui.TextInput(a.isoMaxTextSig).Label("最大 ISO").Placeholder("最大").Disabled(func() bool { return !a.filterHasISOSig.Get() }).Style(s.Width(70))
		})
		ui.Show(func() bool { return parseISORange(a.isoMinTextSig.Get(), a.isoMaxTextSig.Get()).err != "" }, func() {
			ui.Text(func() string { return parseISORange(a.isoMinTextSig.Get(), a.isoMaxTextSig.Get()).err }).Style(s.FontSize(11), s.TextColor(s.Palette.Danger))
		})
	})
}

func (a *app) photoContent(c *ui.Context, narrow, compactStage *ui.Memo[bool]) {
	ui.Show(func() bool { return len(a.visiblePhotosTracked()) == 0 }, func() {
		a.emptyView()
	}, func() {
		ui.Show(func() bool { return a.modeSig.Get() == viewGrid }, func() {
			a.gridView()
		}, func() {
			a.imageStage(c, narrow, compactStage)
		})
	})
}

func (a *app) emptyView() {
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Gap(14), s.Padding(20)).Children(func() {
		ui.Icon(iconSingle).Style(s.Width(32), s.Height(32), s.TextColor(s.Palette.TextMuted))
		ui.Text(func() string {
			if a.trackFilter().active() {
				return "没有符合条件的照片"
			}
			if a.loadingSig.Get() {
				return "正在读取照片…"
			}
			if a.dirSig.Get() != "" {
				return "文件夹里没有支持的图片"
			}
			return "打开一个文件夹开始浏览"
		}).Style(s.FontSize(16))
		ui.Text(func() string {
			if a.trackFilter().active() {
				return "试试调整筛选条件"
			}
			if a.loadingSig.Get() {
				return ""
			}
			if a.dirSig.Get() != "" {
				return "可以选择另一个文件夹"
			}
			return "JPEG、PNG、WebP、TIFF 与相机 RAW"
		}).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		ui.Show(func() bool { return a.trackFilter().active() }, func() {
			ui.Button("清除筛选").OnClick(a.resetFilters)
		}, func() {
			ui.PrimaryButton("打开文件夹").OnClick(a.openFolder)
		})
	})
}

type stageOutcome struct {
	state       string // "loading", "image", "error"
	errText     string
	fullResPath string
	fullResEdge int
}

const fullResPreheatDelay = 350 * time.Millisecond

func (a *app) imageStage(c *ui.Context, narrow, compactStage *ui.Memo[bool]) {
	navH := float32(44)
	if isAndroid {
		navH = 52
	}
	stage := ui.NewMemo(func() stageOutcome {
		_ = a.imageRevSig.Get()
		_ = a.zoomEdgeSig.Get()
		p, ok := a.selectedPhotoTracked()
		if !ok {
			a.updateStageBitmap(nil)
			return stageOutcome{state: "loading"}
		}
		_ = a.imagePathSignal(p.Path).Get()
		if a.viewer.path != p.Path {
			a.clearPhotoErrors(p.Path)
			a.viewer = imageViewport{el: a.viewer.el, path: p.Path, viewport: a.viewer.viewport}
		}
		items := a.visiblePhotosTracked()
		idx := a.currentVisibleIndexTracked(items)
		baseTarget := a.singlePreviewEdge(c)
		previewTarget := a.zoomedPreviewEdge(p, baseTarget)
		if !isAndroid {
			a.preloadAdjacent(items, idx, baseTarget)
		}

		var placeholder *ui.Bitmap
		var bm *ui.Bitmap
		var err error
		var pending bool
		if ready := a.cachedImageAtLeast(p, true, previewTarget); ready != nil {
			bm = ready
		} else {
			if p.Ext == ".jpg" || p.Ext == ".jpeg" || p.isRaw() {
				placeholder = a.cachedImage(p, false)
				if placeholder == nil {
					low, _, lowPending := a.image(p, false)
					placeholder = low
					// On Android (single USB worker), let the tiny thumbnail
					// complete before starting the large preview; on desktop,
					// enqueue both in parallel so workers decode simultaneously.
					if isAndroid && lowPending && low == nil {
						a.updateStageBitmap(nil)
						return stageOutcome{state: "loading"}
					}
				}
			}
			bm, err, pending = a.image(p, true, previewTarget)
		}
		switch {
		case bm != nil:
			if isAndroid {
				a.preloadAdjacent(items, idx, baseTarget)
			}
			a.updateStageBitmap(bm)
			return stageOutcome{state: "image", fullResPath: p.Path, fullResEdge: previewTarget}
		case pending:
			if placeholder != nil {
				a.updateStageBitmap(placeholder)
				return stageOutcome{state: "image"}
			}
			a.updateStageBitmap(nil)
			return stageOutcome{state: "loading"}
		default:
			a.updateStageBitmap(nil)
			msg := ""
			if err != nil {
				msg = err.Error()
			}
			return stageOutcome{state: "error", errText: msg}
		}
	})

	// Debounce full-resolution background preheating so rapid culling / flipping
	// keeps all workers focused on upcoming previews instead of decoding 24-45 MP
	// full-res frames for photos the user already moved past.
	ui.Effect(func() {
		out := stage.Get()
		a.cancelFullResTimer()
		if !platformEagerFullResolution() || out.fullResPath == "" {
			return
		}
		targetPath := out.fullResPath
		targetEdge := out.fullResEdge
		a.fullResCancel = c.After(fullResPreheatDelay, func() {
			a.fullResCancel = nil
			if a.modeSig.Peek() != viewSingle || a.selectedPathSig.Peek() != targetPath {
				return
			}
			if p, ok := a.photoByPath(targetPath); ok {
				a.preloadFullResolution(p, targetEdge)
			}
		})
	})
	ui.OnCleanup(func() {
		a.cancelFullResTimer()
	})

	// Keep the dark photo stage under its own dark theme so switching the app
	// to Light Mode never paints glaring white borders or dim accents inside the
	// dark canvas and bottom controls.
	ui.Themed(makeDarkTheme()).Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0), s.Background(s.Hex("#111315"))).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
			ui.Box().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				ui.Show(func() bool { return stage.Get().state == "image" }, func() {
					a.photoCanvas(c)
				}, func() {
					ui.Show(func() bool { return stage.Get().state == "error" }, func() {
						ui.Column().Style(s.Align(s.Center), s.Justify(s.Center), s.Gap(8), s.Padding(16)).Children(func() {
							ui.Text("无法显示这张图片").Style(s.TextColor(s.Hex("#eceeeb")))
							ui.Show(func() bool { return stage.Get().errText != "" }, func() {
								ui.Text(func() string { return stage.Get().errText }).Style(s.MaxWidth(500), s.MaxLines(3), s.FontSize(12), s.TextColor(s.Palette.TextMuted))
							})
							ui.Show(func() bool {
								msg := strings.ToLower(stage.Get().errText)
								return strings.Contains(msg, "input/output error") || strings.Contains(msg, "no such file")
							}, func() {
								ui.Text("外置读卡器连接可能已断开，插稳后可点重试").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
							})
							ui.Button("重试").OnClick(func() {
								if p, ok := a.selectedPhoto(); ok {
									a.retryPhoto(p.Path)
								}
							})
						})
					}, func() {
						ui.Text("正在读取图片…").Style(s.TextColor(s.Palette.TextMuted), s.FontSize(12))
					})
				})

				// Subtle non-blocking top-left HUD showing active flag & star rating.
				ui.Row().Style(
					s.Position(s.Absolute),
					s.Top(12),
					s.Left(14),
					s.Gap(6),
					s.Align(s.Center),
				).PassThrough(func() bool { return true }).Children(func() {
					ui.Show(func() bool {
						_ = a.pickedRevSig.Get()
						return a.isPicked(a.selectedPathSig.Get())
					}, func() {
						ui.Row().Style(
							s.Padding(3, 8),
							s.Radius(12),
							s.Gap(4),
							s.Align(s.Center),
							s.Background(s.Palette.Accent.Alpha(.9)),
						).Children(func() {
							ui.Icon(iconPick).Style(s.Width(11), s.Height(11), s.TextColor(s.Palette.AccentText))
							ui.Text("已选").Style(s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(s.Palette.AccentText))
						})
					})
					ui.Show(func() bool {
						_ = a.pickedRevSig.Get()
						return a.isRejected(a.selectedPathSig.Get())
					}, func() {
						ui.Row().Style(
							s.Padding(3, 8),
							s.Radius(12),
							s.Gap(4),
							s.Align(s.Center),
							s.Background(s.Hex("#d97a7a").Alpha(.88)),
						).Children(func() {
							ui.Icon(iconReject).Style(s.Width(11), s.Height(11), s.TextColor(s.Hex("#240c0c")))
							ui.Text("已排除").Style(s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(s.Hex("#240c0c")))
						})
					})
					ui.Show(func() bool {
						_ = a.pickedRevSig.Get()
						return a.photoRating(a.selectedPathSig.Get()) > 0
					}, func() {
						ui.Box().Style(
							s.Padding(3, 8),
							s.Radius(12),
							s.Background(s.Hex("#141618").Alpha(.82)),
							s.BorderWidth(1),
							s.BorderColor(s.Hex("#d7be82").Alpha(.35)),
						).Children(func() {
							ui.Text(func() string {
								_ = a.pickedRevSig.Get()
								return strings.Repeat("★", int(a.photoRating(a.selectedPathSig.Get())))
							}).Style(s.FontSize(11), s.TextColor(s.Hex("#d7be82")))
						})
					})
				})

				// Desktop hover edge navigation (disabled on Android touchscreens where
				// horizontal swipes and bottom buttons navigate without hover overlays).
				if !isAndroid {
					ui.Show(func() bool {
						items := a.visiblePhotosTracked()
						return a.currentVisibleIndexTracked(items) > 0
					}, func() {
						a.edgeNavigation(c, false, "上一张", iconLeft, func() { a.selectRelative(-1) })
					})
					ui.Show(func() bool {
						items := a.visiblePhotosTracked()
						idx := a.currentVisibleIndexTracked(items)
						return idx >= 0 && idx < len(items)-1
					}, func() {
						a.edgeNavigation(c, true, "下一张", iconRight, func() { a.selectRelative(1) })
					})
				}
			})

			// On narrow screens (e.g. Android portrait), render culling controls on
			// their own centered row with touch-sized targets so nothing clips.
			ui.Show(narrow, func() {
				ui.Row().Style(s.Shrink(0), s.Padding(4, 8, 2), s.Justify(s.Center), s.Align(s.Center)).Children(func() {
					a.singleCullControls(compactStage, true)
				})
			})

			ui.Row().Style(s.Height(navH), s.Shrink(0), s.Padding(0, 8), s.Align(s.Center), s.Gap(4)).Children(func() {
				iconButton("上一张", iconLeft, nil).
					Disabled(func() bool {
						items := a.visiblePhotosTracked()
						return a.currentVisibleIndexTracked(items) <= 0
					}).
					OnClick(func() { a.selectRelative(-1) })
				iconButton("下一张", iconRight, nil).
					Disabled(func() bool {
						items := a.visiblePhotosTracked()
						idx := a.currentVisibleIndexTracked(items)
						return idx < 0 || idx >= len(items)-1
					}).
					OnClick(func() { a.selectRelative(1) })

				ui.Text(func() string {
					if p, ok := a.selectedPhotoTracked(); ok {
						return p.Name
					}
					return ""
				}).Style(s.FontSize(11), s.TextColor(s.Hex("#a0aaa3")), s.NoWrap(true), s.MaxLines(1), s.Grow(1), s.MinWidth(0))

				// Inline Scheme 2 culling capsule on desktop; compact stage hides
				// button text labels so zoom controls stay visible even at 760px.
				ui.Show(func() bool { return !narrow.Get() }, func() {
					a.singleCullControls(compactStage, false)
				})

				if isAndroid {
					iconButton("分享照片", iconShare, nil).Tooltip("分享当前或已选照片").OnClick(a.shareTargetPhotos)
					iconButton("导出照片", iconExport, nil).
						Tooltip("导出当前或已选照片到 jianshan-picked/").
						Disabled(a.exportingSig).
						OnClick(a.exportPickedAsync)
				} else {
					dragSingle := func() transfer.Data {
						if p, ok := a.selectedPhoto(); ok {
							if data, err := transfer.FileData(p.Path); err == nil {
								return data
							}
						}
						return transfer.Data{}
					}
					ui.Show(compactStage, func() {
						iconButton("拖出单图", iconDragOut, nil).
							Tooltip("按住拖出当前单张照片到其他应用").
							DragDataFrom(dragSingle)
					}, func() {
						ui.Button("拖出单图").Style(s.FontSize(11), s.Padding(4, 9)).
							Tooltip("按住拖出当前单张照片到其他应用").
							DragDataFrom(dragSingle)
					})
				}

				ready := func() bool {
					_ = a.viewportRevSig.Get()
					_ = a.imageRevSig.Get()
					if path := a.selectedPathSig.Get(); path != "" {
						_ = a.imagePathSignal(path).Get()
					}
					return a.viewer.width > 0
				}
				iconButton("缩小", iconMinus, nil).Disabled(func() bool { return !ready() }).OnClick(func() { a.viewer.zoomCenter(.8); a.notifyViewport() })
				ui.Button(func() string {
					if compactStage.Get() {
						return "适合"
					}
					return "适合窗口"
				}).Style(
					s.FontSize(11),
					s.Padding(4, 8),
					s.MinWidth(func() s.Length {
						if compactStage.Get() {
							return 44
						}
						return 68
					}),
				).Label("适合窗口").Tooltip("适合当前屏幕显示区域").Disabled(func() bool { return !ready() }).OnClick(func() { a.viewer.reset(); a.notifyViewport() })
				iconButton("放大", iconPlus, nil).Disabled(func() bool { return !ready() }).OnClick(func() { a.viewer.zoomCenter(1.25); a.notifyViewport() })
			})
		})
	})
}

// The preview only needs to cover the current photo area at actual screen
// density. Bucketing keeps small window resizes from decoding every frame.
func (a *app) singlePreviewEdge(c *ui.Context) int {
	w, h := a.viewer.viewport.W, a.viewer.viewport.H
	if w <= 0 || h <= 0 {
		sz := c.Size().Peek()
		w, h = sz.Width, sz.Height
		if a.infoOpenSig.Peek() && a.infoPercentSig.Peek() > 0 && w >= 760 {
			w *= (100 - a.infoPercentSig.Peek()) / 100
		}
	}
	scale := a.displayScale(c)
	return min(imageEdgeBucket(int(max(w, h)*scale)), platformMaxPreviewEdge())
}

func (a *app) zoomedPreviewEdge(p photo, base int) int {
	if a.viewer.path != p.Path || a.viewer.width <= 0 || a.viewer.height <= 0 || a.viewer.scale <= 0 {
		return base
	}
	fit := a.viewer.fitScale()
	if fit <= 0 {
		return base
	}
	factor := a.viewer.currentScale() / fit
	if factor <= 1.25 {
		return base
	}
	maxEdge := platformMaxPreviewEdge()
	maxSourceEdge := 0
	if p.Meta.Width > 0 && p.Meta.Height > 0 {
		maxSourceEdge = min(max(p.Meta.Width, p.Meta.Height), maxEdge)
	}
	if p.isRaw() {
		if rawMax := rawIndexMaxPreviewEdge(p.Path); rawMax > 0 {
			if maxSourceEdge == 0 || rawMax < maxSourceEdge {
				maxSourceEdge = rawMax
			}
		}
	}
	target := int(float32(base) * factor)
	if maxSourceEdge > 0 {
		target = min(target, maxSourceEdge)
	} else {
		target = min(target, maxEdge)
	}
	return max(base, imageEdgeBucket(target))
}

func (a *app) preloadFullResolution(p photo, currentEdge int) {
	if !platformEagerFullResolution() {
		return
	}
	maxEdge := platformMaxPreviewEdge()
	target := maxEdge
	if p.Meta.Width > 0 && p.Meta.Height > 0 {
		target = min(max(p.Meta.Width, p.Meta.Height), maxEdge)
	}
	if p.isRaw() {
		if rawIndexIsNoFastPath(p.Path) {
			// Previewless RAWs rely on external platform demosaic (e.g. macOS
			// sips, capped at 4096px); skip redundant background full-res runs.
			return
		}
		if rawMax := rawIndexMaxPreviewEdge(p.Path); rawMax > 0 {
			target = min(target, rawMax)
		}
	}
	target = imageEdgeBucket(target)
	if target <= currentEdge {
		return
	}
	// Avoid thrashing small preview caches with a single massive full-res RGBA
	// bitmap during normal flipping; users zooming in still decode on demand.
	estBytes := int64(target) * int64(target) * 3
	if estBytes > a.previewCacheBudget()*45/100 {
		return
	}
	a.preloadFullImage(p, target)
}

func (a *app) preloadAdjacent(items []photo, idx, edge int) {
	radius := a.preloadRadius()
	var keep []photo
	currentPath := ""
	if idx >= 0 && idx < len(items) {
		lo := max(0, idx-radius)
		hi := min(len(items), idx+radius+1)
		keep = items[lo:hi]
		currentPath = items[idx].Path
	}
	a.cancelStalePreloads(keep, currentPath)
	if len(keep) == 0 {
		return
	}
	// Enqueue in movement-direction priority order (+1d, +2d, -1d, +3d, -2d, ...)
	// so the immediate next photo always decodes first instead of waiting behind
	// already-viewed backward neighbors.
	d := a.navDir
	if d >= 0 {
		d = 1
	} else {
		d = -1
	}
	enqueue := func(n int) {
		if n >= 0 && n < len(items) && n != idx {
			a.preloadImage(items[n], edge)
		}
	}
	enqueue(idx + d)
	if radius >= 2 {
		enqueue(idx + 2*d)
	}
	enqueue(idx - d)
	for step := 3; step <= radius; step++ {
		enqueue(idx + step*d)
		enqueue(idx - (step-1)*d)
	}
	if radius >= 2 {
		enqueue(idx - radius*d)
	}
}

func (a *app) edgeNavigation(c *ui.Context, right bool, label string, icon *ui.SVG, click func()) {
	sideAttr := s.Left(0)
	if right {
		sideAttr = s.Right(0)
	}
	hovered := ui.NewSignal(false)
	edge := ui.Box().Style(
		s.Position(s.Absolute),
		s.Top(0),
		s.Bottom(0),
		sideAttr,
		s.Width(112),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(0, 10),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(s.Hex("#ffffff").Alpha(.08))),
	).PassThrough(func() bool {
		_ = a.viewportRevSig.Get()
		return c.Modifiers()&ui.Ctrl != 0 || a.viewer.pressed
	}).OnHover(func(in bool) {
		hovered.Set(in)
	}).OnClick(click).Label(label).Tooltip(label)
	edge.Children(func() {
		ui.Show(hovered, func() {
			ui.Icon(icon).Style(s.Width(34), s.Height(34), s.TextColor(s.Hex("#eceeeb")))
		})
	})
}

func (a *app) gridView() {
	c := ui.Current()
	size := a.gridSizeSig.Peek()
	initialIdx := a.currentVisibleIndex(a.visiblePhotos())
	// Defer initial ScrollTo until after the first layout pass computes the
	// actual column count (g.cols): before layout, GridView defaults to 1
	// column, so ScrollTo(idx) divides by 1 instead of cols and either gets
	// dropped as out-of-range (leaving scroll at top) or lands on the wrong row.
	// Holding thumbnail scheduling during that single measurement frame also
	// avoids queueing row-0 decodes before jumping to initialIdx.
	scrollReady := ui.NewSignal(initialIdx <= 0)
	// Handle Ctrl+wheel / pinch on a wrapper Box rather than directly on
	// GridView: calling OnScroll on a virtual container replaces its internal
	// scroll handler, which breaks both wheel scrolling and scrollbar dragging.
	var grid *ui.GridElement[photo, string]
	ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).
		OnScroll(a.gridScroll).
		OnPinch(a.gridPinch).
		Children(func() {
			grid = ui.GridView(a.visiblePhotosTracked, func(p photo) string { return p.Path }, func(p photo, _ ui.ListRow) {
				tile := ui.Column().Style(
					s.Width(s.Fill),
					s.Height(s.Fill),
					s.Padding(5),
					s.Gap(6),
				)
				if !isAndroid {
					path := p.Path
					tile = tile.DragDataFrom(func() transfer.Data {
						if data, dragErr := transfer.FileData(path); dragErr == nil {
							return data
						}
						return transfer.Data{}
					})
				}
				tile.Children(func() {
					ui.Box().Style(
						s.Grow(1),
						s.MinHeight(0),
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Background(s.Hex("#111315")),
						s.Radius(3),
						s.Overflow(s.Clip),
					).Children(func() {
						ui.Dynamic(func() {
							if !scrollReady.Get() {
								if bm := a.cachedImage(p, false); bm != nil {
									ui.Image(bm).Fit(ui.Contain).Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0))
								} else {
									ui.Text("…").Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
								}
								return
							}
							_ = a.imageRevSig.Get()
							_ = a.imagePathSignal(p.Path).Get()
							bm, err, pending := a.image(p, false)
							if bm != nil {
								ui.Image(bm).Fit(ui.Contain).Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0))
							} else {
								label := p.typeLabel()
								if pending {
									label = "…"
								} else if err != nil {
									label += " · 无预览"
								}
								ui.Text(label).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
							}
						})
						ui.Show(func() bool {
							_ = a.cullPathSignal(p.Path).Get()
							return a.isRejected(p.Path)
						}, func() {
							ui.Box().Style(
								s.Position(s.Absolute),
								s.Top(0),
								s.Right(0),
								s.Bottom(0),
								s.Left(0),
								s.Background(s.Hex("#111315").Alpha(.58)),
							).PassThrough(func() bool { return true })
							ui.Box().Style(
								s.Position(s.Absolute),
								s.Top(6),
								s.Right(6),
								s.Width(22),
								s.Height(22),
								s.Radius(11),
								s.Background(s.Hex("#d97a7a").Alpha(.9)),
								s.Align(s.Center),
								s.Justify(s.Center),
							).Children(func() {
								ui.Icon(iconReject).Style(s.Width(12), s.Height(12), s.TextColor(s.Hex("#240c0c")))
							})
						})
						ui.Show(func() bool {
							_ = a.cullPathSignal(p.Path).Get()
							return a.isPicked(p.Path)
						}, func() {
							ui.Box().Style(
								s.Position(s.Absolute),
								s.Top(6),
								s.Right(6),
								s.Width(22),
								s.Height(22),
								s.Radius(11),
								s.Background(s.Palette.Accent),
								s.Align(s.Center),
								s.Justify(s.Center),
							).Children(func() {
								ui.Icon(iconPick).Style(s.Width(13), s.Height(13), s.TextColor(s.Palette.AccentText))
							})
						})
					})
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4)).Children(func() {
						ui.Text(p.Name).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.NoWrap(true), s.MaxLines(1), s.Grow(1), s.MinWidth(0))
						ui.Show(func() bool {
							_ = a.cullPathSignal(p.Path).Get()
							return a.photoRating(p.Path) > 0
						}, func() {
							ui.Text(func() string {
								_ = a.cullPathSignal(p.Path).Get()
								return strings.Repeat("★", int(a.photoRating(p.Path)))
							}).Style(s.FontSize(10), s.TextColor(func() s.Color { return starGoldColor(c) }), s.NoWrap(true), s.Shrink(0))
						})
					})
				})
			}).CellSize(size, size-10).
				Select(a.selectedPathSig).
				ItemLabel(func(p photo) string { return p.Name }).
				OnActivate(func(p photo) {
					a.cancelPendingThumbnails()
					a.selectedPathSig.Set(p.Path)
					a.viewer.reset()
					a.zoomEdgeSig.Set(zoomEdgeState{})
					a.viewportRevSig.Set(a.viewportRevSig.Peek() + 1)
					a.modeSig.Set(viewSingle)
				}).
				Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(12))
		})

	a.gridEl = grid
	grid.Focus()

	ui.Watch(a.gridSizeSig.Get, func(sz, _ float32) {
		grid.CellSize(sz, sz-10)
	})

	// When sort order or filters change while staying in grid view (or when
	// re-rating under sortRating), scroll the selected photo back into view.
	type gridOrderKey struct {
		sort      sortMode
		desc      bool
		filter    filterState
		ratingRev uint64
	}
	ui.Watch(func() gridOrderKey {
		sm := a.sortSig.Get()
		var rRev uint64
		if sm == sortRating {
			rRev = a.pickedRevSig.Get()
		}
		return gridOrderKey{
			sort:      sm,
			desc:      a.sortDescSig.Get(),
			filter:    a.trackFilter(),
			ratingRev: rRev,
		}
	}, func(_, _ gridOrderKey) {
		if !grid.Valid() {
			return
		}
		b := grid.Bounds()
		if b.W <= 0 || b.H <= 0 {
			return
		}
		items := a.visiblePhotos()
		idx := a.currentVisibleIndex(items)
		if idx < 0 && len(items) > 0 {
			idx = 0
		}
		if idx >= 0 {
			grid.ScrollTo(idx, s.Center)
		}
	})

	if initialIdx > 0 {
		// Two-stage AfterFrame:
		//  - stage 0 (after frame 1): g.cols is known; call ScrollTo without
		//    enabling scrollReady so MyGo's synchronous reactive flush does
		//    not enqueue row-0 thumbnails before row-0 cells are dropped.
		//  - stage 1 (after frame 2): GridView has jumped to initialIdx and
		//    dropped row-0 cells; flip scrollReady so only target cells decode.
		stage := 0
		ui.AfterFrame(func() {
			if stage >= 2 || !grid.Valid() {
				return
			}
			if stage == 0 {
				b := grid.Bounds()
				if b.W <= 0 || b.H <= 0 {
					return
				}
				if idx := a.currentVisibleIndex(a.visiblePhotos()); idx >= 0 {
					stage = 1
					grid.ScrollTo(idx, s.Center)
				} else {
					stage = 2
					scrollReady.Set(true)
				}
				return
			}
			stage = 2
			scrollReady.Set(true)
		})
	}
}

func (a *app) infoPanel() {
	c := ui.Current()
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Surface)).Children(func() {
		ui.Column().Style(s.Padding(20, 18), s.Gap(16)).Selectable().Children(func() {
			ui.Text("照片信息").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			ui.Dynamic(func() {
				_ = a.metaRevSig.Get()
				p, ok := a.selectedPhotoTracked()
				if !ok {
					ui.Text("选择一张图片后显示").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
					return
				}
				ui.Text(p.Name).Style(s.FontSize(16), s.FontWeight(s.Medium), s.NoWrap(true), s.MaxLines(1)).Tooltip(p.Name)
				ui.Row().Style(s.Gap(12)).Children(func() {
					exposureStat("ISO", valueOrUnknown(strings.TrimPrefix(p.Meta.ISO, "ISO ")))
					exposureStat("快门", valueOrUnknown(strings.TrimSuffix(p.Meta.Shutter, " s")))
					exposureStat("光圈", valueOrUnknown(p.Meta.Aperture))
				})
				ui.Divider()
				ui.Dynamic(func() {
					_ = a.pickedRevSig.Get()
					flag := a.photoFlag(p.Path)
					rating := a.photoRating(p.Path)
					flagLabel := "未标记"
					flagColor := s.Palette.TextMuted
					switch flag {
					case flagPicked:
						flagLabel = "✓ 留用"
						flagColor = s.Palette.Accent
					case flagRejected:
						flagLabel = "✕ 已排除"
						flagColor = rejectRedColor(c)
					}
					ratingLabel := "未评分"
					ratingColor := s.Palette.TextMuted
					if rating > 0 {
						ratingLabel = strings.Repeat("★", int(rating)) + strings.Repeat("☆", int(5-rating))
						ratingColor = starGoldColor(c)
					}
					ui.Column().Style(s.Gap(8)).Children(func() {
						ui.Row().Style(s.Gap(10), s.Align(s.Center)).Children(func() {
							ui.Text("选片状态").Style(s.FontSize(11), s.Width(52), s.Shrink(0), s.TextColor(s.Palette.TextMuted))
							ui.Text(flagLabel).Style(s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(flagColor))
						})
						ui.Row().Style(s.Gap(10), s.Align(s.Center)).Children(func() {
							ui.Text("星级评分").Style(s.FontSize(11), s.Width(52), s.Shrink(0), s.TextColor(s.Palette.TextMuted))
							ui.Text(ratingLabel).Style(s.FontSize(11), s.TextColor(ratingColor))
						})
					})
				})
				ui.Divider()
				infoRow("相机", p.Meta.Camera)
				infoRow("镜头", p.Meta.Lens)
				infoRow("焦距", p.Meta.FocalLength)
				captured := ""
				if !p.Meta.Captured.IsZero() {
					captured = p.Meta.Captured.Format("2006-01-02 15:04:05")
				}
				infoRow("拍摄时间", captured)
				ui.Divider()
				dimensions := ""
				if p.Meta.Width > 0 && p.Meta.Height > 0 {
					dimensions = fmt.Sprintf("%d × %d", p.Meta.Width, p.Meta.Height)
				}
				infoRow("尺寸", dimensions)
				infoRow("格式", p.typeLabel())
				sizeStr := ""
				if !p.StatPending {
					sizeStr = formatBytes(p.Size)
				}
				modStr := ""
				if !p.Modified.IsZero() {
					modStr = p.Modified.Format("2006-01-02 15:04")
				}
				infoRow("大小", sizeStr)
				infoRow("修改时间", modStr)
				if !isAndroid {
					ui.Divider()
					ui.Text("快捷键：P 留用 · X 排除 · U 清除 · 1-5 星 · 0 清星 · A 自动下一张").
						Style(s.FontSize(10), s.TextColor(s.Palette.TextMuted), s.MaxLines(2))
				}
			})
		})
	})
}

func (a *app) folderBrowserSheet() {
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16, 16), s.Gap(12)).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Text("选择照片文件夹").Style(s.FontSize(16), s.FontWeight(s.Semibold), s.Grow(1))
			ui.Button("刷新").Tooltip("刷新外置存储、读卡器与目录列表").OnClick(a.refreshFolderBrowser)
			ui.Button("关闭").OnClick(func() { a.folderBrowserOpenSig.Set(false) })
		})

		ui.Show(func() bool { return isAndroid && !a.storageGrantedSig.Get() }, func() {
			ui.Column().Style(
				s.Padding(12, 14),
				s.Gap(8),
				s.Radius(8),
				s.Background(s.Palette.Surface),
				s.BorderWidth(1),
				s.BorderColor(s.Palette.Border),
			).Children(func() {
				ui.Text("需要「所有文件访问权限」才能直接读取平板照片目录与外置读卡器（不复制原图占用缓存）").Style(s.FontSize(12), s.TextColor(s.Palette.Text))
				ui.Row().Style(s.Gap(8), s.Wrap(true)).Children(func() {
					ui.PrimaryButton("去开启权限").OnClick(a.requestAllFilesAccess)
					ui.Button("已开启，刷新").OnClick(a.refreshFolderBrowser)
					ui.Button("改用系统选单张图").OnClick(a.openSystemFilesFallback)
				})
			})
		})

		ui.Dynamic(func() {
			quick := a.quickFoldersSig.Get()
			if len(quick) == 0 {
				return
			}
			ui.Row().Style(s.Gap(6), s.Wrap(true)).Children(func() {
				for _, q := range quick {
					qf := q
					btn := ui.Button(qf.Label).Style(s.FontSize(12))
					if qf.External {
						btn = btn.Style(
							s.BorderWidth(1),
							s.BorderColor(s.Palette.Accent),
							s.Background(s.Palette.Accent.Alpha(.12)),
							s.TextColor(s.Palette.Accent),
						)
					}
					btn.OnClick(func() {
						a.browseFolder(qf.Path)
					})
				}
			})
		})

		ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			iconButton("上一级目录", iconUp, nil).
				Disabled(func() bool {
					cur := a.browseDirSig.Get()
					vols := a.storageVolumesSig.Get()
					return cur == "" || parentFolderFor(cur, isAndroid, platformDefaultBrowseRoot(), vols) == cur
				}).
				OnClick(a.browseParentFolder)
			ui.Text(a.browseDirSig).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.Grow(1), s.MinWidth(0), s.NoWrap(true), s.MaxLines(1))
			ui.PrimaryButton(func() string {
				n := a.browsePhotoCountSig.Get()
				if n > 0 {
					return fmt.Sprintf("打开此目录 (%d 张)", n)
				}
				return "打开此目录"
			}).OnClick(func() {
				dir := a.browseDirSig.Peek()
				if dir != "" {
					a.folderBrowserOpenSig.Set(false)
					a.loadFolderAsync(dir)
				}
			})
		})

		ui.Show(func() bool { return a.browseErrSig.Get() != "" }, func() {
			ui.Text(func() string { return "无法读取目录：" + a.browseErrSig.Get() }).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
		})

		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
			ui.Column().Style(s.Gap(4)).Children(func() {
				ui.Show(a.browseLoadingSig, func() {
					ui.Text("正在读取目录…").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.Padding(8))
				}, func() {
					ui.For(a.browseDirsSig, func(e folderEntry) string { return e.Path }, func(e folderEntry) {
						entry := e
						row := ui.ButtonBase().Style(
							s.Width(s.Fill),
							s.Padding(10, 12),
							s.Radius(6),
							s.Gap(10),
							s.Align(s.Center),
							s.Hover(s.Background(s.Palette.SurfaceHover)),
							s.Pressed(s.Background(s.Palette.SurfacePressed)),
						).Label(entry.Name).OnClick(func() {
							a.browseFolder(entry.Path)
						})
						row.Children(func() {
							ui.Icon(iconFolder).Style(s.Width(18), s.Height(18), s.TextColor(s.Palette.Accent))
							ui.Text(entry.Name).Style(s.FontSize(14), s.Grow(1), s.NoWrap(true), s.MaxLines(1))
						})
					})
					ui.Show(func() bool {
						return !a.browseLoadingSig.Get() && a.browseErrSig.Get() == "" && len(a.browseDirsSig.Get()) == 0
					}, func() {
						ui.Text("此目录下没有子文件夹").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.Padding(8))
					})
				})
			})
		})
	})
}

func (a *app) cullFilterCapsule(compact *ui.Memo[bool]) {
	c := ui.Current()
	ui.Show(func() bool {
		_ = a.photosRevSig.Get()
		return len(a.photos) > 0
	}, func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
			ui.Row().Style(
				s.Background(s.Palette.Surface),
				s.BorderWidth(1),
				s.BorderColor(s.Palette.Border),
				s.Radius(7),
				s.Padding(2),
				s.Gap(2),
				s.Align(s.Center),
			).Children(func() {
				segPad := func() s.Edges {
					if compact.Get() {
						return s.Edges{Top: 0, Right: 6, Bottom: 0, Left: 6}
					}
					return s.Edges{Top: 0, Right: 8, Bottom: 0, Left: 8}
				}
				// 1. All photos button
				allActive := func() bool {
					return !a.onlyPickedSig.Get() && !a.onlyRejectedSig.Get() && a.minRatingSig.Get() == 0 && !a.hideRejectedSig.Get()
				}
				ui.ButtonBase().Style(
					s.Height(24),
					s.Padding(segPad),
					s.Radius(5),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(func() s.Color {
						if allActive() {
							return s.Palette.Accent.Alpha(.14)
						}
						return s.Transparent
					}),
					s.TextColor(func() s.Color {
						if allActive() {
							return s.Palette.Accent
						}
						return s.Palette.TextMuted
					}),
					s.Hover(s.Background(s.Palette.SurfaceHover)),
				).Label("全部照片").Tooltip("显示全部照片（清除选片与星级筛选）").OnClick(func() {
					a.setFlagFilter(flagNone)
				}).Children(func() {
					ui.Text(func() string {
						_ = a.photosRevSig.Get()
						return fmt.Sprintf("全部 %d", len(a.photos))
					}).Style(s.FontSize(11), s.NoWrap(true))
				})

				// 2. Picked filter toggle button
				ui.ButtonBase().Style(
					s.Height(24),
					s.Padding(segPad),
					s.Radius(5),
					s.Gap(4),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(func() s.Color {
						if a.onlyPickedSig.Get() {
							return s.Palette.Accent.Alpha(.16)
						}
						return s.Transparent
					}),
					s.TextColor(func() s.Color {
						if a.onlyPickedSig.Get() {
							return s.Palette.Accent
						}
						_ = a.pickedRevSig.Get()
						if a.pickedCount() > 0 {
							return s.Palette.Text
						}
						return s.Palette.TextMuted
					}),
					s.Hover(s.Background(s.Palette.SurfaceHover)),
				).Label("已选筛选").Tooltip("仅显示已选留用照片 (P 标记)").OnClick(func() {
					if !a.onlyPickedSig.Peek() && a.pickedCount() == 0 {
						a.setStatus("还没有已选照片，按 P 或点「留用」即可标记", false)
						return
					}
					a.setFlagFilter(flagPicked)
				}).Children(func() {
					ui.Icon(iconPick).Style(s.Width(11), s.Height(11))
					ui.Text(func() string {
						_ = a.pickedRevSig.Get()
						return fmt.Sprintf("已选 %d", a.pickedCount())
					}).Style(s.FontSize(11), s.NoWrap(true))
				})

				// 3. Star & reject filter menu (memoized on label state so rapid
				// P / 1-5 culling never tears down and recreates MenuButton).
				type cullMenuHeader struct {
					label string
					tone  uint8 // 0 muted, 1 gold, 2 red, 3 accent
				}
				menuHdr := ui.NewMemo(func() cullMenuHeader {
					minR := a.minRatingSig.Get()
					onlyRej := a.onlyRejectedSig.Get()
					hideRej := a.hideRejectedSig.Get()
					switch {
					case minR > 0:
						return cullMenuHeader{label: fmt.Sprintf("★%d+", minR), tone: 1}
					case onlyRej:
						_ = a.pickedRevSig.Get()
						return cullMenuHeader{label: fmt.Sprintf("✕ 排除 %d", a.rejectedCount()), tone: 2}
					case hideRej:
						return cullMenuHeader{label: "隐藏排除", tone: 3}
					default:
						return cullMenuHeader{label: "★ 筛选", tone: 0}
					}
				})
				ui.Dynamic(func() {
					hdr := menuHdr.Get()
					ui.MenuButton(hdr.label, func(m *ui.Menu) {
						minR := a.minRatingSig.Peek()
						onlyRej := a.onlyRejectedSig.Peek()
						hideRej := a.hideRejectedSig.Peek()
						m.Item("不限星级").Checked(minR == 0 && !onlyRej).OnClick(func() {
							a.setMinRatingFilter(0)
						})
						for stars := 5; stars >= 1; stars-- {
							st := stars
							cnt := a.ratedAtLeastCount(uint8(st))
							itemLabel := fmt.Sprintf("%s (%d)", strings.Repeat("★", st), cnt)
							if st < 5 {
								itemLabel = fmt.Sprintf("%s 及以上 (%d)", strings.Repeat("★", st), cnt)
							}
							m.Item(itemLabel).Checked(minR == st).OnClick(func() {
								a.setMinRatingFilter(st)
							})
						}
						m.Separator()
						m.Item(fmt.Sprintf("仅看已排除 (%d)", a.rejectedCount())).Checked(onlyRej).OnClick(func() {
							if !a.onlyRejectedSig.Peek() && a.rejectedCount() == 0 {
								a.setStatus("还没有已排除照片，按 X 或点「排除」即可标记", false)
								return
							}
							a.setFlagFilter(flagRejected)
						})
						m.Item("隐藏已排除照片").Checked(hideRej).OnClick(a.toggleHideRejected)
						if a.hasAnyCullMarks() {
							m.Separator()
							m.Item("清空全部标记与星级").OnClick(a.clearPicks)
						}
					}).Label("星级筛选").Style(
						s.Height(24),
						s.Padding(segPad),
						s.Radius(5),
						s.Background(s.Transparent),
						s.BorderWidth(0),
						s.FontSize(11),
						s.TextColor(func() s.Color {
							switch hdr.tone {
							case 1:
								return starGoldColor(c)
							case 2:
								return rejectRedColor(c)
							case 3:
								return s.Palette.Accent
							default:
								return s.Palette.TextMuted
							}
						}),
						s.Hover(s.Background(s.Palette.SurfaceHover)),
						s.Pressed(s.Background(s.Palette.SurfacePressed)),
					)
				})
			})

			// 4. Desktop one-gesture multi-file drag-out pill
			if !isAndroid {
				type dragSummaryState struct {
					count int
					label string
				}
				dragSummary := ui.NewMemo(func() dragSummaryState {
					_ = a.pickedRevSig.Get()
					_ = a.photosRevSig.Get()
					_ = a.trackFilter()
					cnt, lbl := a.batchDragSummary()
					return dragSummaryState{count: cnt, label: lbl}
				})
				ui.Show(func() bool {
					return dragSummary.Get().count > 0
				}, func() {
					ui.ButtonBase().Style(
						s.Height(26),
						s.Padding(0, 8),
						s.Radius(6),
						s.Gap(4),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Background(s.Palette.Accent.Alpha(.14)),
						s.BorderWidth(1),
						s.BorderColor(s.Palette.Accent.Alpha(.38)),
						s.TextColor(s.Palette.Accent),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(s.Palette.Accent.Alpha(.22))),
					).Label("拖出已选").Tooltip(func() string {
						return fmt.Sprintf("按住拖出到 Lightroom / Photoshop 等应用（共 %d 张）", dragSummary.Get().count)
					}).DragDataFrom(func() transfer.Data {
						paths, _ := a.batchDragPaths()
						if data, err := transfer.FileData(paths...); err == nil {
							return data
						}
						return transfer.Data{}
					}).Children(func() {
						ui.Icon(iconDragOut).Style(s.Width(12), s.Height(12))
						ui.Text(func() string {
							st := dragSummary.Get()
							if compact.Get() {
								return fmt.Sprintf("拖出 (%d)", st.count)
							}
							return st.label
						}).Style(s.FontSize(11), s.FontWeight(s.Medium), s.NoWrap(true))
					})
				})
			}
		})
	})
}

func (a *app) singleCullControls(compactStage *ui.Memo[bool], touchRow bool) {
	btnH := float32(24)
	starW := float32(22)
	iconSz := float32(12)
	starIconSz := float32(13)
	if touchRow || isAndroid {
		btnH = 34
		starW = 32
		iconSz = 15
		starIconSz = 16
	}
	showLabels := func() bool {
		return !isAndroid && !touchRow && !compactStage.Get()
	}
	ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
		ui.Row().Style(
			s.Background(s.Hex("#17191b")),
			s.BorderWidth(1),
			s.BorderColor(s.Palette.Border),
			s.Radius(7),
			s.Padding(2, 5),
			s.Gap(2),
			s.Align(s.Center),
		).Children(func() {
			// Reject button (X)
			ui.ButtonBase().Style(
				s.Height(btnH),
				s.Padding(0, 7),
				s.Radius(5),
				s.Gap(4),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Background(func() s.Color {
					_ = a.pickedRevSig.Get()
					if a.isRejected(a.selectedPathSig.Get()) {
						return s.Hex("#d97a7a").Alpha(.18)
					}
					return s.Transparent
				}),
				s.TextColor(func() s.Color {
					_ = a.pickedRevSig.Get()
					if a.isRejected(a.selectedPathSig.Get()) {
						return s.Hex("#d97a7a")
					}
					return s.Palette.TextMuted
				}),
				s.Hover(s.Background(s.Palette.SurfaceHover)),
			).Label("排除照片").Tooltip("标记为排除 (X) · Shift+X 自动下一张").OnClick(func() {
				a.toggleRejectCurrentAdvance(false)
			}).Children(func() {
				ui.Icon(iconReject).Style(s.Width(iconSz), s.Height(iconSz))
				ui.Show(showLabels, func() {
					ui.Text("排除").Style(s.FontSize(11), s.NoWrap(true))
				})
			})

			// Pick button (P)
			ui.ButtonBase().Style(
				s.Height(btnH),
				s.Padding(0, 7),
				s.Radius(5),
				s.Gap(4),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Background(func() s.Color {
					_ = a.pickedRevSig.Get()
					if a.isPicked(a.selectedPathSig.Get()) {
						return s.Palette.Accent.Alpha(.18)
					}
					return s.Transparent
				}),
				s.TextColor(func() s.Color {
					_ = a.pickedRevSig.Get()
					if a.isPicked(a.selectedPathSig.Get()) {
						return s.Palette.Accent
					}
					return s.Palette.TextMuted
				}),
				s.Hover(s.Background(s.Palette.SurfaceHover)),
			).Label("留用照片").Tooltip("标记为留用已选 (P) · Shift+P 自动下一张").OnClick(func() {
				a.togglePickCurrentAdvance(false)
			}).Children(func() {
				ui.Icon(iconPick).Style(s.Width(iconSz), s.Height(iconSz))
				ui.Show(showLabels, func() {
					ui.Text("留用").Style(s.FontSize(11), s.NoWrap(true))
				})
			})

			ui.Box().Style(s.Width(1), s.Height(14), s.Background(s.Palette.Border), s.Margin(0, 2))

			// 1-5 Star rating buttons
			for st := uint8(1); st <= 5; st++ {
				star := st
				ui.ButtonBase().Style(
					s.Width(starW),
					s.Height(btnH),
					s.Radius(4),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.TextColor(func() s.Color {
						_ = a.pickedRevSig.Get()
						if a.photoRating(a.selectedPathSig.Get()) >= star {
							return s.Hex("#d7be82")
						}
						return s.Hex("#555c59")
					}),
					s.Hover(s.Background(s.Palette.SurfaceHover)),
				).Label(fmt.Sprintf("%d 星", star)).Tooltip(fmt.Sprintf("评 %d 星 (%d) · 再点或按 0 清除", star, star)).OnClick(func() {
					a.rateCurrentAdvance(star, false)
				}).Children(func() {
					ui.Show(func() bool {
						_ = a.pickedRevSig.Get()
						return a.photoRating(a.selectedPathSig.Get()) >= star
					}, func() {
						ui.Icon(iconStarFilled).Style(s.Width(starIconSz), s.Height(starIconSz))
					}, func() {
						ui.Icon(iconStarOutline).Style(s.Width(starIconSz), s.Height(starIconSz))
					})
				})
			}
		})

		// Auto-advance toggle (A)
		ui.ButtonBase().Style(
			s.Height(btnH+2),
			s.Padding(0, 7),
			s.Radius(5),
			s.Gap(4),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(func() s.Color {
				if a.autoAdvanceSig.Get() {
					return s.Palette.Accent.Alpha(.14)
				}
				return s.Transparent
			}),
			s.BorderWidth(1),
			s.BorderColor(func() s.Color {
				if a.autoAdvanceSig.Get() {
					return s.Palette.Accent.Alpha(.32)
				}
				return s.Transparent
			}),
			s.TextColor(func() s.Color {
				if a.autoAdvanceSig.Get() {
					return s.Palette.Accent
				}
				return s.Palette.TextMuted
			}),
			s.Hover(s.Background(s.Palette.SurfaceHover)),
		).Label("自动下一张").Tooltip("打标或打星后自动跳到下一张 (A)").OnClick(a.toggleAutoAdvance).Children(func() {
			ui.Icon(iconAutoNext).Style(s.Width(iconSz), s.Height(iconSz))
			ui.Show(showLabels, func() {
				ui.Text("自动下一张").Style(s.FontSize(11), s.NoWrap(true))
			})
		})
	})
}

func (a *app) settingsContent() {
	opts := platformCacheBudgetOptionsMB()
	labels := make([]string, len(opts))
	for i, mb := range opts {
		labels[i] = formatCacheBudgetMB(mb)
	}
	cacheIdx := ui.NewSignal(a.cacheBudgetOptionIndex())
	ui.Watch(cacheIdx.Get, func(idx, _ int) {
		if idx >= 0 && idx < len(opts) {
			a.setCacheBudgetMB(opts[idx])
		}
	})
	ui.Watch(a.cacheBudgetMBSig.Get, func(_, _ int) {
		if idx := a.cacheBudgetOptionIndex(); cacheIdx.Peek() != idx {
			cacheIdx.Set(idx)
		}
	})
	themeIdx := ui.NewSignal(a.themeModeSig.Peek())
	ui.Watch(themeIdx.Get, func(idx, _ int) {
		a.setThemeMode(idx)
	})
	ui.Watch(a.themeModeSig.Get, func(v, _ int) {
		if themeIdx.Peek() != v {
			themeIdx.Set(v)
		}
	})

	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
		ui.Text("设置").Style(s.FontSize(16), s.FontWeight(s.Medium), s.Grow(1))
		ui.Button("关闭").OnClick(func() { a.settingsOpenSig.Set(false) })
	})
	ui.Divider()

	cacheHint := "用于常驻单图预览与相邻翻页预加载；调大后可缓存更多高像素 NEF / RAW，并自动扩展前后预加载张数。"
	if isAndroid {
		cacheHint = "用于常驻单图预览与翻页缓存；为保护外置读卡器，移动端保持单并发与前后各 1 张轻量预加载。"
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Text("内存缓存上限").Style(s.FontSize(13), s.FontWeight(s.Medium))
		ui.Text(cacheHint).
			Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.MaxLines(3))
		ui.Segmented(cacheIdx, labels...).FillEqually().Label("内存缓存上限")
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Text(func() string {
				_ = a.cacheStatsRevSig.Get()
				mb := normalizeCacheBudgetMB(a.cacheBudgetMBSig.Get())
				previewUsed := a.cacheBytes[1]
				thumbUsed := a.cacheBytes[0]
				radius := platformPreloadRadiusForBudgetMB(mb)
				return fmt.Sprintf("已用 %s（大图 %s · 缩略图 %s）· 前后预加载各 %d 张",
					formatBytes(previewUsed+thumbUsed), formatBytes(previewUsed), formatBytes(thumbUsed), radius)
			}).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.Grow(1), s.MinWidth(0), s.MaxLines(2))
			ui.Button("清空缓存").OnClick(a.clearImageCache)
		})
	})

	ui.Divider()

	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Text("外观").Style(s.FontSize(13), s.FontWeight(s.Medium))
		ui.Segmented(themeIdx, "深色", "浅色", "跟随系统").FillEqually().Label("外观")
	})

	if a.checkForUpdates != nil {
		ui.Divider()
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Text("软件更新").Style(s.FontSize(13), s.FontWeight(s.Medium), s.Grow(1))
			ui.Button("检查更新…").OnClick(func() {
				a.settingsOpenSig.Set(false)
				a.checkForUpdates()
			})
		})
	}
}

func exposureStat(label, value string) {
	ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(6)).Children(func() {
		size := float32(17)
		if value == "未提供" {
			size = 12
		}
		ui.Text(value).Style(s.FontSize(size), s.FontWeight(s.Medium), s.NoWrap(true), s.MaxLines(1)).Tooltip(value)
		ui.Text(label).Style(s.FontSize(10), s.TextColor(s.Palette.TextMuted))
	})
}

func infoRow(label, value string) {
	ui.Row().Style(s.Gap(10), s.Align(s.Start)).Children(func() {
		ui.Text(label).Style(s.FontSize(11), s.Width(52), s.Shrink(0), s.TextColor(s.Palette.TextMuted))
		ui.Text(valueOrUnknown(value)).Style(s.FontSize(11), s.Grow(1), s.MinWidth(0), s.MaxLines(3)).Tooltip(value)
	})
}

func valueOrUnknown(v string) string {
	if strings.TrimSpace(v) == "" {
		return "未提供"
	}
	return v
}

func formatBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1<<20 {
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	if n < 1<<30 {
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}
