package imageutil

import (
	"image"
	"image/color"
	"testing"
)

func TestDownscale(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 1000, 500))
	for y := 0; y < 500; y++ {
		for x := 0; x < 1000; x++ {
			src.SetRGBA(x, y, color.RGBA{255, 0, 0, 255})
		}
	}
	thumb := Downscale(src, 640)
	if thumb.Bounds().Dx() != 640 || thumb.Bounds().Dy() != 320 {
		t.Fatalf("unexpected thumb size %v", thumb.Bounds())
	}
	// Mutating the source must not affect the stored thumbnail.
	for y := 0; y < 500; y++ {
		for x := 0; x < 1000; x++ {
			src.SetRGBA(x, y, color.RGBA{0, 255, 0, 255})
		}
	}
	if r, g, _, _ := thumb.At(10, 10).RGBA(); r>>8 < 200 || g>>8 > 50 {
		t.Fatalf("thumbnail aliased source frame: r=%d g=%d", r>>8, g>>8)
	}

	small := image.NewRGBA(image.Rect(0, 0, 100, 50))
	copied := Downscale(small, 640)
	if copied == small {
		t.Fatal("Downscale must copy even when no resize is needed")
	}
}
