package main

import (
	"math"

	"github.com/egoist/mygo/ui"
)

const (
	defaultGridSize float32 = 164
	minGridSize     float32 = 96
	maxGridSize     float32 = 320
	gridSizeStep    float32 = 24
)

func (a *app) resizeThumbnails(size float32) {
	if !math.IsNaN(float64(size)) {
		a.gridSizeSig.Set(max(minGridSize, min(maxGridSize, size)))
	}
}

func (a *app) resetThumbnails() { a.gridSizeSig.Set(defaultGridSize) }

func (a *app) gridScroll(ev ui.ScrollEvent) bool {
	if ev.Mods&ui.Ctrl == 0 || ev.DY == 0 {
		return false
	}
	if !ev.Momentum {
		a.resizeThumbnails(a.gridSizeSig.Peek() * float32(math.Exp(float64(max(-200, min(200, -ev.DY)))*.004)))
	}
	return true
}

func (a *app) gridPinch(p ui.Pinch) {
	if p.Scale > 0 {
		a.resizeThumbnails(a.gridSizeSig.Peek() * p.Scale)
	}
}
