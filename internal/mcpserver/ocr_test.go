package mcpserver

import (
	"context"
	"image"
	"image/color"
	"sync"
	"testing"
	"time"

	"computer-use/internal/ocr"
	"computer-use/internal/x11"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fakeOCR struct {
	mu    sync.Mutex
	fn    func(img *image.RGBA) ocr.Result
	calls int
}

func (f *fakeOCR) Recognize(ctx context.Context, img *image.RGBA) (ocr.Result, error) {
	f.mu.Lock()
	f.calls++
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(img), nil
	}
	return ocr.Result{}, nil
}

func TestMCPServerOCRStateAndSemanticSequence(t *testing.T) {
	// Monitor 1000x1000, active window occupies [100..900, 100..900] (size 800x800).
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", X: 0, Y: 0, Width: 1000, Height: 1000, Primary: true},
		frame:   solidRGBA(1000, 1000, color.RGBA{20, 20, 20, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "Creator", WMClass: "chromium", Bounds: &x11.WindowBounds{X: 100, Y: 100, Width: 800, Height: 800}},
		cursorX: 500,
		cursorY: 500,
	}

	published := false
	var mu sync.Mutex
	fi := &fakeInput{}
	fi.onAction = func() {
		mu.Lock()
		if len(fi.clicks) >= 2 {
			published = true
			desk.mu.Lock()
			desk.frame = solidRGBA(1000, 1000, color.RGBA{180, 180, 180, 255})
			desk.mu.Unlock()
		}
		mu.Unlock()
	}

	mockOCR := &fakeOCR{
		fn: func(img *image.RGBA) ocr.Result {
			// Because scope defaults to "window", img should be cropped to 800x800.
			mu.Lock()
			isPub := published
			mu.Unlock()
			items := []ocr.Item{
				// Window-local (100, 100) -> screen (200, 200) -> grid_1000 (200, 200)
				{Text: "标题", Score: 0.96, Box: ocr.Box{X: 80, Y: 90, Width: 40, Height: 20}},
				// Window-local (500, 700) -> screen (600, 800) -> grid_1000 (600, 800)
				{Text: "立即发布", Score: 0.98, Box: ocr.Box{X: 460, Y: 685, Width: 80, Height: 30}},
			}
			if isPub {
				items = append(items, ocr.Item{Text: "发布成功", Score: 0.99, Box: ocr.Box{X: 350, Y: 385, Width: 100, Height: 30}})
			}
			return ocr.Result{Items: items}
		},
	}

	srv, err := New(DefaultConfig(), Dependencies{
		Env:     desk,
		Backend: fi,
		Text:    fi,
		OCR:     mockOCR,
		Waiter:  fastMCPWaiter(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()

	ctx := context.Background()

	// 1. desktop_state with include_ocr=true returns window-scoped OCR items mapped to grid_1000.
	stateRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_state",
		Arguments: map[string]any{
			"include_screenshot": false,
			"include_ocr":        true,
		},
	})
	if err != nil {
		t.Fatalf("desktop_state include_ocr: %v", err)
	}
	sp := decodeTextPayload(t, stateRes)
	if sp["ocr_scope"] != "window" {
		t.Fatalf("expected ocr_scope=window, got %v", sp["ocr_scope"])
	}
	ocrList := sp["ocr"].([]any)
	if len(ocrList) != 2 {
		t.Fatalf("expected 2 ocr items, got %d", len(ocrList))
	}
	first := ocrList[0].(map[string]any)
	center := first["center"].(map[string]any)
	if center["x"].(float64) != 200 || center["y"].(float64) != 200 {
		t.Fatalf("expected window-offset center (200,200), got %v", center)
	}

	// 2. One desktop_sequence chains [click_text+offset, type, click_text(bottom), wait_for_text].
	seqRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_sequence",
		Arguments: map[string]any{
			"step_delay_ms":      1,
			"include_screenshot": false,
			"steps": []map[string]any{
				{"type": "click_text", "text": "标题", "offset_x": 100}, // (200+100, 200) -> (300, 200)
				{"type": "type", "text": "测试图文标题"},
				{"type": "click_text", "text": "立即发布", "region": "bottom"}, // (600, 800)
				{"type": "wait_for_text", "text": "发布成功", "timeout_ms": 2000},
			},
		},
	})
	if err != nil {
		t.Fatalf("desktop_sequence semantic flow: %v", err)
	}
	seqPayload := decodeTextPayload(t, seqRes)
	if seqPayload["status"] != "ok" || seqPayload["outcome"] != "matched" || seqPayload["completed_steps"].(float64) != 4 {
		t.Fatalf("unexpected semantic sequence result: %v", seqPayload)
	}
	if len(fi.clicks) != 2 {
		t.Fatalf("expected 2 clicks, got %v", fi.clicks)
	}
	if fi.clicks[0][0] < 298 || fi.clicks[0][0] > 302 || fi.clicks[0][1] < 198 || fi.clicks[0][1] > 202 {
		t.Fatalf("expected first click with offset_x near (300,200), got %v", fi.clicks[0])
	}
	if fi.clicks[1][0] < 598 || fi.clicks[1][0] > 602 || fi.clicks[1][1] < 798 || fi.clicks[1][1] > 802 {
		t.Fatalf("expected second click near (600,800), got %v", fi.clicks[1])
	}
}

func TestMCPServerClickTextSafetyAndAmbiguity(t *testing.T) {
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", Width: 1000, Height: 1000, Primary: true},
		frame:   solidRGBA(1000, 1000, color.RGBA{20, 20, 20, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "App"},
		cursorX: 500,
		cursorY: 500,
	}
	fi := &fakeInput{}
	mockOCR := &fakeOCR{
		fn: func(img *image.RGBA) ocr.Result {
			return ocr.Result{
				Items: []ocr.Item{
					// Top danger zone (y=10 <= 32)
					{Text: "关机", Score: 0.99, Box: ocr.Box{X: 900, Y: 5, Width: 50, Height: 14}},
					// Ambiguous duplicates
					{Text: "确定", Score: 0.95, Box: ocr.Box{X: 200, Y: 300, Width: 50, Height: 24}},
					{Text: "确定", Score: 0.96, Box: ocr.Box{X: 600, Y: 700, Width: 50, Height: 24}},
				},
			}
		},
	}

	srv, err := New(DefaultConfig(), Dependencies{
		Env:     desk,
		Backend: fi,
		Text:    fi,
		OCR:     mockOCR,
		Waiter:  fastMCPWaiter(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()

	ctx := context.Background()

	// 1. OCR target inside top danger zone MUST trigger SafetyGate needs_confirmation!
	dzRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":               "click_text",
			"text":               "关机",
			"include_screenshot": false,
		},
	})
	if err != nil {
		t.Fatalf("click_text danger zone: %v", err)
	}
	if decodeTextPayload(t, dzRes)["status"] != "needs_confirmation" {
		t.Fatalf("expected needs_confirmation for danger-zone OCR target, got %v", decodeTextPayload(t, dzRes))
	}
	if len(fi.clicks) != 0 {
		t.Fatalf("danger-zone OCR click must not execute without confirmation")
	}

	// 2. Ambiguous OCR match returns status=ambiguous with candidate list and never clicks.
	ambRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":               "click_text",
			"text":               "确定",
			"include_screenshot": false,
		},
	})
	if err != nil {
		t.Fatalf("click_text ambiguous: %v", err)
	}
	ap := decodeTextPayload(t, ambRes)
	if ap["status"] != "ambiguous" {
		t.Fatalf("expected status=ambiguous, got %v", ap)
	}
	ocrInfo := ap["ocr"].(map[string]any)
	if len(ocrInfo["candidates"].([]any)) != 2 {
		t.Fatalf("expected 2 ambiguity candidates, got %v", ocrInfo)
	}
	if len(fi.clicks) != 0 {
		t.Fatalf("ambiguous OCR match must not click")
	}

	// 3. wait_for_text times out gracefully as status=not_found.
	wtRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":               "wait_for_text",
			"text":               "永远不会出现",
			"timeout_ms":         int(120 * time.Millisecond / time.Millisecond),
			"include_screenshot": false,
		},
	})
	if err != nil {
		t.Fatalf("wait_for_text timeout: %v", err)
	}
	wp := decodeTextPayload(t, wtRes)
	if wp["status"] != "not_found" || wp["outcome"] != "timeout" {
		t.Fatalf("expected not_found/timeout, got %v", wp)
	}
}
