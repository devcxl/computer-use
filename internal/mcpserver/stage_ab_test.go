package mcpserver

import (
	"computer-use/internal/imageutil"
	"context"
	"image"
	"image/color"
	"sync"
	"testing"
	"time"

	"computer-use/internal/agent"
	"computer-use/internal/ocr"
	"computer-use/internal/uidet"
	"computer-use/internal/x11"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fakeUIDet struct {
	mu   sync.Mutex
	dets []uidet.Detection
}

func (f *fakeUIDet) Detect(ctx context.Context, img *image.RGBA) (uidet.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]uidet.Detection, len(f.dets))
	copy(cp, f.dets)
	return uidet.Result{Detections: cp}, nil
}

func TestClickNearWithUIDetectorAndHighRiskSafetyConfirm(t *testing.T) {
	frame := solidRGBA(1000, 1000, color.RGBA{248, 249, 250, 255})
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", X: 0, Y: 0, Width: 1000, Height: 1000, Primary: true},
		frame:   frame,
		win:     x11.WindowInfo{ID: 1, Title: "API Keys", WMClass: "chrome", Bounds: &x11.WindowBounds{X: 0, Y: 0, Width: 1000, Height: 1000}},
		cursorX: 500,
		cursorY: 500,
	}
	fi := &fakeInput{}
	fi.onAction = func() {
		desk.mu.Lock()
		desk.frame = solidRGBA(1000, 1000, color.RGBA{220, 235, 250, 255})
		desk.mu.Unlock()
	}

	mockOCR := &fakeOCR{
		fn: func(img *image.RGBA) ocr.Result {
			return ocr.Result{
				Items: []ocr.Item{
					// Anchor "无限配额" at (200..280, 488..512)
					{Text: "无限配额", Score: 0.99, Box: ocr.Box{X: 200, Y: 488, Width: 80, Height: 24}},
					{Text: "彻底删除", Score: 0.99, Box: ocr.Box{X: 400, Y: 700, Width: 80, Height: 28}},
				},
			}
		},
	}

	// Directional strip right of "无限配额" starts at x = 282, y = 459 (488 - max(24, 28) = 460).
	// Return two detections in strip-local coordinates:
	//   - nearest switch at strip-local x=[40..84], y=[28..50] -> center screen (282+62=344, 460+39=499)
	//   - farther icon at strip-local x=[160..180], y=[28..48]
	mockUIDet := &fakeUIDet{
		dets: []uidet.Detection{
			{Box: image.Rect(160, 28, 180, 48), Score: 0.90, Kind: "icon"},
			{Box: image.Rect(40, 28, 84, 50), Score: 0.95, Kind: "control"},
		},
	}

	srv, err := New(DefaultConfig(), Dependencies{
		Env:     desk,
		Backend: fi,
		Text:    fi,
		OCR:     mockOCR,
		UIDet:   mockUIDet,
		Waiter:  fastMCPWaiter(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()
	ctx := context.Background()

	// 1. click_near finds the nearest control to the right of "无限配额" without any zoom!
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":               "click_near",
			"anchor":             "无限配额",
			"direction":          "right",
			"kind":               "control",
			"include_screenshot": false,
		},
	})
	if err != nil {
		t.Fatalf("click_near: %v", err)
	}
	p := decodeTextPayload(t, res)
	if p["status"] != "ok" {
		t.Fatalf("expected click_near status=ok, got %v", p)
	}
	if len(fi.clicks) != 1 {
		t.Fatalf("expected 1 click, got %d", len(fi.clicks))
	}
	// Strip starts at x=282, y=460; control center is (282+62, 460+39) = (344, 499)
	if imageutil.AbsInt(fi.clicks[0][0]-344) > 3 || imageutil.AbsInt(fi.clicks[0][1]-499) > 3 {
		t.Fatalf("click_near missed switch center ~(344,499): got (%d,%d)", fi.clicks[0][0], fi.clicks[0][1])
	}

	// 2. Destructive semantic keyword "彻底删除" must require human confirmation.
	resDel, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":               "click_text",
			"text":               "彻底删除",
			"include_screenshot": false,
		},
	})
	if err != nil {
		t.Fatalf("click_text high-risk: %v", err)
	}
	pDel := decodeTextPayload(t, resDel)
	if pDel["status"] != "needs_confirmation" {
		t.Fatalf("expected needs_confirmation for 彻底删除, got %v", pDel)
	}
	if len(fi.clicks) != 1 {
		t.Fatalf("high-risk click should not have executed")
	}
}

func TestStaleTargetDetectionIgnoresUnrelatedClockAndCatchesPopup(t *testing.T) {
	frame := solidRGBA(1000, 1000, color.RGBA{245, 245, 245, 255})
	// Draw a clear icon button at (500..524, 500..524).
	for y := 500; y < 524; y++ {
		for x := 500; x < 524; x++ {
			frame.SetRGBA(x, y, color.RGBA{20, 120, 240, 255})
		}
	}

	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", X: 0, Y: 0, Width: 1000, Height: 1000, Primary: true},
		frame:   frame,
		win:     x11.WindowInfo{ID: 42, Title: "Settings", WMClass: "app", Bounds: &x11.WindowBounds{X: 0, Y: 0, Width: 1000, Height: 1000}},
		cursorX: 100,
		cursorY: 100,
	}
	fi := &fakeInput{}

	mockUIDet := &fakeUIDet{
		dets: []uidet.Detection{
			// Inside zoom(512, 512, r=100) -> crop is [412..612, 412..612]; icon is at crop-local (88..112, 88..112).
			{Box: image.Rect(88, 88, 112, 112), Score: 0.92, Kind: "icon"},
		},
	}

	srv, err := New(DefaultConfig(), Dependencies{
		Env:     desk,
		Backend: fi,
		Text:    fi,
		UIDet:   mockUIDet,
		Waiter:  fastMCPWaiter(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()
	ctx := context.Background()

	// Zoom to capture mark_id=1 with local patch fingerprint.
	stRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_state",
		Arguments: map[string]any{
			"zoom_x":      512,
			"zoom_y":      512,
			"zoom_radius": 100,
		},
	})
	if err != nil {
		t.Fatalf("desktop_state zoom: %v", err)
	}
	sp := decodeTextPayload(t, stRes)
	marks := sp["marks"].([]any)
	if len(marks) == 0 {
		t.Fatalf("expected marks on zoom")
	}
	markID := marks[0].(map[string]any)["id"].(float64)

	// Mutate top-right clock region (far away from 512,512) -> must NOT trigger stale_target!
	clockFrame := solidRGBA(1000, 1000, color.RGBA{245, 245, 245, 255})
	for y := 500; y < 524; y++ {
		for x := 500; x < 524; x++ {
			clockFrame.SetRGBA(x, y, color.RGBA{20, 120, 240, 255})
		}
	}
	for y := 0; y < 30; y++ {
		for x := 900; x < 1000; x++ {
			clockFrame.SetRGBA(x, y, color.RGBA{0, 0, 0, 255})
		}
	}
	desk.mu.Lock()
	desk.frame = clockFrame
	desk.mu.Unlock()

	okRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":               "click",
			"mark_id":            markID,
			"include_screenshot": false,
		},
	})
	if err != nil {
		t.Fatalf("click with clock change: %v", err)
	}
	okP := decodeTextPayload(t, okRes)
	if okP["status"] != "ok" {
		t.Fatalf("unrelated clock change must not trigger stale_target, got %v", okP)
	}

	// Re-zoom to re-cache mark_id=1, then cover (500..524, 500..524) with a popup -> MUST return stale_target!
	_, _ = cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_state",
		Arguments: map[string]any{
			"zoom_x":      512,
			"zoom_y":      512,
			"zoom_radius": 100,
		},
	})
	popupFrame := solidRGBA(1000, 1000, color.RGBA{30, 30, 30, 255})
	desk.mu.Lock()
	desk.frame = popupFrame
	desk.mu.Unlock()

	staleRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":               "click",
			"mark_id":            markID,
			"include_screenshot": false,
		},
	})
	if err != nil {
		t.Fatalf("stale click: %v", err)
	}
	staleP := decodeTextPayload(t, staleRes)
	if staleP["status"] != "stale_target" {
		t.Fatalf("expected status=stale_target when target covered by popup, got %v", staleP)
	}
	if len(fi.clicks) != 1 {
		t.Fatalf("stale mark click must NOT execute (still 1 click, got %d)", len(fi.clicks))
	}
}

func TestUserTakeoverAndExpectChangeAndWaitForChange(t *testing.T) {
	frame := solidRGBA(400, 400, color.RGBA{240, 240, 240, 255})
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", X: 0, Y: 0, Width: 400, Height: 400, Primary: true},
		frame:   frame,
		win:     x11.WindowInfo{ID: 1, Title: "App", WMClass: "app", Bounds: &x11.WindowBounds{X: 0, Y: 0, Width: 400, Height: 400}},
		cursorX: 100,
		cursorY: 100,
	}
	fi := &fakeInput{}
	fi.onAction = func() {
		// Simulate the human physically grabbing the mouse during the inter-step delay after step 0.
		go func() {
			time.Sleep(15 * time.Millisecond)
			desk.mu.Lock()
			desk.cursorX = 350
			desk.cursorY = 350
			desk.mu.Unlock()
		}()
	}

	srv, err := New(DefaultConfig(), Dependencies{
		Env:     desk,
		Backend: fi,
		Text:    fi,
		Waiter:  fastMCPWaiter(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()
	ctx := context.Background()

	// 1. User moves pointer mid-sequence -> must yield softly as user_takeover WITHOUT latching permanent halt!
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_sequence",
		Arguments: map[string]any{
			"step_delay_ms":      40,
			"include_screenshot": false,
			"steps": []map[string]any{
				{"type": "click", "x": 500, "y": 500},
				{"type": "type", "text": "should-not-run"},
			},
		},
	})
	if err != nil {
		t.Fatalf("sequence user_takeover: %v", err)
	}
	p := decodeTextPayload(t, res)
	if p["status"] != "user_takeover" {
		t.Fatalf("expected status=user_takeover, got %v", p)
	}
	if len(fi.typed) != 0 {
		t.Fatalf("step 1 should have been aborted on user_takeover, got typed=%v", fi.typed)
	}
	if halted, _ := srv.IsHalted(); halted {
		t.Fatalf("user_takeover must be a soft yield, not permanent emergency halt")
	}

	// 2. expect_change=true on an ineffective click aborts step 1 cleanly.
	fi.onAction = nil
	desk.mu.Lock()
	desk.cursorX = 200
	desk.cursorY = 200
	desk.mu.Unlock()

	res2, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_sequence",
		Arguments: map[string]any{
			"step_delay_ms":      1,
			"include_screenshot": false,
			"steps": []map[string]any{
				{"type": "click", "x": 500, "y": 500, "expect_change": true},
				{"type": "type", "text": "never-typed"},
			},
		},
	})
	if err != nil {
		t.Fatalf("sequence expect_change: %v", err)
	}
	p2 := decodeTextPayload(t, res2)
	if p2["status"] != "unchanged" {
		t.Fatalf("expected status=unchanged on failed expect_change, got %v", p2)
	}
	if len(fi.typed) != 0 {
		t.Fatalf("remaining step must not run after expect_change failed")
	}

	// 3. wait_for_change completes when screen updates asynchronously.
	go func() {
		time.Sleep(120 * time.Millisecond)
		desk.mu.Lock()
		desk.frame = solidRGBA(400, 400, color.RGBA{30, 180, 90, 255})
		desk.mu.Unlock()
	}()
	waiter := agent.NewWaiter(agent.DefaultWaitConfig())
	_ = waiter
	res3, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":               "wait_for_change",
			"timeout_ms":         1500,
			"include_screenshot": false,
		},
	})
	if err != nil {
		t.Fatalf("wait_for_change: %v", err)
	}
	p3 := decodeTextPayload(t, res3)
	if p3["status"] != "ok" || p3["outcome"] != "changed" {
		t.Fatalf("expected wait_for_change ok/changed, got %v", p3)
	}
}
