package agent

import (
	"computer-use/internal/safety"
	"context"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/input"
	"computer-use/internal/vision"
	"computer-use/internal/x11"
)

type mockDesktop struct {
	mon     x11.Monitor
	frame   *image.RGBA
	win     x11.WindowInfo
	cursorX int
	cursorY int
}

func (m *mockDesktop) PrimaryMonitor() x11.Monitor           { return m.mon }
func (m *mockDesktop) CapturePrimary() (*image.RGBA, error)  { return m.frame, nil }
func (m *mockDesktop) ActiveWindow() (x11.WindowInfo, error) { return m.win, nil }
func (m *mockDesktop) CursorPos() (int, int, error)          { return m.cursorX, m.cursorY, nil }

type mockInput struct {
	onAction     func()
	scrolls      int
	clicks       int
	keys         []string
	typed        []string
	moves        [][2]int
	moveDuration []time.Duration
	paths        [][]input.Point
	pathButtons  []input.MouseButton
	pathDuration []time.Duration
}

func (m *mockInput) Move(ctx context.Context, x, y int) error { return nil }
func (m *mockInput) MoveTo(ctx context.Context, x, y int, d time.Duration) error {
	m.moves = append(m.moves, [2]int{x, y})
	m.moveDuration = append(m.moveDuration, d)
	if m.onAction != nil {
		m.onAction()
	}
	return nil
}
func (m *mockInput) MouseDown(ctx context.Context, x, y int, btn input.MouseButton) error { return nil }
func (m *mockInput) MouseUp(ctx context.Context, x, y int, btn input.MouseButton) error   { return nil }
func (m *mockInput) Drag(ctx context.Context, x1, y1, x2, y2 int, btn input.MouseButton, d time.Duration) error {
	return m.DragPath(ctx, []input.Point{{X: x1, Y: y1}, {X: x2, Y: y2}}, btn, d)
}
func (m *mockInput) DragPath(ctx context.Context, points []input.Point, btn input.MouseButton, d time.Duration) error {
	m.paths = append(m.paths, append([]input.Point(nil), points...))
	m.pathButtons = append(m.pathButtons, btn)
	m.pathDuration = append(m.pathDuration, d)
	if m.onAction != nil {
		m.onAction()
	}
	return nil
}
func (m *mockInput) Click(ctx context.Context, x, y int, btn input.MouseButton, count int) error {
	m.clicks++
	if m.onAction != nil {
		m.onAction()
	}
	return nil
}
func (m *mockInput) Scroll(ctx context.Context, x, y, dy, dx int) error {
	m.scrolls++
	if m.onAction != nil {
		m.onAction()
	}
	return nil
}
func (m *mockInput) Key(ctx context.Context, combo string) error {
	m.keys = append(m.keys, combo)
	if m.onAction != nil {
		m.onAction()
	}
	return nil
}
func (m *mockInput) Close() error { return nil }
func (m *mockInput) TypeText(ctx context.Context, text string, windowClass string) error {
	m.typed = append(m.typed, text)
	if m.onAction != nil {
		m.onAction()
	}
	return nil
}

func fastWaiter() *Waiter {
	return NewWaiter(WaitConfig{
		InitialWait:         2 * time.Millisecond,
		SlowActionWait:      2 * time.Millisecond,
		PollInterval:        2 * time.Millisecond,
		MaxWait:             20 * time.Millisecond,
		StableSamplesNeeded: 2,
		PixelDeltaThreshold: 12,
		ChangedRatioThresh:  0.005,
		CursorMaskRadius:    4,
	})
}

func f64(v float64) *float64 { return &v }
func iptr(v int) *int        { return &v }
func sptr(v string) *string  { return &v }

func TestRunnerAllowsRepeatedEffectiveScrolls(t *testing.T) {
	env := &mockDesktop{
		mon:     x11.Monitor{Width: 100, Height: 100},
		frame:   solidFrame(100, 100, color.RGBA{0, 0, 0, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "Browser", WMClass: "Firefox"},
		cursorX: 50,
		cursorY: 50,
	}

	stepColor := uint8(0)
	mi := &mockInput{
		onAction: func() {
			stepColor += 40
			env.frame = solidFrame(100, 100, color.RGBA{stepColor, stepColor, stepColor, 255})
		},
	}

	// 5 identical scrolls that each visibly change the screen -> must NOT trigger loop detection!
	scrollAct := action.Action{Type: action.ActScroll, X: f64(0.5), Y: f64(0.5), DY: iptr(3), Thought: "scroll down"}
	client := vision.NewScriptedClient(scrollAct, scrollAct, scrollAct, scrollAct, scrollAct, action.Action{
		Type:   action.ActDone,
		Reason: "found target content",
	})

	logDir := t.TempDir()
	r := &Runner{
		Cfg:     RunnerConfig{MaxSteps: 10, LogDir: logDir, SaveFrames: true},
		Env:     env,
		Backend: mi,
		Text:    mi,
		Vision:  client,
		Safety:  safety.NewSafetyGate(safety.DefaultSafetyConfig(), nil, nil),
		Waiter:  fastWaiter(),
	}

	rep, err := r.Run(context.Background(), "scroll to find content")
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if rep.StopReason != StopDone {
		t.Fatalf("got stop reason %q (%s), want done", rep.StopReason, rep.Message)
	}
	if mi.scrolls != 5 {
		t.Fatalf("expected 5 scrolls, got %d", mi.scrolls)
	}

	// Verify JSONL log was written.
	data, err := os.ReadFile(filepath.Join(logDir, "session.jsonl"))
	if err != nil {
		t.Fatalf("read session.jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 6 {
		t.Fatalf("expected 6 jsonl lines, got %d", len(lines))
	}
}

func TestRunnerLoopDetectionAbortsOnConsecutiveUnchanged(t *testing.T) {
	env := &mockDesktop{
		mon:     x11.Monitor{Width: 100, Height: 100},
		frame:   solidFrame(100, 100, color.RGBA{10, 10, 10, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "App"},
		cursorX: 50,
		cursorY: 50,
	}
	mi := &mockInput{} // Does not change env.frame

	clickAct := action.Action{Type: action.ActClick, X: f64(0.5), Y: f64(0.5)}
	client := vision.NewScriptedClient(clickAct, clickAct, clickAct, clickAct)

	r := &Runner{
		Cfg:     RunnerConfig{MaxSteps: 10},
		Env:     env,
		Backend: mi,
		Text:    mi,
		Vision:  client,
		Safety:  safety.NewSafetyGate(safety.DefaultSafetyConfig(), nil, nil),
		Waiter:  fastWaiter(),
	}

	rep, err := r.Run(context.Background(), "click broken button")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if rep.StopReason != StopLoopDetected {
		t.Fatalf("got stop reason %q, want %q", rep.StopReason, StopLoopDetected)
	}
	if rep.Steps != 3 {
		t.Fatalf("expected abort on step 3, got %d", rep.Steps)
	}
}

func TestRunnerBlocksDangerousKeyAndContinues(t *testing.T) {
	env := &mockDesktop{
		mon:     x11.Monitor{Width: 100, Height: 100},
		frame:   solidFrame(100, 100, color.RGBA{0, 0, 0, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "App"},
		cursorX: 50,
		cursorY: 50,
	}
	mi := &mockInput{}

	client := vision.NewScriptedClient(
		action.Action{Type: action.ActKey, Key: sptr("alt+f4"), Reason: "close window"},
		action.Action{Type: action.ActDone, Reason: "recovered safely"},
	)

	r := &Runner{
		Cfg:     RunnerConfig{MaxSteps: 5},
		Env:     env,
		Backend: mi,
		Text:    mi,
		Vision:  client,
		Safety:  safety.NewSafetyGate(safety.DefaultSafetyConfig(), nil, nil),
		Waiter:  fastWaiter(),
	}

	rep, err := r.Run(context.Background(), "test block")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if rep.StopReason != StopDone {
		t.Fatalf("got %q, want done", rep.StopReason)
	}
	if len(mi.keys) != 0 {
		t.Fatalf("blocked key should never reach backend, got %v", mi.keys)
	}
}

func TestRunnerEmergencyStopViaCancelCause(t *testing.T) {
	env := &mockDesktop{
		mon:     x11.Monitor{Width: 100, Height: 100},
		frame:   solidFrame(100, 100, color.RGBA{0, 0, 0, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "App"},
		cursorX: 50,
		cursorY: 50,
	}
	mi := &mockInput{}

	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(safety.ErrEmergencyStop)

	r := &Runner{
		Cfg:     RunnerConfig{MaxSteps: 5},
		Env:     env,
		Backend: mi,
		Text:    mi,
		Vision:  vision.NewScriptedClient(action.Action{Type: action.ActDone}),
		Safety:  safety.NewSafetyGate(safety.DefaultSafetyConfig(), nil, nil),
		Waiter:  fastWaiter(),
	}

	rep, err := r.Run(ctx, "interrupted task")
	if err == nil {
		t.Fatalf("expected emergency stop error")
	}
	if rep.StopReason != StopEmergencyStop {
		t.Fatalf("got stop reason %q, want %q", rep.StopReason, StopEmergencyStop)
	}
}

func TestRunnerAbortsOnConsecutiveBlocked(t *testing.T) {
	env := &mockDesktop{
		mon:     x11.Monitor{Width: 100, Height: 100},
		frame:   solidFrame(100, 100, color.RGBA{0, 0, 0, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "App"},
		cursorX: 50,
		cursorY: 50,
	}
	mi := &mockInput{}

	blockedAct := action.Action{Type: action.ActKey, Key: sptr("alt+f4")}
	client := vision.NewScriptedClient(blockedAct, blockedAct, blockedAct, blockedAct)

	r := &Runner{
		Cfg:     RunnerConfig{MaxSteps: 10},
		Env:     env,
		Backend: mi,
		Text:    mi,
		Vision:  client,
		Safety:  safety.NewSafetyGate(safety.DefaultSafetyConfig(), nil, nil),
		Waiter:  fastWaiter(),
	}

	rep, err := r.Run(context.Background(), "repeatedly blocked")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if rep.StopReason != StopLoopDetected {
		t.Fatalf("got stop reason %q, want %q", rep.StopReason, StopLoopDetected)
	}
	if rep.Steps != 3 {
		t.Fatalf("expected abort at step 3, got %d", rep.Steps)
	}
	if len(mi.keys) != 0 {
		t.Fatalf("blocked keys should never execute, got %v", mi.keys)
	}
}
