package mcpserver

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/ocr"
	"computer-use/internal/x11"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func callToolRaw(t *testing.T, srv *Server, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

func TestExecLockHonorsContext(t *testing.T) {
	srv, _, _, _ := newLabelTestServer(t, false, nil, nil)
	srv.execSem <- struct{}{} // simulate a handler holding the slot
	defer func() { <-srv.execSem }()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := srv.handleState(ctx, nil, StateInput{})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled while waiting for lock, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not abort while waiting for the exec lock")
	}
}

func TestEstimateSequenceBudget(t *testing.T) {
	delay := 5000
	waitMs := 10000
	steps := []SequenceStep{
		{ActionParams: ActionParams{Type: "wait", DurationMs: &waitMs}, DelayMs: &delay},
		{ActionParams: ActionParams{Type: "click"}, DelayMs: &delay},
		{ActionParams: ActionParams{Type: "click"}, ExpectChange: true},
	}
	normalized := []action.Action{
		{Type: action.ActWait, DurationMs: &waitMs},
		{Type: action.ActClick},
		{Type: action.ActClick},
	}
	base := 20 * time.Second
	got := estimateSequenceBudget(normalized, steps, 60*time.Millisecond, base)
	want := base + 3*2*time.Second + time.Duration(waitMs)*time.Millisecond +
		time.Duration(delay)*time.Millisecond + // delay after step 1 (wait steps skip the delay)
		600*time.Millisecond + time.Second // expect_change on step 2
	if got != want {
		t.Fatalf("budget = %s, want %s", got, want)
	}
}

func TestSequencePartialResultsOnStepError(t *testing.T) {
	srv, _, _, _ := newLabelTestServer(t, false, nil, nil)
	res := callToolRaw(t, srv, "desktop_sequence", map[string]any{
		"steps": []any{
			map[string]any{"type": "click", "x": 500, "y": 500},
			map[string]any{"type": "click_text", "text": "missing"},
		},
		"include_screenshot": false,
	})
	p := decodeTextPayload(t, res)
	if p["status"] != statusError {
		t.Fatalf("expected status=error, got %v", p)
	}
	if p["completed_steps"].(float64) != 1 {
		t.Fatalf("expected completed_steps=1, got %v", p["completed_steps"])
	}
	steps, ok := p["step_results"].([]any)
	if !ok || len(steps) != 2 {
		t.Fatalf("expected 2 step_results, got %v", p["step_results"])
	}
	if steps[1].(map[string]any)["status"] != statusError {
		t.Fatalf("expected second step status=error, got %v", steps[1])
	}
	if !res.IsError {
		t.Fatal("expected IsError=true for status=error")
	}
}

func TestSequenceAbortReturnsFreshFrame(t *testing.T) {
	srv, desk, fi, _ := newLabelTestServer(t, false, nil, nil)
	fi.onAction = func() {
		desk.mu.Lock()
		desk.frame = solidRGBA(1000, 1000, color.RGBA{0, 220, 0, 255})
		desk.mu.Unlock()
	}
	res := callToolRaw(t, srv, "desktop_sequence", map[string]any{
		"steps": []any{
			map[string]any{"type": "click", "x": 500, "y": 500},
			map[string]any{"type": "click", "x": 500, "y": 10}, // top danger zone -> needs_confirmation
		},
	})
	p := decodeTextPayload(t, res)
	if p["status"] != statusNeedsConfirmation {
		t.Fatalf("expected needs_confirmation, got %v", p)
	}
	var img *mcp.ImageContent
	for _, c := range res.Content {
		if ic, ok := c.(*mcp.ImageContent); ok {
			img = ic
		}
	}
	if img == nil {
		t.Fatal("expected screenshot image content")
	}
	decoded, err := jpeg.Decode(bytes.NewReader(img.Data))
	if err != nil {
		t.Fatalf("decode jpeg: %v", err)
	}
	r, g, b, _ := decoded.At(10, 10).RGBA()
	if g>>8 < 150 || r>>8 > 80 || b>>8 > 80 {
		t.Fatalf("expected fresh green frame after abort, got r=%d g=%d b=%d", r>>8, g>>8, b>>8)
	}
}

func TestSequenceHaltedStepResultsNotNull(t *testing.T) {
	srv, _, _, _ := newLabelTestServer(t, false, nil, nil)
	srv.TriggerEmergencyStop("test")
	res := callToolRaw(t, srv, "desktop_sequence", map[string]any{
		"steps": []any{map[string]any{"type": "click", "x": 500, "y": 500}},
	})
	p := decodeTextPayload(t, res)
	if p["status"] != statusHalted {
		t.Fatalf("expected halted, got %v", p)
	}
	steps, ok := p["step_results"].([]any)
	if !ok || len(steps) != 0 {
		t.Fatalf("expected empty step_results array, got %v", p["step_results"])
	}
}

func TestWaitForTextTakeover(t *testing.T) {
	srv, desk, _, _ := newLabelTestServer(t, false, nil, nil)
	srv.deps.OCR = &fakeOCR{fn: func(*image.RGBA) ocr.Result { return ocr.Result{} }}
	go func() {
		time.Sleep(120 * time.Millisecond)
		desk.mu.Lock()
		desk.cursorX = 800
		desk.mu.Unlock()
	}()
	p := callTool(t, srv, "desktop_action", map[string]any{
		"type":               "wait_for_text",
		"text":               "never",
		"timeout_ms":         1500,
		"include_screenshot": false,
	})
	if p["status"] != statusUserTakeover {
		t.Fatalf("expected user_takeover during wait_for_text, got %v", p)
	}
}

type hookDesktop struct {
	*fakeDesktop
	onCapture func()
}

func (h *hookDesktop) CapturePrimary() (*image.RGBA, error) {
	if h.onCapture != nil {
		h.onCapture()
	}
	return h.fakeDesktop.CapturePrimary()
}

func TestWaitForChangeSettlePropagatesCancel(t *testing.T) {
	desk := &fakeDesktop{
		mon:   x11.Monitor{Name: "eDP-1", X: 0, Y: 0, Width: 1000, Height: 1000, Primary: true},
		frame: solidRGBA(1000, 1000, color.RGBA{255, 255, 255, 255}),
		win:   x11.WindowInfo{ID: 1, Title: "Test"},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	hook := &hookDesktop{fakeDesktop: desk}
	hook.onCapture = func() {
		calls++
		if calls == 1 {
			go func() {
				time.Sleep(10 * time.Millisecond)
				cancel()
			}()
		}
	}
	srv := &Server{cfg: DefaultConfig(), deps: Dependencies{Env: hook, Backend: &fakeInput{}, Text: &fakeInput{}}}
	initial := solidRGBA(1000, 1000, color.RGBA{0, 0, 0, 255})
	timeout := 1000
	act := action.Action{Type: action.ActWaitForChange, TimeoutMs: &timeout}
	changed, _, _, _, _, err := srv.executeWaitForChange(ctx, initial, act, desk.mon, desk.win, nil)
	if err == nil {
		t.Fatal("expected cancellation error from settle phase")
	}
	if changed {
		t.Fatal("cancelled wait must not report changed=true")
	}
}
