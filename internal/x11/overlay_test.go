package x11

import (
	"image"
	"image/color"
	"testing"
)

func TestScaledSizeAndCropNormalized(t *testing.T) {
	w, h := ScaledSize(1920, 1080, 1024)
	if w != 1024 || h != 576 {
		t.Fatalf("ScaledSize(1920,1080,1024) = (%d,%d), want (1024,576)", w, h)
	}

	src := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			src.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 50, A: 255})
		}
	}

	cropped, err := CropNormalized(src, 0.25, 0.20, 0.75, 0.80)
	if err != nil {
		t.Fatalf("CropNormalized failed: %v", err)
	}
	if cropped.Bounds().Dx() != 100 || cropped.Bounds().Dy() != 60 {
		t.Fatalf("unexpected crop size %v", cropped.Bounds())
	}
	got := cropped.RGBAAt(0, 0)
	if got.R != 50 || got.G != 20 {
		t.Fatalf("unexpected top-left pixel %v, want R=50 G=20", got)
	}

	if _, err := CropNormalized(src, 0.8, 0.1, 0.2, 0.5); err == nil {
		t.Fatalf("expected error for inverted crop bounds")
	}
}

func TestDrawCoordGridDoesNotMutateSource(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i+0] = 20
		src.Pix[i+1] = 20
		src.Pix[i+2] = 20
		src.Pix[i+3] = 255
	}

	out := DrawCoordGrid(src, 0, 0, 1000, 1000, 10)
	// Source must remain untouched.
	if src.RGBAAt(20, 50).R != 20 {
		t.Fatalf("DrawCoordGrid mutated source image")
	}

	// Output must have grid lines drawn.
	changed := 0
	for i := 0; i < len(out.Pix); i += 4 {
		if out.Pix[i] != 20 || out.Pix[i+1] != 20 || out.Pix[i+2] != 20 {
			changed++
		}
	}
	if changed == 0 {
		t.Fatalf("expected grid overlay pixels to be drawn")
	}
}

func TestZoomToMinMaxDim(t *testing.T) {
	small := image.NewRGBA(image.Rect(0, 0, 100, 50))
	zoomed := ZoomToMinMaxDim(small, 768, 3.0)
	// Capped at 3x -> 300x150.
	if zoomed.Bounds().Dx() != 300 || zoomed.Bounds().Dy() != 150 {
		t.Fatalf("expected 300x150 (3x cap), got %v", zoomed.Bounds())
	}

	medium := image.NewRGBA(image.Rect(0, 0, 400, 200))
	zoomed2 := ZoomToMinMaxDim(medium, 600, 3.0)
	// Scaled to targetMaxDim=600 -> 600x300.
	if zoomed2.Bounds().Dx() != 600 || zoomed2.Bounds().Dy() != 300 {
		t.Fatalf("expected 600x300, got %v", zoomed2.Bounds())
	}
}

func TestEncodeImageFormats(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	jb, w, h, err := EncodeImage(img, "jpeg", 100, 80)
	if err != nil || w != 100 || h != 50 || len(jb) < 50 {
		t.Fatalf("EncodeImage jpeg unexpected: w=%d h=%d len=%d err=%v", w, h, len(jb), err)
	}
	pb, w, h, err := EncodeImage(img, "png", 0, 0)
	if err != nil || w != 200 || h != 100 || len(pb) < 50 {
		t.Fatalf("EncodeImage png unexpected: w=%d h=%d len=%d err=%v", w, h, len(pb), err)
	}
	if _, _, _, err := EncodeImage(img, "webp", 0, 0); err == nil {
		t.Fatalf("expected error for unsupported format webp")
	}
}

func TestDrawTargetsDoesNotMutateSource(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 120, 80))
	marks := []OverlayBadge{
		{ID: 1, Kind: "a11y", Box: image.Rect(20, 20, 50, 40)},
		{ID: 2, Kind: "icon", Box: image.Rect(60, 25, 80, 45)},
	}
	out := DrawTargets(src, marks)
	if out == src {
		t.Fatalf("DrawTargets must return a copy")
	}
	if src.RGBAAt(20, 20).R != 0 || src.RGBAAt(20, 20).A != 0 {
		t.Fatalf("source image was mutated")
	}
	if out.RGBAAt(20, 20).A == 0 {
		t.Fatalf("expected mark border drawn on output")
	}
}
