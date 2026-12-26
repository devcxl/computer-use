package mcpserver

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"os"
	"sync"
	"testing"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/agent"
	"computer-use/internal/input"
	"computer-use/internal/safety"
	"computer-use/internal/x11"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fakeDesktop struct {
	mu        sync.Mutex
	mon       x11.Monitor
	frame     *image.RGBA
	win       x11.WindowInfo
	cursorX   int
	cursorY   int
	windows   []x11.AppWindow
	activated []uint32
}

func (d *fakeDesktop) PrimaryMonitor() x11.Monitor { return d.mon }
func (d *fakeDesktop) CapturePrimary() (*image.RGBA, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.frame, nil
}
func (d *fakeDesktop) ActiveWindow() (x11.WindowInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.win, nil
}
func (d *fakeDesktop) CursorPos() (int, int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cursorX, d.cursorY, nil
}
func (d *fakeDesktop) ListWindows() ([]x11.AppWindow, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]x11.AppWindow(nil), d.windows...), nil
}
func (d *fakeDesktop) ActivateWindow(id uint32) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.activated = append(d.activated, id)
	for _, w := range d.windows {
		if w.ID == id {
			d.win = x11.WindowInfo{ID: w.ID, Title: w.Title, WMClass: w.WMClass, Instance: w.Instance, Bounds: w.Bounds}
			break
		}
	}
	return nil
}

type fakeInput struct {
	mu            sync.Mutex
	clicks        [][2]int
	keys          []string
	typed         []string
	moves         [][2]int
	moveDurations []time.Duration
	paths         [][]input.Point
	pathButtons   []input.MouseButton
	pathDurations []time.Duration
	onAction      func()
}

func (f *fakeInput) Move(ctx context.Context, x, y int) error { return nil }
func (f *fakeInput) MoveTo(ctx context.Context, x, y int, d time.Duration) error {
	f.mu.Lock()
	f.moves = append(f.moves, [2]int{x, y})
	f.moveDurations = append(f.moveDurations, d)
	cb := f.onAction
	f.mu.Unlock()
	if cb != nil {
		cb()
	}
	return nil
}
func (f *fakeInput) MouseDown(ctx context.Context, x, y int, btn input.MouseButton) error { return nil }
func (f *fakeInput) MouseUp(ctx context.Context, x, y int, btn input.MouseButton) error   { return nil }
func (f *fakeInput) Drag(ctx context.Context, x1, y1, x2, y2 int, btn input.MouseButton, d time.Duration) error {
	return f.DragPath(ctx, []input.Point{{X: x1, Y: y1}, {X: x2, Y: y2}}, btn, d)
}
func (f *fakeInput) DragPath(ctx context.Context, points []input.Point, btn input.MouseButton, d time.Duration) error {
	f.mu.Lock()
	f.paths = append(f.paths, append([]input.Point(nil), points...))
	f.pathButtons = append(f.pathButtons, btn)
	f.pathDurations = append(f.pathDurations, d)
	cb := f.onAction
	f.mu.Unlock()
	if cb != nil {
		cb()
	}
	return nil
}
func (f *fakeInput) Scroll(ctx context.Context, x, y, dy, dx int) error { return nil }
func (f *fakeInput) Close() error                                       { return nil }

func (f *fakeInput) Click(ctx context.Context, x, y int, btn input.MouseButton, count int) error {
	f.mu.Lock()
	f.clicks = append(f.clicks, [2]int{x, y})
	cb := f.onAction
	f.mu.Unlock()
	if cb != nil {
		cb()
	}
	return nil
}

func (f *fakeInput) Key(ctx context.Context, combo string) error {
	f.mu.Lock()
	f.keys = append(f.keys, combo)
	cb := f.onAction
	f.mu.Unlock()
	if cb != nil {
		cb()
	}
	return nil
}

func (f *fakeInput) TypeText(ctx context.Context, text string, windowClass string) error {
	f.mu.Lock()
	f.typed = append(f.typed, text)
	cb := f.onAction
	f.mu.Unlock()
	if cb != nil {
		cb()
	}
	return nil
}

func solidRGBA(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func fastMCPWaiter() *agent.Waiter {
	return agent.NewWaiter(agent.WaitConfig{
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

func connectTestSession(t *testing.T, srv *Server) (*mcp.ClientSession, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t1, t2 := mcp.NewInMemoryTransports()

	srvDone := make(chan error, 1)
	go func() {
		srvDone <- srv.MCP().Run(ctx, t1)
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.1.0"}, nil)
	cs, err := client.Connect(ctx, t2, nil)
	if err != nil {
		cancel()
		t.Fatalf("client.Connect: %v", err)
	}

	cleanup := func() {
		_ = cs.Close()
		cancel()
		<-srvDone
		_ = srv.Close()
	}
	return cs, cleanup
}

func decodeTextPayload(t *testing.T, res *mcp.CallToolResult) map[string]any {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatalf("empty tool result content")
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected first content to be *mcp.TextContent, got %T", res.Content[0])
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
		t.Fatalf("unmarshal text payload: %v (%s)", err, tc.Text)
	}
	return out
}

func TestMCPServerCoreFlowSafetyLoopAndHalt(t *testing.T) {
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", X: 0, Y: 0, Width: 1920, Height: 1080, Primary: true},
		frame:   solidRGBA(200, 120, color.RGBA{10, 10, 10, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "Terminal", WMClass: "Xfce4-terminal"},
		cursorX: 500,
		cursorY: 500,
	}
	fi := &fakeInput{}
	logDir := t.TempDir()

	cfg := DefaultConfig()
	cfg.CoordScale = action.ScaleGrid1000
	cfg.LogDir = logDir

	srv, err := New(cfg, Dependencies{
		Env:     desk,
		Backend: fi,
		Text:    fi,
		Safety:  safety.NewSafetyGate(safety.DefaultSafetyConfig(), nil, nil),
		Waiter:  fastMCPWaiter(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()

	ctx := context.Background()

	// 1. Exactly 5 tools exposed: desktop_state, desktop_windows, desktop_apps, desktop_action, desktop_sequence (no reset-halt tool).
	toolsRes, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(toolsRes.Tools) != 5 {
		t.Fatalf("expected exactly 5 tools, got %d", len(toolsRes.Tools))
	}

	// 2. desktop_state with grid=true and crop returns TextContent + zoomed JPEG ImageContent,
	//    view_bounds, and cursor normalized to grid_1000.
	desk.cursorX = 960
	desk.cursorY = 540
	stateRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_state",
		Arguments: map[string]any{
			"grid":   true,
			"crop_x": 100, "crop_y": 100, "crop_w": 500, "crop_h": 500,
		},
	})
	if err != nil {
		t.Fatalf("desktop_state: %v", err)
	}
	if len(stateRes.Content) != 2 {
		t.Fatalf("expected TextContent + ImageContent, got %d items", len(stateRes.Content))
	}
	sp := decodeTextPayload(t, stateRes)
	curMap := sp["cursor"].(map[string]any)
	if curMap["x"].(float64) != 500 || curMap["y"].(float64) != 500 {
		t.Fatalf("expected cursor in grid_1000 (500,500), got %v", curMap)
	}
	ssMap := sp["screenshot"].(map[string]any)
	vbMap := ssMap["view_bounds"].(map[string]any)
	if vbMap["x_min"].(float64) != 100 || vbMap["x_max"].(float64) != 600 {
		t.Fatalf("unexpected crop view_bounds: %v", vbMap)
	}
	// Cropped 100x60 region should be zoomed up (3x -> 300x180).
	if ssMap["width"].(float64) != 300 || ssMap["height"].(float64) != 180 {
		t.Fatalf("expected zoomed crop 300x180, got %vx%v", ssMap["width"], ssMap["height"])
	}
	ic, ok := stateRes.Content[1].(*mcp.ImageContent)
	if !ok || ic.MIMEType != "image/jpeg" || len(ic.Data) < 100 {
		t.Fatalf("unexpected ImageContent: %T mime=%q len=%d", stateRes.Content[1], ic.MIMEType, len(ic.Data))
	}

	// 3. desktop_action click in grid_1000 (500, 500) -> screen center (~960, ~540) with changed screen.
	fi.onAction = func() {
		desk.mu.Lock()
		desk.frame = solidRGBA(200, 120, color.RGBA{200, 200, 200, 255})
		desk.mu.Unlock()
	}
	actRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type": "click",
			"x":    500,
			"y":    500,
		},
	})
	if err != nil {
		t.Fatalf("desktop_action click: %v", err)
	}
	p := decodeTextPayload(t, actRes)
	if p["status"] != "ok" || p["outcome"] != "changed" {
		t.Fatalf("unexpected click payload: %v", p)
	}
	if len(fi.clicks) != 1 || fi.clicks[0][0] != 960 || fi.clicks[0][1] != 540 {
		t.Fatalf("unexpected screen click coords: %v", fi.clicks)
	}

	// 4. Blocked key combo cannot be bypassed even with confirm_danger_zone=true.
	blockRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":                "key",
			"key":                 "alt+f4",
			"confirm_danger_zone": true,
		},
	})
	if err != nil {
		t.Fatalf("desktop_action blocked key: %v", err)
	}
	blockPayload := decodeTextPayload(t, blockRes)
	if blockPayload["status"] != "blocked" || blockPayload["hint"] == "" {
		t.Fatalf("expected alt+f4 blocked with hint, got %v", blockPayload)
	}

	// 5. Danger zone click requires confirmation, then succeeds when confirmed.
	dzRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type": "click",
			"x":    500,
			"y":    10, // top panel danger zone (0.01 <= 0.032)
		},
	})
	if err != nil {
		t.Fatalf("desktop_action danger zone: %v", err)
	}
	if decodeTextPayload(t, dzRes)["status"] != "needs_confirmation" {
		t.Fatalf("expected needs_confirmation, got %v", decodeTextPayload(t, dzRes))
	}

	dzConfirmRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":                "click",
			"x":                   500,
			"y":                   10,
			"confirm_danger_zone": true,
			"include_screenshot":  false,
		},
	})
	if err != nil {
		t.Fatalf("desktop_action danger zone confirmed: %v", err)
	}
	if decodeTextPayload(t, dzConfirmRes)["status"] != "ok" {
		t.Fatalf("expected ok after confirmation, got %v", decodeTextPayload(t, dzConfirmRes))
	}

	// 6. Loop guard triggers on 5th repeat of exact same unchanged click.
	fi.onAction = nil // no longer changes screen
	var lastPayload map[string]any
	for i := 0; i < 5; i++ {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "desktop_action",
			Arguments: map[string]any{
				"type":               "click",
				"x":                  300,
				"y":                  300,
				"include_screenshot": false,
			},
		})
		if err != nil {
			t.Fatalf("repeat click %d: %v", i, err)
		}
		lastPayload = decodeTextPayload(t, res)
	}
	if lastPayload["status"] != "loop_guard" {
		t.Fatalf("expected loop_guard after 4 ineffective repeats, got %v", lastPayload)
	}

	// 7. Emergency stop permanently latches session.
	srv.TriggerEmergencyStop("hotkey super+f12 pressed")
	haltRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type": "click",
			"x":    500,
			"y":    500,
		},
	})
	if err != nil {
		t.Fatalf("desktop_action after halt returned protocol error instead of tool error: %v", err)
	}
	if !haltRes.IsError {
		t.Fatalf("expected IsError=true after emergency stop")
	}
	if decodeTextPayload(t, haltRes)["status"] != "halted" {
		t.Fatalf("expected status=halted, got %v", decodeTextPayload(t, haltRes))
	}
}

func TestMCPServerFileImageMode(t *testing.T) {
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", Width: 800, Height: 600, Primary: true},
		frame:   solidRGBA(100, 100, color.RGBA{40, 80, 120, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "Browser", WMClass: "Firefox"},
		cursorX: 100,
		cursorY: 100,
	}
	fi := &fakeInput{}
	dir := t.TempDir()

	cfg := DefaultConfig()
	cfg.ImageMode = ImageModeFile
	cfg.LogDir = dir

	srv, err := New(cfg, Dependencies{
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

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "desktop_state",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("desktop_state file mode: %v", err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("file image mode should return only TextContent, got %d items", len(res.Content))
	}
	p := decodeTextPayload(t, res)
	ss, ok := p["screenshot"].(map[string]any)
	if !ok {
		t.Fatalf("missing screenshot meta: %v", p)
	}
	fp, _ := ss["file_path"].(string)
	if fp == "" {
		t.Fatalf("expected file_path in file image mode")
	}
	if st, err := os.Stat(fp); err != nil || st.Size() == 0 {
		t.Fatalf("saved frame file invalid: %v", err)
	}
}

func TestMCPServerValidationAndTempDirCleanup(t *testing.T) {
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", Width: 800, Height: 600, Primary: true},
		frame:   solidRGBA(100, 100, color.RGBA{40, 80, 120, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "App"},
		cursorX: 100,
		cursorY: 100,
	}
	fi := &fakeInput{}

	// Reject nil dependencies and invalid image format at startup.
	if _, err := New(DefaultConfig(), Dependencies{}); err == nil {
		t.Fatalf("expected error for nil Env")
	}
	badCfg := DefaultConfig()
	badCfg.ImageFormat = "webp"
	if _, err := New(badCfg, Dependencies{Env: desk, Backend: fi, Text: fi}); err == nil {
		t.Fatalf("expected error for unsupported image_format webp")
	}

	// File mode without LogDir creates an isolated temp dir and cleans it up on Close().
	cfg := DefaultConfig()
	cfg.ImageMode = ImageModeFile
	srv, err := New(cfg, Dependencies{
		Env:     desk,
		Backend: fi,
		Text:    fi,
		Waiter:  fastMCPWaiter(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	cs, cleanup := connectTestSession(t, srv)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "desktop_state",
		Arguments: map[string]any{},
	})
	if err != nil {
		cleanup()
		t.Fatalf("desktop_state temp file mode: %v", err)
	}
	fp := decodeTextPayload(t, res)["screenshot"].(map[string]any)["file_path"].(string)
	if _, err := os.Stat(fp); err != nil {
		cleanup()
		t.Fatalf("expected temp frame file to exist: %v", err)
	}

	cleanup() // closes server and removes session tempDir
	if _, err := os.Stat(fp); !os.IsNotExist(err) {
		t.Fatalf("expected temp frame file %q to be removed on Server.Close(), got err=%v", fp, err)
	}
}

func TestMCPServerCropClampsEdgeOvershoot(t *testing.T) {
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", Width: 1000, Height: 1000, Primary: true},
		frame:   solidRGBA(200, 200, color.RGBA{30, 60, 90, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "App"},
		cursorX: 500,
		cursorY: 500,
	}
	fi := &fakeInput{}
	srv, err := New(DefaultConfig(), Dependencies{Env: desk, Backend: fi, Text: fi, Waiter: fastMCPWaiter()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()

	// crop_x=800, crop_w=250 overshoots 1000 -> should clamp cleanly to [800..1000].
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "desktop_state",
		Arguments: map[string]any{
			"crop_x": 800, "crop_y": 850, "crop_w": 250, "crop_h": 250,
		},
	})
	if err != nil {
		t.Fatalf("desktop_state edge crop failed: %v", err)
	}
	vb := decodeTextPayload(t, res)["screenshot"].(map[string]any)["view_bounds"].(map[string]any)
	if vb["x_min"].(float64) != 800 || vb["x_max"].(float64) != 1000 || vb["y_min"].(float64) != 850 || vb["y_max"].(float64) != 1000 {
		t.Fatalf("expected clamped view_bounds [800..1000, 850..1000], got %v", vb)
	}
}

func TestMCPServerSequenceBatchAndMidBlock(t *testing.T) {
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", Width: 2000, Height: 1000, Primary: true},
		frame:   solidRGBA(200, 100, color.RGBA{10, 10, 10, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "WeChat", WMClass: "wechat", Bounds: &x11.WindowBounds{X: 200, Y: 100, Width: 1000, Height: 800}},
		cursorX: 1000,
		cursorY: 500,
	}
	fi := &fakeInput{}
	fi.onAction = func() {
		desk.mu.Lock()
		desk.frame = solidRGBA(200, 100, color.RGBA{220, 220, 220, 255})
		desk.mu.Unlock()
	}

	srv, err := New(DefaultConfig(), Dependencies{Env: desk, Backend: fi, Text: fi, Waiter: fastMCPWaiter()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()

	ctx := context.Background()

	// 1. Batch [click, type, enter] executes in one MCP call and returns 1 screenshot.
	seqRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_sequence",
		Arguments: map[string]any{
			"step_delay_ms": 1,
			"steps": []map[string]any{
				{"type": "click", "x": 500, "y": 500},
				{"type": "type", "text": "你好"},
				{"type": "key", "key": "enter"},
			},
		},
	})
	if err != nil {
		t.Fatalf("desktop_sequence failed: %v", err)
	}
	p := decodeTextPayload(t, seqRes)
	if p["status"] != "ok" || p["outcome"] != "changed" || p["completed_steps"].(float64) != 3 {
		t.Fatalf("unexpected sequence payload: %v", p)
	}
	if len(seqRes.Content) != 2 {
		t.Fatalf("expected 1 text + 1 final screenshot, got %d items", len(seqRes.Content))
	}
	if len(fi.clicks) != 1 || len(fi.typed) != 1 || fi.typed[0] != "你好" || len(fi.keys) != 1 || fi.keys[0] != "enter" {
		t.Fatalf("unexpected executed inputs: clicks=%v typed=%v keys=%v", fi.clicks, fi.typed, fi.keys)
	}

	// Verify active_window_bounds is scaled to grid_1000: X=200/2000->100, Y=100/1000->100, W~500, H~800.
	wb := p["active_window_bounds"].(map[string]any)
	if wb["x"].(float64) != 100 || wb["y"].(float64) != 100 || wb["width"].(float64) != 500 || wb["height"].(float64) != 800 {
		t.Fatalf("unexpected active_window_bounds: %v", wb)
	}

	// 2. Sequence stops immediately if a mid-sequence step hits a blocked combo.
	blockRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_sequence",
		Arguments: map[string]any{
			"step_delay_ms":      1,
			"include_screenshot": false,
			"steps": []map[string]any{
				{"type": "click", "x": 400, "y": 400},
				{"type": "key", "key": "alt+f4"},
				{"type": "type", "text": "should-not-run"},
			},
		},
	})
	if err != nil {
		t.Fatalf("desktop_sequence mid-block failed: %v", err)
	}
	bp := decodeTextPayload(t, blockRes)
	if bp["status"] != "blocked" || bp["completed_steps"].(float64) != 1 {
		t.Fatalf("expected mid-sequence stop at step 1, got %v", bp)
	}
	if len(fi.typed) != 1 {
		t.Fatalf("step after blocked action must not execute, typed=%v", fi.typed)
	}
}

func TestMCPServerListWindowsAndActivate(t *testing.T) {
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", X: 0, Y: 0, Width: 2000, Height: 1000, Primary: true},
		frame:   solidRGBA(200, 100, color.RGBA{10, 10, 10, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "VS Code", WMClass: "code"},
		cursorX: 500,
		cursorY: 500,
		windows: []x11.AppWindow{
			{ID: 1, Title: "VS Code", WMClass: "code", Active: true, Bounds: &x11.WindowBounds{X: 0, Y: 0, Width: 2000, Height: 1000}},
			{ID: 2, Title: "微信", WMClass: "wechat", Instance: "wechat", Minimized: true, Bounds: &x11.WindowBounds{X: 400, Y: 200, Width: 800, Height: 600}},
		},
	}
	fi := &fakeInput{}
	srv, err := New(DefaultConfig(), Dependencies{Env: desk, Backend: fi, Text: fi, Waiter: fastMCPWaiter()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()
	ctx := context.Background()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "desktop_windows",
		Arguments: map[string]any{"query": "wechat"},
	})
	if err != nil {
		t.Fatalf("desktop_windows: %v", err)
	}
	payload := decodeTextPayload(t, res)
	if payload["count"].(float64) != 1 {
		t.Fatalf("expected 1 filtered window, got %v", payload)
	}
	w := payload["windows"].([]any)[0].(map[string]any)
	if w["window_id"].(float64) != 2 || w["minimized"].(bool) != true {
		t.Fatalf("unexpected window entry: %v", w)
	}
	cb := w["coord_bounds"].(map[string]any)
	if cb["x"].(float64) != 200 || cb["y"].(float64) != 200 || cb["width"].(float64) != 400 || cb["height"].(float64) != 600 {
		t.Fatalf("unexpected coord_bounds: %v", cb)
	}

	seqRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_sequence",
		Arguments: map[string]any{
			"step_delay_ms":      1,
			"include_screenshot": false,
			"steps": []map[string]any{
				{"type": "activate", "app": "wechat"},
				{"type": "click", "x": 500, "y": 500},
				{"type": "type", "text": "hi"},
			},
		},
	})
	if err != nil {
		t.Fatalf("desktop_sequence activate: %v", err)
	}
	sp := decodeTextPayload(t, seqRes)
	if sp["status"] != "ok" || sp["completed_steps"].(float64) != 3 {
		t.Fatalf("unexpected sequence payload: %v", sp)
	}
	aw := sp["active_window"].(map[string]any)
	if aw["window_id"].(float64) != 2 || aw["wm_class"] != "wechat" {
		t.Fatalf("expected active window switched to wechat, got %v", aw)
	}
	if len(desk.activated) != 1 || desk.activated[0] != 2 {
		t.Fatalf("expected window 2 activated, got %v", desk.activated)
	}
	if len(fi.clicks) != 1 || len(fi.typed) != 1 || fi.typed[0] != "hi" {
		t.Fatalf("unexpected inputs after activate: clicks=%v typed=%v", fi.clicks, fi.typed)
	}

	// Activate by window_id via desktop_action as well.
	actRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "desktop_action",
		Arguments: map[string]any{
			"type":               "activate",
			"window_id":          1,
			"include_screenshot": false,
		},
	})
	if err != nil {
		t.Fatalf("desktop_action activate: %v", err)
	}
	if decodeTextPayload(t, actRes)["status"] != "ok" {
		t.Fatalf("expected ok activate payload, got %v", decodeTextPayload(t, actRes))
	}
	if len(desk.activated) != 2 || desk.activated[1] != 1 {
		t.Fatalf("expected fallback window 1 activation, got %v", desk.activated)
	}
}

func TestMCPServerCenteredZoom(t *testing.T) {
	desk := &fakeDesktop{
		mon:     x11.Monitor{Name: "eDP-1", Width: 1000, Height: 1000, Primary: true},
		frame:   solidRGBA(200, 200, color.RGBA{30, 60, 90, 255}),
		win:     x11.WindowInfo{ID: 1, Title: "App"},
		cursorX: 500,
		cursorY: 500,
	}
	fi := &fakeInput{}
	srv, err := New(DefaultConfig(), Dependencies{Env: desk, Backend: fi, Text: fi, Waiter: fastMCPWaiter()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cs, cleanup := connectTestSession(t, srv)
	defer cleanup()

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "desktop_state",
		Arguments: map[string]any{
			"zoom_x": 500, "zoom_y": 500, "zoom_radius": 100, "grid": true,
		},
	})
	if err != nil {
		t.Fatalf("desktop_state zoom failed: %v", err)
	}
	vb := decodeTextPayload(t, res)["screenshot"].(map[string]any)["view_bounds"].(map[string]any)
	if vb["x_min"].(float64) != 400 || vb["x_max"].(float64) != 600 || vb["y_min"].(float64) != 400 || vb["y_max"].(float64) != 600 {
		t.Fatalf("expected centered zoom view_bounds [400..600, 400..600], got %v", vb)
	}
}
