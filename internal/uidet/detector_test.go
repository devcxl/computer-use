package uidet

import (
	"image"
	"testing"
)

func TestDecodeYOLOChannelsFirstAndNMS(t *testing.T) {
	// Simulate [1, 5, 3] YOLOv8 output on a 1280x720 image letterboxed to 640x640
	// scale = 0.5, newW = 640, newH = 360, padX = 0, padY = 140.
	// Box 0: center (320, 320), size (40, 20), score 0.9 -> orig center (640, 360), size (80, 40)
	// Box 1: heavily overlapping duplicate of Box 0 with lower score 0.7 -> suppressed by NMS
	// Box 2: low confidence 0.1 -> filtered out
	out := []float32{
		// cx
		320, 322, 100,
		// cy
		320, 321, 200,
		// w
		40, 40, 30,
		// h
		20, 20, 30,
		// conf
		0.90, 0.70, 0.10,
	}
	dets, err := decodeYOLO(out, []int64{1, 5, 3}, 640, 1280, 720, 0.5, 0, 140, 0.25, 0.45, 50)
	if err != nil {
		t.Fatalf("decodeYOLO: %v", err)
	}
	if len(dets) != 1 {
		t.Fatalf("expected 1 detection after NMS/threshold, got %d: %+v", len(dets), dets)
	}
	want := image.Rect(600, 340, 680, 380)
	if dets[0].Box != want {
		t.Fatalf("got box %v, want %v", dets[0].Box, want)
	}
}

func TestDecodeYOLORejectsBadShape(t *testing.T) {
	if _, err := decodeYOLO(make([]float32, 12), []int64{2, 3, 2}, 640, 1280, 720, 0.5, 0, 140, 0.25, 0.45, 50); err == nil {
		t.Fatal("expected batch != 1 error")
	}
	if _, err := decodeYOLO(make([]float32, 4), []int64{1, 2, 2, 1}, 640, 1280, 720, 0.5, 0, 140, 0.25, 0.45, 50); err == nil {
		t.Fatal("expected rank error")
	}
	if _, err := decodeYOLO(make([]float32, 4), []int64{1, 5, 10}, 640, 1280, 720, 0.5, 0, 140, 0.25, 0.45, 50); err == nil {
		t.Fatal("expected truncated output error")
	}
}

func TestPrepareLetterboxDimensions(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	data, scale, padX, padY := prepareLetterbox(img, 640)
	if len(data) != 3*640*640 {
		t.Fatalf("unexpected tensor len %d", len(data))
	}
	if scale != 0.5 || padX != 0 || padY != 140 {
		t.Fatalf("got scale=%v pad=(%d,%d), want 0.5 (0,140)", scale, padX, padY)
	}
}
