package x11

import (
	"image"
	"image/color"
	"testing"
)

func TestDetectVisualControlsFindsSwitchAndCopyIcon(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 320, 200))
	bg := color.RGBA{248, 249, 250, 255}
	for y := 0; y < 200; y++ {
		for x := 0; x < 320; x++ {
			img.SetRGBA(x, y, bg)
		}
	}

	// Draw a blue toggle switch (44x22) at (180, 60).
	swColor := color.RGBA{22, 119, 255, 255}
	knobColor := color.RGBA{255, 255, 255, 255}
	for y := 60; y < 82; y++ {
		for x := 180; x < 224; x++ {
			img.SetRGBA(x, y, swColor)
		}
	}
	for y := 63; y < 79; y++ {
		for x := 204; x < 220; x++ {
			img.SetRGBA(x, y, knobColor)
		}
	}

	// Draw a 16x16 copy icon (two overlapping rectangles) at (120, 120).
	iconCol := color.RGBA{50, 50, 50, 255}
	for x := 120; x <= 130; x++ {
		img.SetRGBA(x, 120, iconCol)
		img.SetRGBA(x, 130, iconCol)
	}
	for y := 120; y <= 130; y++ {
		img.SetRGBA(120, y, iconCol)
		img.SetRGBA(130, y, iconCol)
	}
	for x := 125; x <= 135; x++ {
		img.SetRGBA(x, 125, iconCol)
		img.SetRGBA(x, 135, iconCol)
	}
	for y := 125; y <= 135; y++ {
		img.SetRGBA(125, y, iconCol)
		img.SetRGBA(135, y, iconCol)
	}

	// Draw an excluded text block at (20, 60, 110, 80) that should be skipped.
	for y := 64; y < 76; y++ {
		for x := 24; x < 100; x += 2 {
			img.SetRGBA(x, y, iconCol)
		}
	}

	exclude := []image.Rectangle{image.Rect(20, 60, 110, 80)}
	ctrls := DetectVisualControls(img, exclude, 15)
	if len(ctrls) < 2 {
		t.Fatalf("expected at least 2 controls (switch + copy icon), got %d: %+v", len(ctrls), ctrls)
	}

	foundSwitch := false
	foundCopy := false
	for _, c := range ctrls {
		cx := (c.Box.Min.X + c.Box.Max.X) / 2
		cy := (c.Box.Min.Y + c.Box.Max.Y) / 2
		if absDiff(cx, 202) <= 6 && absDiff(cy, 71) <= 6 {
			foundSwitch = true
		}
		if absDiff(cx, 127) <= 6 && absDiff(cy, 127) <= 6 {
			foundCopy = true
		}
		if cx >= 20 && cx <= 110 && cy >= 60 && cy <= 80 {
			t.Fatalf("excluded region should not be detected: %+v", c)
		}
	}
	if !foundSwitch || !foundCopy {
		t.Fatalf("missing expected detections: switch=%v copy=%v ctrls=%+v", foundSwitch, foundCopy, ctrls)
	}
}

func TestDrawMarksDoesNotMutateSource(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 120, 80))
	marks := []OverlayMark{
		{ID: 1, Kind: "a11y", Box: image.Rect(20, 20, 50, 40)},
		{ID: 2, Kind: "icon", Box: image.Rect(60, 25, 80, 45)},
	}
	out := DrawMarks(src, marks)
	if out == src {
		t.Fatalf("DrawMarks must return a copy")
	}
	if src.RGBAAt(20, 20).R != 0 || src.RGBAAt(20, 20).A != 0 {
		t.Fatalf("source image was mutated")
	}
	if out.RGBAAt(20, 20).A == 0 {
		t.Fatalf("expected mark border drawn on output")
	}
}
