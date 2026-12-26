package mcpserver

import (
	"context"
	"image"
	"image/color"
	"testing"

	"computer-use/internal/ocr"
	"computer-use/internal/x11"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newWindowScopeServer(t *testing.T, ocrItems []ocr.Item) (*Server, *fakeDesktop, *fakeInput, func()) {
	t.Helper()
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", X: 0, Y: 0, Width: 1000, Height: 1000, Primary: true},
		frame:   solidRGBA(1000, 1000, color.RGBA{30, 30, 30, 255}),
		win:     x11.WindowInfo{ID: 5, Title: "Music", WMClass: "music", Bounds: &x11.WindowBounds{X: 100, Y: 100, Width: 800, Height: 800}},
		cursorX: 500,
		cursorY: 500,
	}
	fi := &fakeInput{}
	deps := Dependencies{
		Env:     desk,
		Backend: fi,
		Text:    fi,
		Waiter:  fastMCPWaiter(),
	}
	if ocrItems != nil {
		deps.OCR = &fakeOCR{fn: func(*image.RGBA) ocr.Result { return ocr.Result{Items: ocrItems} }}
	}
	srv, err := New(DefaultConfig(), deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cleanup := func() { _ = srv.Close() }
	t.Cleanup(cleanup)
	return srv, desk, fi, cleanup
}

func TestDesktopStateWindowScopeAndOCRLimit(t *testing.T) {
	items := []ocr.Item{
		{Text: "一", Score: 0.99, Box: ocr.Box{X: 10, Y: 10, Width: 40, Height: 20}},
		{Text: "二", Score: 0.99, Box: ocr.Box{X: 10, Y: 40, Width: 40, Height: 20}},
		{Text: "三", Score: 0.99, Box: ocr.Box{X: 10, Y: 70, Width: 40, Height: 20}},
		{Text: "四", Score: 0.99, Box: ocr.Box{X: 10, Y: 100, Width: 40, Height: 20}},
		{Text: "五", Score: 0.99, Box: ocr.Box{X: 10, Y: 130, Width: 40, Height: 20}},
	}
	srv, _, _, _ := newWindowScopeServer(t, items)

	// window_only auto-crops screenshot/marks/OCR to active window bounds.
	p := callTool(t, srv, "desktop_state", map[string]any{
		"window_only":   true,
		"include_ocr":   true,
		"ocr_max_items": 2,
		"include_marks": false,
	})
	if p["status"] != nil {
		t.Fatalf("unexpected status: %v", p)
	}
	shot := p["screenshot"].(map[string]any)
	vb := shot["view_bounds"].(map[string]any)
	if vb["x_min"].(float64) != 100 || vb["y_min"].(float64) != 100 ||
		vb["x_max"].(float64) != 900 || vb["y_max"].(float64) != 900 {
		t.Fatalf("unexpected window view_bounds: %v", vb)
	}
	ocrList := p["ocr"].([]any)
	if len(ocrList) != 2 || p["ocr_total"].(float64) != 5 || p["ocr_truncated"] != true {
		t.Fatalf("expected truncated OCR (2/5), got len=%d total=%v truncated=%v", len(ocrList), p["ocr_total"], p["ocr_truncated"])
	}

	// scope=window alias works; conflict with crop_* is rejected.
	p = callTool(t, srv, "desktop_state", map[string]any{
		"scope": "window", "include_ocr": false, "include_marks": false,
	})
	if p["screenshot"].(map[string]any)["view_bounds"].(map[string]any)["x_min"].(float64) != 100 {
		t.Fatalf("scope=window did not crop to window: %v", p["screenshot"])
	}
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "desktop_state",
		Arguments: map[string]any{
			"window_only": true, "crop_x": 0, "crop_y": 0, "crop_w": 100, "crop_h": 100,
		},
	})
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected conflict error combining window_only and crop_*")
	}
}

func TestActionPostScreenshotWindowScopeAndOCR(t *testing.T) {
	items := []ocr.Item{
		{Text: "播放", Score: 0.99, Box: ocr.Box{X: 10, Y: 10, Width: 40, Height: 20}},
		{Text: "00:05", Score: 0.99, Box: ocr.Box{X: 10, Y: 40, Width: 40, Height: 20}},
		{Text: "02:28", Score: 0.99, Box: ocr.Box{X: 10, Y: 70, Width: 40, Height: 20}},
	}
	srv, _, _, _ := newWindowScopeServer(t, items)
	p := callTool(t, srv, "desktop_action", map[string]any{
		"type":             "wait",
		"duration_ms":      1,
		"screenshot_scope": "window",
		"include_ocr":      true,
		"ocr_max_items":    2,
	})
	if p["status"] != statusOK {
		t.Fatalf("wait status=%v reason=%v", p["status"], p["reason"])
	}
	vb := p["screenshot"].(map[string]any)["view_bounds"].(map[string]any)
	if vb["x_min"].(float64) != 100 || vb["x_max"].(float64) != 900 {
		t.Fatalf("post-action screenshot not window-cropped: %v", vb)
	}
	if len(p["post_ocr"].([]any)) != 2 || p["post_ocr_total"].(float64) != 3 || p["post_ocr_truncated"] != true {
		t.Fatalf("unexpected post_ocr: %v", p)
	}

	// Explicit crop_* on the post-action screenshot.
	p = callTool(t, srv, "desktop_action", map[string]any{
		"type": "wait", "duration_ms": 1,
		"crop_x": 0, "crop_y": 0, "crop_w": 500, "crop_h": 500,
	})
	vb = p["screenshot"].(map[string]any)["view_bounds"].(map[string]any)
	if vb["x_min"].(float64) != 0 || vb["x_max"].(float64) != 500 || vb["y_max"].(float64) != 500 {
		t.Fatalf("explicit post-action crop not applied: %v", vb)
	}

	// Sequence also supports screenshot_scope/include_ocr.
	p = callTool(t, srv, "desktop_sequence", map[string]any{
		"steps":            []any{map[string]any{"type": "wait", "duration_ms": 1}},
		"screenshot_scope": "window",
		"include_ocr":      true,
		"ocr_max_items":    1,
	})
	if p["status"] != statusOK {
		t.Fatalf("sequence status=%v reason=%v", p["status"], p["reason"])
	}
	vb = p["screenshot"].(map[string]any)["view_bounds"].(map[string]any)
	if vb["x_min"].(float64) != 100 {
		t.Fatalf("sequence screenshot not window-cropped: %v", vb)
	}
	if len(p["post_ocr"].([]any)) != 1 || p["post_ocr_total"].(float64) != 3 {
		t.Fatalf("unexpected sequence post_ocr: %v", p)
	}
}
