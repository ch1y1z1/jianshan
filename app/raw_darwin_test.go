//go:build darwin

package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/image/tiff"
)

func TestDarwinImageIORawPreviewInProcess(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.tif")
	src := image.NewRGBA(image.Rect(0, 0, 120, 80))
	for y := 0; y < 80; y++ {
		for x := 0; x < 120; x++ {
			src.SetRGBA(x, y, color.RGBA{R: uint8(x * 2), G: uint8(y * 3), B: 96, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := tiff.Encode(&buf, src, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := imageIORawPreview(context.Background(), path, 4096)
	if err != nil {
		t.Fatalf("imageIORawPreview failed: %v", err)
	}
	w, h, ok := jpegDimensions(out)
	if !ok || w != 120 || h != 80 {
		t.Fatalf("imageIORawPreview output dims = (%d,%d,ok=%v), want (120,80,true)", w, h, ok)
	}
}
