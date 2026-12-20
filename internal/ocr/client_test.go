package ocr

import (
	"context"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func solidImg(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func TestHTTPClientRecognizeAndDiffCache(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ocr" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"elapsed_ms": 35,
			"items": [
				{"text": "立即发布", "score": 0.96, "box": {"x": 100, "y": 200, "width": 80, "height": 30}},
				{"text": "噪声", "score": 0.30, "box": {"x": 10, "y": 10, "width": 20, "height": 10}}
			]
		}`))
	}))
	defer srv.Close()

	cli, err := NewHTTPClient(ClientConfig{
		Endpoint: srv.URL,
		MinScore: 0.65,
	})
	if err != nil {
		t.Fatalf("NewHTTPClient: %v", err)
	}

	frameA := solidImg(200, 100, color.RGBA{20, 20, 20, 255})
	res1, err := cli.Recognize(context.Background(), frameA)
	if err != nil {
		t.Fatalf("Recognize 1: %v", err)
	}
	if res1.Cached || len(res1.Items) != 1 || res1.Items[0].Text != "立即发布" {
		t.Fatalf("unexpected res1: %+v", res1)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 HTTP call, got %d", calls.Load())
	}

	// Same frame with tiny 1px noise -> must hit DiffRatio cache without HTTP call!
	frameA2 := solidImg(200, 100, color.RGBA{20, 20, 20, 255})
	frameA2.SetRGBA(5, 5, color.RGBA{255, 255, 255, 255})
	res2, err := cli.Recognize(context.Background(), frameA2)
	if err != nil {
		t.Fatalf("Recognize 2: %v", err)
	}
	if !res2.Cached || len(res2.Items) != 1 {
		t.Fatalf("expected cache hit on near-identical frame, got %+v", res2)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected cache hit to avoid HTTP call, got %d calls", calls.Load())
	}

	// Substantially changed frame -> must invalidate cache and re-query sidecar.
	frameB := solidImg(200, 100, color.RGBA{200, 200, 200, 255})
	res3, err := cli.Recognize(context.Background(), frameB)
	if err != nil {
		t.Fatalf("Recognize 3: %v", err)
	}
	if res3.Cached || calls.Load() != 2 {
		t.Fatalf("expected cache miss on changed frame, cached=%v calls=%d", res3.Cached, calls.Load())
	}
}
