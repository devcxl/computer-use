package mcpserver

import (
	"context"
	"image"
	"image/color"
	"testing"

	"computer-use/internal/a11y"
	"computer-use/internal/action"
	"computer-use/internal/ocr"
	"computer-use/internal/safety"
	"computer-use/internal/x11"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newLabelTestServer(t *testing.T, autoDeny bool, a11yElems []a11y.Element, ocrItems []ocr.Item) (*Server, *fakeDesktop, *fakeInput, func()) {
	t.Helper()
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", X: 0, Y: 0, Width: 1000, Height: 1000, Primary: true},
		frame:   solidRGBA(1000, 1000, color.RGBA{240, 240, 240, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "Test", WMClass: "test", Bounds: &x11.WindowBounds{X: 0, Y: 0, Width: 1000, Height: 1000}},
		cursorX: 500,
		cursorY: 500,
	}
	fi := &fakeInput{}
	var ocrFake *fakeOCR
	if ocrItems != nil {
		ocrFake = &fakeOCR{fn: func(img *image.RGBA) ocr.Result { return ocr.Result{Items: ocrItems} }}
	}
	var a11yFake *fakeA11y
	if a11yElems != nil {
		a11yFake = &fakeA11y{elems: a11yElems}
	}
	cfg := DefaultConfig()
	cfg.AutoDenyHigh = autoDeny
	deps := Dependencies{
		Env:     desk,
		Backend: fi,
		Text:    fi,
		Waiter:  fastMCPWaiter(),
	}
	if ocrFake != nil {
		deps.OCR = ocrFake
	}
	if a11yFake != nil {
		deps.A11y = a11yFake
	}
	srv, err := New(cfg, deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cleanup := func() { _ = srv.Close() }
	t.Cleanup(cleanup)
	return srv, desk, fi, cleanup
}

func callTool(t *testing.T, srv *Server, name string, args map[string]any) map[string]any {
	t.Helper()
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return decodeTextPayload(t, res)
}

func TestDestructiveLabelGating(t *testing.T) {
	elems := []a11y.Element{
		{Role: "button", Name: "彻底删除", Description: "彻底删除", Box: image.Rect(200, 300, 320, 340), Interactive: true},
	}
	items := []ocr.Item{
		{Text: "彻底删除", Score: 0.99, Box: ocr.Box{X: 200, Y: 300, Width: 120, Height: 40}},
		{Text: "配额", Score: 0.99, Box: ocr.Box{X: 100, Y: 300, Width: 60, Height: 24}},
	}

	t.Run("mark_id_requires_confirmation", func(t *testing.T) {
		srv, _, fi, _ := newLabelTestServer(t, false, elems, items)
		state := callTool(t, srv, "desktop_state", map[string]any{
			"include_marks":      true,
			"include_screenshot": false,
		})
		marks, _ := state["marks"].([]any)
		markID := 0.0
		for _, raw := range marks {
			m := raw.(map[string]any)
			if m["text"] == "彻底删除" {
				markID = m["id"].(float64)
			}
		}
		if markID == 0 {
			t.Fatalf("destructive mark not found in %v", marks)
		}
		p := callTool(t, srv, "desktop_action", map[string]any{
			"type":               "click",
			"mark_id":            markID,
			"include_screenshot": false,
		})
		if p["status"] != statusNeedsConfirmation {
			t.Fatalf("expected needs_confirmation for destructive mark_id, got %v", p)
		}
		if len(fi.clicks) != 0 {
			t.Fatalf("destructive mark_id must not click, got %v", fi.clicks)
		}
	})

	t.Run("mark_id_auto_deny_blocks", func(t *testing.T) {
		srv, _, fi, _ := newLabelTestServer(t, true, elems, items)
		state := callTool(t, srv, "desktop_state", map[string]any{
			"include_marks":      true,
			"include_screenshot": false,
		})
		marks, _ := state["marks"].([]any)
		markID := 0.0
		for _, raw := range marks {
			m := raw.(map[string]any)
			if m["text"] == "彻底删除" {
				markID = m["id"].(float64)
			}
		}
		if markID == 0 {
			t.Fatalf("destructive mark not found in %v", marks)
		}
		p := callTool(t, srv, "desktop_action", map[string]any{
			"type":               "click",
			"mark_id":            markID,
			"include_screenshot": false,
		})
		if p["status"] != statusBlocked {
			t.Fatalf("expected blocked with auto-deny, got %v", p)
		}
		if len(fi.clicks) != 0 {
			t.Fatalf("blocked mark_id must not click, got %v", fi.clicks)
		}
	})

	t.Run("click_near_candidate_label_requires_confirmation", func(t *testing.T) {
		srv, _, fi, _ := newLabelTestServer(t, false, elems, items)
		p := callTool(t, srv, "desktop_action", map[string]any{
			"type":               "click_near",
			"anchor":             "配额",
			"direction":          "right",
			"kind":               "control",
			"include_screenshot": false,
		})
		if p["status"] != statusNeedsConfirmation {
			t.Fatalf("expected needs_confirmation for destructive click_near target, got %v", p)
		}
		if len(fi.clicks) != 0 {
			t.Fatalf("destructive click_near must not click, got %v", fi.clicks)
		}
	})

	t.Run("click_text_matched_label_requires_confirmation", func(t *testing.T) {
		srv, _, fi, _ := newLabelTestServer(t, false, nil, items)
		p := callTool(t, srv, "desktop_action", map[string]any{
			"type":               "click_text",
			"text":               "删除",
			"include_screenshot": false,
		})
		if p["status"] != statusNeedsConfirmation {
			t.Fatalf("expected needs_confirmation for matched destructive OCR label, got %v", p)
		}
		if len(fi.clicks) != 0 {
			t.Fatalf("destructive click_text must not click, got %v", fi.clicks)
		}
	})
}

func TestSafetyGateNormalizesKeywordLabels(t *testing.T) {
	cfg := safety.DefaultSafetyConfig()
	gate := safety.NewSafetyGate(cfg, nil, nil)
	for _, label := range []string{"ｄｅｌｅｔｅ　ａｃｃｏｕｎｔ", "delete  account", "DELETE ACCOUNT"} {
		dec := gate.EvaluateLabel(label)
		if dec.Verdict != safety.VerdictConfirm {
			t.Fatalf("EvaluateLabel(%q) = %+v, want confirm", label, dec)
		}
	}
	if dec := gate.EvaluateLabel("普通按钮"); dec.Verdict != safety.VerdictAllow {
		t.Fatalf("normal label should be allowed, got %+v", dec)
	}

	act := action.Action{Type: action.ActClickText}
	query := "delete"
	act.Text = &query
	// The initial query gate alone passes; the resolved-label gate catches the full label.
	if dec := gate.Evaluate(act); dec.Verdict != safety.VerdictAllow {
		t.Fatalf("query 'delete' should not match 'delete account', got %+v", dec)
	}
	if dec := gate.EvaluateLabel("彻底删除"); dec.Verdict != safety.VerdictConfirm {
		t.Fatalf("full-width/normalized keyword should confirm, got %+v", dec)
	}
}

func TestMarksAndUIElementsIDsAreDisjoint(t *testing.T) {
	elems := []a11y.Element{
		{Role: "button", Name: "Alpha", Box: image.Rect(100, 100, 180, 140), Interactive: true},
		{Role: "button", Name: "Beta", Box: image.Rect(600, 600, 700, 650), Interactive: true},
	}
	items := []ocr.Item{
		{Text: "Alpha", Score: 0.99, Box: ocr.Box{X: 100, Y: 100, Width: 80, Height: 40}},
	}
	srv, _, fi, _ := newLabelTestServer(t, false, elems, items)
	p := callTool(t, srv, "desktop_state", map[string]any{
		"include_marks":      true,
		"include_ui":         true,
		"include_screenshot": false,
	})
	marks, _ := p["marks"].([]any)
	uiElems, _ := p["ui_elements"].([]any)
	if len(marks) == 0 || len(uiElems) == 0 {
		t.Fatalf("expected both marks and ui_elements, got marks=%v ui=%v", marks, uiElems)
	}
	seen := make(map[int]bool)
	for _, raw := range append(append([]any{}, marks...), uiElems...) {
		m := raw.(map[string]any)
		id := int(m["id"].(float64))
		if seen[id] {
			t.Fatalf("duplicate target id %d across marks/ui_elements", id)
		}
		seen[id] = true
		if _, ok := srv.targets.Get(id); !ok {
			t.Fatalf("target id %d missing from merged cache", id)
		}
	}
	betaID := 0
	for _, raw := range uiElems {
		m := raw.(map[string]any)
		if m["text"] == "Beta" {
			betaID = int(m["id"].(float64))
		}
	}
	if betaID == 0 {
		t.Fatalf("Beta ui element not found in %v", uiElems)
	}
	act := callTool(t, srv, "desktop_action", map[string]any{
		"type":               "click",
		"mark_id":            betaID,
		"include_screenshot": false,
	})
	if act["status"] != statusOK {
		t.Fatalf("expected ok clicking ui element mark_id, got %v", act)
	}
	if len(fi.clicks) != 1 {
		t.Fatalf("expected 1 click, got %v", fi.clicks)
	}
	if fi.clicks[0][0] < 640 || fi.clicks[0][0] > 660 || fi.clicks[0][1] < 615 || fi.clicks[0][1] > 635 {
		t.Fatalf("expected click near Beta center (650,625), got %v", fi.clicks[0])
	}
}

func TestEmptyMarksClearTargetCache(t *testing.T) {
	elems := []a11y.Element{
		{Role: "button", Name: "Alpha", Box: image.Rect(100, 100, 180, 140), Interactive: true},
	}
	items := []ocr.Item{
		{Text: "Alpha", Score: 0.99, Box: ocr.Box{X: 100, Y: 100, Width: 80, Height: 40}},
	}
	srv, _, _, _ := newLabelTestServer(t, false, elems, items)
	_ = callTool(t, srv, "desktop_state", map[string]any{
		"include_marks":      true,
		"include_screenshot": false,
	})
	if _, ok := srv.targets.Get(1); !ok {
		t.Fatalf("expected cached target 1 after first marks call")
	}
	srv.deps.A11y = &fakeA11y{}
	srv.deps.OCR = &fakeOCR{fn: func(*image.RGBA) ocr.Result { return ocr.Result{} }}
	_ = callTool(t, srv, "desktop_state", map[string]any{
		"include_marks":      true,
		"include_screenshot": false,
	})
	if _, ok := srv.targets.Get(1); ok {
		t.Fatalf("empty marks result must clear stale target cache")
	}
}

func TestIncludeUIWithoutScreenshotHasFingerprint(t *testing.T) {
	elems := []a11y.Element{
		{Role: "button", Name: "Beta", Box: image.Rect(600, 600, 700, 650), Interactive: true},
	}
	srv, desk, _, _ := newLabelTestServer(t, false, elems, nil)
	p := callTool(t, srv, "desktop_state", map[string]any{
		"include_ui":         true,
		"include_screenshot": false,
	})
	uiElems, _ := p["ui_elements"].([]any)
	if len(uiElems) == 0 {
		t.Fatalf("expected ui_elements")
	}
	betaID := int(uiElems[0].(map[string]any)["id"].(float64))
	cm, ok := srv.targets.Get(betaID)
	if !ok || !cm.hasPatch {
		t.Fatalf("expected UI-only target to have a fingerprint, ok=%v hasPatch=%v", ok, cm.hasPatch)
	}
	desk.mu.Lock()
	desk.frame = solidRGBA(1000, 1000, color.RGBA{10, 10, 10, 255})
	desk.mu.Unlock()
	act := callTool(t, srv, "desktop_action", map[string]any{
		"type":               "click",
		"mark_id":            betaID,
		"include_screenshot": false,
	})
	if act["status"] != statusStaleTarget {
		t.Fatalf("expected stale_target after UI target area changed, got %v", act)
	}
}
