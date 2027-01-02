package main

import (
	"math"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Coordinates are local to the photo canvas. A zero scale follows the
// window; explicit scales and offsets change only the image, never the UI.
type imageViewport struct {
	el                      ui.Element
	path                    string
	width, height           float32
	viewport                ui.Rect
	scale                   float32
	pan                     ui.Point
	pressed, boxing, moved  bool
	touch                   bool
	button, clicks          int
	start, end, originalPan ui.Point
	lastNotifiedPressed     bool
	lastNotifiedBoxing      bool
	lastNotifiedReady       bool
}

func (v *imageViewport) reset() {
	v.scale, v.pan = 0, ui.Point{}
	v.pressed, v.boxing, v.moved, v.touch = false, false, false, false
}

func (v *imageViewport) content() ui.Rect {
	padX, padY := float32(20), float32(16)
	if isAndroid {
		padX, padY = 8, 8
	}
	return ui.Rect{X: padX, Y: padY, W: max(1, v.viewport.W-padX*2), H: max(1, v.viewport.H-padY*2)}
}

func (v *imageViewport) fitScale() float32 {
	r := v.content()
	if v.width <= 0 || v.height <= 0 {
		return 1
	}
	return min(r.W/v.width, r.H/v.height)
}

func (v *imageViewport) currentScale() float32 {
	if v.scale == 0 {
		return v.fitScale()
	}
	return v.scale
}

func (v *imageViewport) isZoomed() bool {
	return v.scale > 0 && v.currentScale() > v.fitScale()*1.02
}

func (v *imageViewport) imageRect() ui.Rect {
	r, sc := v.content(), v.currentScale()
	w, h := v.width*sc, v.height*sc
	return ui.Rect{X: r.X + (r.W-w)/2 + v.pan.X, Y: r.Y + (r.H-h)/2 + v.pan.Y, W: w, H: h}
}

func (v *imageViewport) clampPan() {
	r, sc := v.content(), v.currentScale()
	x, y := max(0, (v.width*sc-r.W)/2), max(0, (v.height*sc-r.H)/2)
	v.pan.X, v.pan.Y = max(-x, min(x, v.pan.X)), max(-y, min(y, v.pan.Y))
}

func (v *imageViewport) zoomAt(factor float32, at ui.Point) {
	if v.width <= 0 || v.height <= 0 || factor <= 0 || math.IsNaN(float64(factor)) {
		return
	}
	old, sc := v.imageRect(), v.currentScale()
	ix, iy := (at.X-old.X)/sc, (at.Y-old.Y)/sc
	v.scale = max(min(.02, v.fitScale()), min(32, sc*factor))
	r := v.content()
	v.pan = ui.Point{X: at.X - r.X - r.W/2 - (ix-v.width/2)*v.scale, Y: at.Y - r.Y - r.H/2 - (iy-v.height/2)*v.scale}
	v.clampPan()
}

func (v *imageViewport) zoomCenter(factor float32) {
	r := v.content()
	v.zoomAt(factor, ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
}

func intersectRects(a, b ui.Rect) ui.Rect {
	x, y := max(a.X, b.X), max(a.Y, b.Y)
	return ui.Rect{X: x, Y: y, W: max(0, min(a.X+a.W, b.X+b.W)-x), H: max(0, min(a.Y+a.H, b.Y+b.H)-y)}
}

func (v *imageViewport) selection() ui.Rect {
	r := ui.Rect{X: min(v.start.X, v.end.X), Y: min(v.start.Y, v.end.Y), W: float32(math.Abs(float64(v.end.X - v.start.X))), H: float32(math.Abs(float64(v.end.Y - v.start.Y)))}
	return intersectRects(intersectRects(r, v.content()), v.imageRect())
}

func (v *imageViewport) fitSelection() {
	r, content, img := v.selection(), v.content(), v.imageRect()
	if r.W < 8 || r.H < 8 {
		return
	}
	sc := v.currentScale()
	ix, iy := (r.X+r.W/2-img.X)/sc, (r.Y+r.H/2-img.Y)/sc
	v.scale = min(32, sc*min(content.W/r.W, content.H/r.H))
	v.pan = ui.Point{X: (v.width/2 - ix) * v.scale, Y: (v.height/2 - iy) * v.scale}
	v.clampPan()
}

func (a *app) notifyViewport() {
	v := &a.viewer
	if v.el.Valid() {
		v.el.Repaint()
	}
	ready := v.width > 0
	// Only wake reactive UI subscribers (cursor, edge nav pass-through, zoom
	// buttons) when interaction/readiness flags actually change; 120 Hz pan and
	// scroll updates repaint the canvas directly with zero UI tree rebuilds.
	if v.pressed != v.lastNotifiedPressed || v.boxing != v.lastNotifiedBoxing || ready != v.lastNotifiedReady {
		v.lastNotifiedPressed = v.pressed
		v.lastNotifiedBoxing = v.boxing
		v.lastNotifiedReady = ready
		a.viewportRevSig.Set(a.viewportRevSig.Peek() + 1)
	}
	if p, ok := a.selectedPhoto(); ok && ready && v.isZoomed() {
		base := imageEdgeBucket(int(max(v.viewport.W, v.viewport.H) * a.effectiveDisplayScale()))
		edge := a.zoomedPreviewEdge(p, min(base, platformMaxPreviewEdge()))
		cur := a.zoomEdgeSig.Peek()
		if cur.path != p.Path || edge > cur.edge {
			a.zoomEdgeSig.Set(zoomEdgeState{path: p.Path, edge: edge})
		}
	} else if !v.isZoomed() && a.zoomEdgeSig.Peek().edge > 0 {
		a.zoomEdgeSig.Set(zoomEdgeState{})
	}
}

func (a *app) syncViewportBounds() {
	if a.viewer.el.Valid() {
		bounds := a.viewer.el.Bounds()
		if bounds.W > 0 && bounds.H > 0 {
			a.viewer.viewport = ui.Rect{W: bounds.W, H: bounds.H}
		}
	}
}

func (a *app) photoPointer(ev ui.PointerEvent) bool {
	a.syncViewportBounds()
	v := &a.viewer
	point := ui.Point{X: ev.X, Y: ev.Y}
	switch ev.Kind {
	case ui.PointerPress:
		box := ev.Mods&ui.Ctrl != 0 && ev.Pointer != ui.PointerTouch
		// macOS may report Control-click as a secondary press.
		if ev.Button != 0 && !(box && ev.Button == 1) {
			return false
		}
		v.pressed, v.boxing, v.moved = true, box, false
		v.touch, v.button, v.clicks = ev.Pointer == ui.PointerTouch, ev.Button, ev.Clicks
		v.start, v.end, v.originalPan = point, point, v.pan
		a.notifyViewport()
		return true
	case ui.PointerMove:
		if !v.pressed {
			return false
		}
		v.end = point
		dx, dy := point.X-v.start.X, point.Y-v.start.Y
		v.moved = v.moved || dx*dx+dy*dy > 16
		if !v.boxing && v.moved && (!v.touch || v.isZoomed()) {
			v.pan = ui.Point{X: v.originalPan.X + dx, Y: v.originalPan.Y + dy}
			v.clampPan()
		}
		a.notifyViewport()
		return true
	case ui.PointerRelease:
		if !v.pressed || ev.Button != v.button {
			return false
		}
		v.end = point
		dx, dy := point.X-v.start.X, point.Y-v.start.Y
		wasTouch := v.touch
		wasBox := v.boxing
		wasMoved := v.moved
		if wasBox && wasMoved {
			v.fitSelection()
		}
		v.pressed, v.boxing, v.touch = false, false, false
		// Touch swipe when not zoomed navigates between photos.
		if wasTouch && wasMoved && !v.isZoomed() && math.Abs(float64(dx)) > 56 && math.Abs(float64(dx)) > math.Abs(float64(dy))*1.4 {
			if dx < 0 {
				a.selectRelative(1)
			} else {
				a.selectRelative(-1)
			}
			a.notifyViewport()
			return true
		}
		clicks := max(ev.Clicks, v.clicks)
		if !wasBox && !wasMoved && clicks == 2 {
			if wasTouch {
				// On touchscreens, double-tap toggles between fit and 2.5x zoom.
				if v.isZoomed() {
					v.reset()
				} else {
					v.zoomAt(2.5, point)
				}
				a.notifyViewport()
				return true
			}
			a.toggleGrid()
			return true
		}
		a.notifyViewport()
		return true
	case ui.PointerCancel:
		if !v.pressed {
			return false
		}
		v.pressed, v.boxing, v.touch = false, false, false
		a.notifyViewport()
		return true
	}
	return false
}

func (a *app) photoScroll(ev ui.ScrollEvent) bool {
	a.syncViewportBounds()
	v := &a.viewer
	if v.pressed {
		return true
	}
	point := ui.Point{X: ev.X, Y: ev.Y}
	if ev.Precise && ev.Mods&ui.Ctrl == 0 {
		v.pan.X -= ev.DX
		v.pan.Y -= ev.DY
		v.clampPan()
	} else {
		v.zoomAt(float32(math.Exp(float64(max(-200, min(200, -ev.DY)))*.004)), point)
	}
	a.notifyViewport()
	return true
}

func (a *app) photoPinch(p ui.Pinch) {
	a.syncViewportBounds()
	v := &a.viewer
	if p.Scale <= 0 {
		return
	}
	// Cancel any in-flight single-finger pan/swipe when a second finger lands.
	v.pressed, v.boxing, v.touch = false, false, false
	v.zoomAt(p.Scale, ui.Point{X: p.X, Y: p.Y})
	a.notifyViewport()
}

func (a *app) updateStageBitmap(bm *ui.Bitmap) {
	v := &a.viewer
	a.currentBitmap = bm
	if bm != nil {
		w, h := bm.Size()
		if v.width > 0 && v.height > 0 && v.scale > 0 && w > 0 && h > 0 {
			v.scale *= v.width / float32(w)
		}
		v.width, v.height = float32(w), float32(h)
	}
	if v.el.Valid() {
		v.el.Repaint()
	}
}

func (a *app) photoCanvas(c *ui.Context) {
	v := &a.viewer
	canvas := ui.Box().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Overflow(s.Clip),
		s.Cursor(func() s.CursorShape {
			_ = a.viewportRevSig.Get()
			switch {
			case v.boxing || c.Modifiers()&ui.Ctrl != 0:
				return s.CursorCrosshair
			case v.pressed:
				return s.CursorGrabbing
			default:
				return s.CursorGrab
			}
		}),
	).Focusable().Ref(&v.el).Label("图片预览").Description("双击返回网格或缩放；滚轮或双指捏合缩放；拖动平移；按住 Ctrl 拖框放大")
	canvas.OnPointer(func(ev ui.PointerEvent) {
		a.photoPointer(ev)
	})
	canvas.OnScroll(a.photoScroll)
	canvas.OnPinch(a.photoPinch)
	if !c.FocusTakesText() && !a.settingsOpenSig.Peek() && !a.folderBrowserOpenSig.Peek() {
		canvas.Focus()
	}
	canvas.Draw(func(p *ui.Painter, r ui.Rect) {
		bm := a.currentBitmap
		if bm == nil {
			return
		}
		// Paint uses this frame's dimensions, including the first layout.
		view := *v
		view.viewport = ui.Rect{W: r.W, H: r.H}
		view.clampPan()
		v.viewport = view.viewport
		imgRect := view.imageRect()
		imgRect.X += r.X
		imgRect.Y += r.Y
		p.Clip(r, 0, func() {
			p.Image(bm, imgRect, ui.Contain)
			if view.boxing && view.pressed {
				box := view.selection()
				box.X += r.X
				box.Y += r.Y
				p.Fill(box, s.Hex("#a9c7ae").Alpha(.16), 0)
				p.Border(box, s.Hex("#c5e6ca"), 1, 0)
			}
		})
	})
}
