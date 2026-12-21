package mcpserver

import (
	"computer-use/internal/imageutil"
	"context"
	"image"
	"image/color"
	"testing"

	"computer-use/internal/a11y"
	"computer-use/internal/agent"
	"computer-use/internal/ocr"
	"computer-use/internal/x11"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"time"
)

type fakeA11y struct {
	elems []a11y.Element
}

func (f *fakeA11y) QueryWindow(ctx context.Context, win x11.WindowInfo, clip image.Rectangle) ([]a11y.Element, error) {
	if clip.Empty() {
		return f.elems, nil
	}
	var out []a11y.Element
	for _, e := range f.elems {
		if e.Box.Overlaps(clip) {
			out = append(out, e)
		}
	}
	return out, nil
}

type fakeClipboard struct {
	text string
}

func (c *fakeClipboard) Read(ctx context.Context) (string, bool, error) {
	return c.text, c.text != "", nil
}

func (c *fakeClipboard) Write(ctx context.Context, text string) error {
	c.text = text
	return nil
}

func TestZoomCropOCRSomMarksAndMarkIDClick(t *testing.T) {
	// Draw a 1000x1000 canvas with a bright blue toggle switch at (540..584, 490..512).
	frame := solidRGBA(1000, 1000, color.RGBA{245, 246, 248, 255})
	for y := 490; y < 512; y++ {
		for x := 540; x < 584; x++ {
			frame.SetRGBA(x, y, color.RGBA{22, 119, 255, 255})
		}
	}
	for y := 493; y < 509; y++ {
		for x := 564; x < 580; x++ {
			frame.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
		}
	}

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
		desk.frame = solidRGBA(1000, 1000, color.RGBA{200, 220, 240, 255})
		desk.mu.Unlock()
	}

	var seenCropW, seenCropH int
	mockOCR := &fakeOCR{
		fn: func(img *image.RGBA) ocr.Result {
			seenCropW = img.Bounds().Dx()
			seenCropH = img.Bounds().Dy()
			// Return a label near crop-local (50, 90) -> screen (450, 490)
			return ocr.Result{
				Items: []ocr.Item{
					{Text: "无限配额", Score: 0.99, Box: ocr.Box{X: 30, Y: 80, Width: 70, Height: 24}},
				},
			}
		},
	}

	checked := true
	mockA11y := &fakeA11y{
		elems: []a11y.Element{
			{
				Role:        "button",
				Description: "复制密钥", // pure icon button with aria-label only
				Box:         image.Rect(460, 540, 484, 564),
				Interactive: true,
			},
			{
				Role:        "switch",
				Name:        "无限配额",
				Box:         image.Rect(540, 490, 584, 512),
				Checked:     &checked,
				Interactive: true,
			},
		},
	}

	clip := &fakeClipboard{text: "sk-secret-test-key"}

	srv, err := New(DefaultConfig(), Dependencies{
		Env:       desk,
		Backend:   fi,
		Text:      fi,
		Clipboard: clip,
		OCR:       mockOCR,
		A11y:      mockA11y,
		Waiter:    fastMCPWaiter(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()
	ctx := context.Background()

	// 1. desktop_state with zoom + include_ocr=true must OCR the cropped sub-image (not full 1000x1000)
	// and auto-populate Set-of-Mark marks.
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_state",
		Arguments: map[string]any{
			"zoom_x":            500,
			"zoom_y":            500,
			"zoom_radius":       100,
			"include_ocr":       true,
			"include_clipboard": true,
		},
	})
	if err != nil {
		t.Fatalf("desktop_state zoom: %v", err)
	}
	p := decodeTextPayload(t, res)
	if p["ocr_scope"] != "crop" {
		t.Fatalf("expected ocr_scope=crop on zoomed state, got %v", p["ocr_scope"])
	}
	if seenCropW != 200 || seenCropH != 200 {
		t.Fatalf("expected OCR to run on 200x200 crop, got %dx%d", seenCropW, seenCropH)
	}
	if p["clipboard"] != "sk-secret-test-key" {
		t.Fatalf("expected clipboard text, got %v", p["clipboard"])
	}

	marks, ok := p["marks"].([]any)
	if !ok || len(marks) < 2 {
		t.Fatalf("expected auto-populated marks on zoom, got %v", p["marks"])
	}

	// Find the switch mark by role="switch" and click it using mark_id!
	var switchMarkID float64
	for _, raw := range marks {
		m := raw.(map[string]any)
		if m["role"] == "switch" {
			switchMarkID = m["id"].(float64)
			if m["checked"] != true {
				t.Fatalf("expected switch mark checked=true, got %v", m["checked"])
			}
		}
	}
	if switchMarkID == 0 {
		t.Fatalf("switch mark not found in %v", marks)
	}

	actRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":    "click",
			"mark_id": switchMarkID,
		},
	})
	if err != nil {
		t.Fatalf("desktop_action mark_id: %v", err)
	}
	ap := decodeTextPayload(t, actRes)
	if ap["status"] != "ok" {
		t.Fatalf("expected ok clicking mark_id, got %v", ap)
	}
	if len(fi.clicks) != 1 {
		t.Fatalf("expected 1 click, got %d", len(fi.clicks))
	}
	// Switch center is (562, 501).
	if imageutil.AbsInt(fi.clicks[0][0]-562) > 2 || imageutil.AbsInt(fi.clicks[0][1]-501) > 2 {
		t.Fatalf("mark_id click missed switch center (562,501): got (%d,%d)", fi.clicks[0][0], fi.clicks[0][1])
	}
}

func TestForgivingClickTextAndA11yAriaFallbackAndUnchangedNearbyTargets(t *testing.T) {
	// Frame has a clear visual button at (500..560, 520..548) and stays unchanged on first click.
	frame := solidRGBA(1000, 1000, color.RGBA{250, 250, 250, 255})
	for y := 520; y < 548; y++ {
		for x := 500; x < 560; x++ {
			frame.SetRGBA(x, y, color.RGBA{25, 118, 210, 255})
		}
	}

	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", X: 0, Y: 0, Width: 1000, Height: 1000, Primary: true},
		frame:   frame,
		win:     x11.WindowInfo{ID: 1, Title: "Editor", WMClass: "chrome", Bounds: &x11.WindowBounds{X: 0, Y: 0, Width: 1000, Height: 1000}},
		cursorX: 500,
		cursorY: 500,
	}
	fi := &fakeInput{}

	// OCR returns empty (simulating unlabeled icon button), while AT-SPI2 has aria-label "复制密钥".
	mockOCR := &fakeOCR{
		fn: func(img *image.RGBA) ocr.Result { return ocr.Result{} },
	}
	mockA11y := &fakeA11y{
		elems: []a11y.Element{
			{
				Role:        "button",
				Description: "复制密钥",
				Box:         image.Rect(300, 300, 324, 324),
				Interactive: true,
			},
			{
				Role:        "button",
				Name:        "发布",
				Box:         image.Rect(500, 520, 560, 548),
				Interactive: true,
			},
		},
	}

	waiter := agent.NewWaiter(agent.WaitConfig{
		InitialWait:         2 * time.Millisecond,
		SlowActionWait:      2 * time.Millisecond,
		PollInterval:        2 * time.Millisecond,
		MaxWait:             250 * time.Millisecond,
		StableSamplesNeeded: 2,
		PixelDeltaThreshold: 12,
		ChangedRatioThresh:  0.005,
		CursorMaskRadius:    4,
	})
	srv, err := New(DefaultConfig(), Dependencies{
		Env:     desk,
		Backend: fi,
		Text:    fi,
		OCR:     mockOCR,
		A11y:    mockA11y,
		Waiter:  waiter,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()
	ctx := context.Background()

	// 1. Forgiving alias: type="click" with text (no x/y) must route to click_text,
	// and fall back to AT-SPI2 aria-label "复制密钥" when OCR finds nothing!
	res1, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":               "click",
			"text":               "复制密钥",
			"include_screenshot": false,
		},
	})
	if err != nil {
		t.Fatalf("forgiving click+text: %v", err)
	}
	p1 := decodeTextPayload(t, res1)
	if p1["status"] != "ok" {
		t.Fatalf("expected status=ok via a11y fallback, got %v", p1)
	}
	ocrInfo := p1["ocr"].(map[string]any)
	if ocrInfo["scope"] != "a11y" {
		t.Fatalf("expected scope=a11y fallback, got %v", ocrInfo)
	}
	if len(fi.clicks) != 1 || imageutil.AbsInt(fi.clicks[0][0]-312) > 2 || imageutil.AbsInt(fi.clicks[0][1]-312) > 2 {
		t.Fatalf("expected click at a11y icon center (312,312), got %+v", fi.clicks)
	}

	// 2. Miss "发布" by 14px (click 530, 506) -> outcome=unchanged must return nearby_targets including "发布"
	// AND cache its mark_id so the next turn clicks dead-center without zooming!
	res2, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":               "click",
			"x":                  530,
			"y":                  506,
			"include_screenshot": false,
		},
	})
	if err != nil {
		t.Fatalf("missed click: %v", err)
	}
	p2 := decodeTextPayload(t, res2)
	if p2["outcome"] != "unchanged" {
		t.Fatalf("expected outcome=unchanged, got %v", p2["outcome"])
	}
	nearby, ok := p2["nearby_targets"].([]any)
	if !ok || len(nearby) == 0 {
		t.Fatalf("expected nearby_targets on unchanged click, got %v", p2)
	}
	var pubID float64
	for _, raw := range nearby {
		m := raw.(map[string]any)
		if m["text"] == "发布" {
			pubID = m["id"].(float64)
		}
	}
	if pubID == 0 {
		t.Fatalf("expected nearby_targets to include 发布 button, got %v", nearby)
	}

	// 3. Click the returned nearby mark_id directly without any zoom call!
	res3, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":               "click",
			"mark_id":            pubID,
			"include_screenshot": false,
		},
	})
	if err != nil {
		t.Fatalf("recovery click mark_id: %v", err)
	}
	p3 := decodeTextPayload(t, res3)
	if p3["status"] != "ok" {
		t.Fatalf("expected ok on mark_id recovery click, got %v", p3)
	}
	lastClick := fi.clicks[len(fi.clicks)-1]
	if imageutil.AbsInt(lastClick[0]-530) > 2 || imageutil.AbsInt(lastClick[1]-534) > 2 {
		t.Fatalf("expected recovery click at 发布 center (530,534), got (%d,%d)", lastClick[0], lastClick[1])
	}

	// 4. desktop_state(include_ui=true) returns AT-SPI2 ui_elements with roles.
	uiRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_state",
		Arguments: map[string]any{
			"include_screenshot": false,
			"include_ui":         true,
		},
	})
	if err != nil {
		t.Fatalf("desktop_state include_ui: %v", err)
	}
	up := decodeTextPayload(t, uiRes)
	uiElems, ok := up["ui_elements"].([]any)
	if !ok || len(uiElems) != 2 {
		t.Fatalf("expected 2 ui_elements, got %v", up["ui_elements"])
	}
}
