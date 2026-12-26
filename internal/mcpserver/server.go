package mcpserver

import (
	"computer-use/internal/safety"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/agent"
	"computer-use/internal/x11"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Server exposes X11 desktop perception and atomic actions over MCP.
type Server struct {
	cfg           Config
	deps          Dependencies
	mcpSrv        *mcp.Server
	logFile       *os.File
	logPath       string
	logMu         sync.Mutex
	auditMaxBytes int64
	tempDir       string
	tempMu        sync.Mutex
	auditSeq      atomic.Int64
	frameSeq      atomic.Int64

	// execSem serializes desktop actions and captures so parallel LLM tool calls never collide.
	// It is a 1-slot channel so waiters can abort promptly when their context is cancelled.
	execSem chan struct{}

	// Loop-guard counters & cached Set-of-Mark targets (protected by execSem).
	guard   loopGuard
	targets targetStore

	// Emergency stop latch.
	halt haltLatch
}

// New creates a configured MCP server ready to run over stdio or in-memory transport.
func New(cfg Config, deps Dependencies) (*Server, error) {
	if deps.Env == nil {
		return nil, fmt.Errorf("mcpserver requires non-nil Env dependency")
	}
	if deps.Backend == nil {
		return nil, fmt.Errorf("mcpserver requires non-nil Backend dependency")
	}
	if deps.Text == nil {
		return nil, fmt.Errorf("mcpserver requires non-nil Text dependency")
	}

	def := DefaultConfig()
	if cfg.CoordScale == "" {
		cfg.CoordScale = def.CoordScale
	}
	switch cfg.CoordScale {
	case action.ScaleGrid1000, action.ScalePixel, action.ScaleNormalized1:
	default:
		return nil, fmt.Errorf("unsupported coord_scale %q", cfg.CoordScale)
	}
	if cfg.MaxImageDim <= 0 {
		cfg.MaxImageDim = def.MaxImageDim
	}
	cfg.ImageFormat = strings.ToLower(strings.TrimSpace(cfg.ImageFormat))
	if cfg.ImageFormat == "" || cfg.ImageFormat == "jpg" {
		cfg.ImageFormat = def.ImageFormat
	}
	if cfg.ImageFormat != "jpeg" && cfg.ImageFormat != "png" {
		return nil, fmt.Errorf("unsupported image_format %q (want jpeg or png)", cfg.ImageFormat)
	}
	if cfg.JPEGQuality <= 0 || cfg.JPEGQuality > 100 {
		cfg.JPEGQuality = def.JPEGQuality
	}
	if cfg.ImageMode == "" {
		cfg.ImageMode = def.ImageMode
	}
	if cfg.ImageMode != ImageModeInline && cfg.ImageMode != ImageModeFile {
		return nil, fmt.Errorf("unsupported image_mode %q (want inline or file)", cfg.ImageMode)
	}
	if cfg.ActionTimeout <= 0 {
		cfg.ActionTimeout = def.ActionTimeout
	}
	if cfg.TakeoverThresh == 0 {
		cfg.TakeoverThresh = def.TakeoverThresh
	}
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	if deps.Safety == nil {
		sc := safety.DefaultSafetyConfig()
		sc.AutoDenyHigh = cfg.AutoDenyHigh
		deps.Safety = safety.NewSafetyGate(sc, nil, nil)
	}
	if deps.Waiter == nil {
		deps.Waiter = agent.NewWaiter(agent.DefaultWaitConfig())
	}

	s := &Server{
		cfg:           cfg,
		deps:          deps,
		auditMaxBytes: defaultAuditMaxBytes,
	}
	s.execSem = make(chan struct{}, 1)

	if cfg.LogDir != "" {
		if err := os.MkdirAll(cfg.LogDir, 0o700); err != nil {
			return nil, fmt.Errorf("create mcp log dir %q: %w", cfg.LogDir, err)
		}
		s.logPath = filepath.Join(cfg.LogDir, "session.jsonl")
		f, err := os.OpenFile(s.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return nil, fmt.Errorf("open mcp audit log: %w", err)
		}
		s.logFile = f
	}

	s.mcpSrv = mcp.NewServer(
		&mcp.Implementation{
			Name:    "computer-use",
			Version: "0.2.0",
		},
		&mcp.ServerOptions{
			Instructions: s.serverInstructions(),
		},
	)

	s.registerTools()
	return s, nil
}

// MCP returns the underlying *mcp.Server for Run/Connect.
func (s *Server) MCP() *mcp.Server {
	return s.mcpSrv
}

// Close flushes any open audit log file and cleans up any session-owned temporary directory.
func (s *Server) Close() error {
	var firstErr error
	s.logMu.Lock()
	if s.logFile != nil {
		if err := s.logFile.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		s.logFile = nil
	}
	s.logMu.Unlock()

	s.tempMu.Lock()
	if s.tempDir != "" {
		if err := os.RemoveAll(s.tempDir); err != nil && firstErr == nil {
			firstErr = err
		}
		s.tempDir = ""
	}
	s.tempMu.Unlock()
	return firstErr
}

// TriggerEmergencyStop permanently latches this MCP session into a halted state
// and cancels any in-flight desktop_action immediately. There is intentionally no
// MCP tool to clear this latch; a human must restart/reconnect the MCP server.
func (s *Server) TriggerEmergencyStop(reason string) {
	cancel := s.halt.Trigger(reason)

	s.deps.Logger.Warn("mcp emergency stop latched", "reason", reason)
	if cancel != nil {
		cancel(fmt.Errorf("%w: %s", safety.ErrEmergencyStop, reason))
	}
}

// IsHalted reports whether emergency stop has latched this server session.
func (s *Server) IsHalted() (bool, string) {
	return s.halt.Status()
}

func (s *Server) serverInstructions() string {
	mon := s.deps.Env.PrimaryMonitor()
	encW, encH := x11.ScaledSize(mon.Width, mon.Height, s.cfg.MaxImageDim)
	coordHint := "0..1000 integer grid (0,0 top-left; 500,500 center; 1000,1000 bottom-right)"
	switch s.cfg.CoordScale {
	case action.ScalePixel:
		coordHint = fmt.Sprintf("pixel coordinates in [0..%d, 0..%d] matching the returned screenshot dimensions", encW, encH)
	case action.ScaleNormalized1:
		coordHint = "normalized floats in [0.0, 1.0]"
	}
	ocrHint := ""
	if s.deps.OCR != nil || s.deps.A11y != nil {
		ocrHint = "(7) Semantic locating is enabled: prefer click_text, click_near (e.g. click switch/icon right of a label without zooming), wait_for_text, and wait_for_change inside desktop_sequence; pass include_ocr=true, include_marks=true (full-screen icon/button Set-of-Mark), or include_ui=true (switch/input state) on desktop_state. "
	}
	return fmt.Sprintf(
		"Controls the local Linux X11 primary monitor (%dx%d). Coordinate scale: %s (%s). "+
			"Efficiency rules: (1) Call desktop_state once at the start; do NOT call desktop_state again right after desktop_action or desktop_sequence because they already return the updated screenshot. "+
			"(2) Prefer desktop_sequence to batch deterministic multi-step actions (use expect_change=true on critical submit/navigation steps so the sequence aborts safely if a click misses). "+
			"(3) For unlabeled icons/switches next to labels, use click_near(anchor, direction, kind) directly; otherwise call desktop_state(zoom_x, zoom_y) or include_marks=true to get numbered Set-of-Mark badges and click via mark_id. If a click returns unchanged with nearby_targets, click the matching mark_id without zooming. "+
			"(4) To open an app, call desktop_apps to discover launchable .desktop entries, then use launch(app=id|name|wm_class) in desktop_action/desktop_sequence; it focuses an existing window or starts the app and waits for its window. Use desktop_windows + activate for existing windows. "+
			"(5) For keyboard focus safety, pass window_id on type/key actions to require that exact active window (returns focus_mismatch instead of typing into the wrong app). type input_mode=keys sends individual key events for search-as-you-type inputs (ASCII only); default paste supports Unicode. Transfer secrets via key ctrl+v rather than reading into context (use include_clipboard=true only when needed). If status=user_takeover, pause and let the user finish or re-observe. "+
			"(6) Pointer trajectories: use move(x,y,duration_ms) to glide the cursor, drag(x,y,end_x,end_y,points,duration_ms) to drag along waypoints, and stroke(points,duration_ms) to press-drag-release along a freehand path (e.g. canvas drawing); drag/stroke accept curve=linear|smooth. "+
			"%s"+
			"If emergency stop is triggered by the user, immediately stop all desktop actions and report to the user.",
		mon.Width, mon.Height, s.cfg.CoordScale, coordHint, ocrHint,
	)
}

func (s *Server) registerTools() {
	notDestructive := false
	openWorld := true

	mcp.AddTool(s.mcpSrv, &mcp.Tool{
		Name: "desktop_state",
		Description: fmt.Sprintf(
			"Capture the current X11 primary monitor state (screenshot, active window + bounds, cursor, display bounds). "+
				"Coordinates use coord_scale=%q. Only call when you need an initial view or a zoomed inspection (zoom_x/zoom_y/zoom_radius + grid=true); desktop_action/desktop_sequence already return post-action screenshots.",
			s.cfg.CoordScale,
		),
		Annotations: &mcp.ToolAnnotations{
			Title:           "Desktop State",
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			DestructiveHint: &notDestructive,
			OpenWorldHint:   &openWorld,
		},
	}, s.handleState)

	mcp.AddTool(s.mcpSrv, &mcp.Tool{
		Name: "desktop_windows",
		Description: "List running UI application windows known to the window manager (window_id, title, wm_class, pid, bounds, minimized, active). " +
			"Includes minimized windows; excludes docks/panels/desktop. Use this to discover or locate apps without shell tools, then focus one with an activate action.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Desktop Windows",
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			DestructiveHint: &notDestructive,
			OpenWorldHint:   &openWorld,
		},
	}, s.handleWindows)

	mcp.AddTool(s.mcpSrv, &mcp.Tool{
		Name: "desktop_apps",
		Description: "List installed launchable desktop applications from XDG .desktop entries (id, name, wm_class, categories, running, window_id). " +
			"Use this to discover app ids before launching instead of shell commands; then use desktop_action/desktop_sequence type=launch app=<id|name|wm_class>.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Desktop Apps",
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			DestructiveHint: &notDestructive,
			OpenWorldHint:   &openWorld,
		},
	}, s.handleApps)

	destructive := true
	mcp.AddTool(s.mcpSrv, &mcp.Tool{
		Name: "desktop_action",
		Description: fmt.Sprintf(
			"Execute one atomic X11 desktop action (click, double_click, right_click, move, drag, stroke, scroll, key, type, wait, activate, launch, click_text, click_near, wait_for_text, wait_for_change), "+
				"wait for UI stability, and return verification outcome plus updated screenshot. "+
				"Use launch(app=...) to open or focus an installed application (discover ids with desktop_apps); type input_mode=keys for search-as-you-type inputs; pass window_id on type/key to guard focus. "+
				"Use drag(x,y,end_x,end_y[,points,curve,duration_ms]) or stroke(points[,curve,duration_ms,button]) for pointer trajectories and canvas drawing. "+
				"Scroll dx/dy are wheel notches: 1 step ≈ 100px, use 1-3 for small scrolls (per-call clamped to ±10). "+
				"For unlabeled switches/icons beside text, use click_near(anchor, direction, kind); for zoom/full-screen marks or unchanged nearby_targets, pass mark_id instead of x/y. "+
				"For 2+ deterministic consecutive steps, prefer desktop_sequence. Coordinates use coord_scale=%q.",
			s.cfg.CoordScale,
		),
		Annotations: &mcp.ToolAnnotations{
			Title:           "Desktop Action",
			ReadOnlyHint:    false,
			DestructiveHint: &destructive,
			OpenWorldHint:   &openWorld,
		},
	}, s.handleAction)

	mcp.AddTool(s.mcpSrv, &mcp.Tool{
		Name: "desktop_sequence",
		Description: fmt.Sprintf(
			"Execute a batch of 1..20 atomic X11 actions consecutively in ONE round-trip (click/mark_id, click_text, click_near, wait_for_text, wait_for_change, type, key, activate, launch, scroll, move, drag, stroke, wait) "+
				"with safety checks, optional per-step expect_change verification, physical mouse takeover detection, and ONE final screenshot at the end. "+
				"Strongly preferred over multiple single desktop_action turns. Coordinates use coord_scale=%q.",
			s.cfg.CoordScale,
		),
		Annotations: &mcp.ToolAnnotations{
			Title:           "Desktop Action Sequence",
			ReadOnlyHint:    false,
			DestructiveHint: &destructive,
			OpenWorldHint:   &openWorld,
		},
	}, s.handleSequence)
}

type windowManager interface {
	ListWindows() ([]x11.AppWindow, error)
	ActivateWindow(windowID uint32) error
}

func (s *Server) windowManager() (windowManager, error) {
	wm, ok := s.deps.Env.(windowManager)
	if !ok {
		return nil, fmt.Errorf("window manager capabilities are not available in this environment")
	}
	return wm, nil
}

func (s *Server) handleWindows(ctx context.Context, _ *mcp.CallToolRequest, in WindowsInput) (*mcp.CallToolResult, any, error) {
	start := time.Now()
	if err := s.acquireExec(ctx); err != nil {
		return nil, nil, err
	}
	defer s.releaseExec()

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	wm, err := s.windowManager()
	if err != nil {
		return nil, nil, err
	}
	windows, err := wm.ListWindows()
	if err != nil {
		return nil, nil, fmt.Errorf("list windows: %w", err)
	}

	var q string
	if in.Query != nil {
		q = strings.ToLower(strings.TrimSpace(*in.Query))
	}

	mon := s.deps.Env.PrimaryMonitor()
	encW, encH := x11.ScaledSize(mon.Width, mon.Height, s.cfg.MaxImageDim)
	entries := make([]windowEntry, 0, len(windows))
	for _, w := range windows {
		if q != "" {
			hay := strings.ToLower(w.Title + "\x00" + w.WMClass + "\x00" + w.Instance)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		entries = append(entries, windowEntry{
			AppWindow:   w,
			CoordBounds: s.formatWindowBounds(w.Bounds, mon, encW, encH),
		})
	}

	active, _ := s.deps.Env.ActiveWindow()
	halted, haltReason := s.IsHalted()
	payload := windowsPayload{
		Halted:       halted,
		HaltReason:   haltReason,
		CoordScale:   string(s.cfg.CoordScale),
		ActiveWindow: active,
		Count:        len(entries),
		Windows:      entries,
	}
	s.writeAudit("desktop_windows", in, payload, start)
	return buildToolResult(payload, nil, false), nil, nil
}

// acquireExec waits for the serialized desktop execution slot or for ctx to end.
func (s *Server) acquireExec(ctx context.Context) error {
	select {
	case s.execSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) releaseExec() {
	<-s.execSem
}

func (s *Server) executeAction(ctx context.Context, act action.Action, mon x11.Monitor, win x11.WindowInfo) error {
	if act.Type == action.ActActivate {
		return s.activateWindow(act)
	}
	if act.Type == action.ActLaunch {
		return s.launchApp(ctx, act)
	}
	return agent.ExecuteAction(ctx, s.deps.Backend, s.deps.Text, act, mon, win)
}

func (s *Server) activateWindow(act action.Action) error {
	wm, err := s.windowManager()
	if err != nil {
		return err
	}
	windows, err := wm.ListWindows()
	if err != nil {
		return fmt.Errorf("list windows: %w", err)
	}
	target, err := resolveTargetWindow(windows, act)
	if err != nil {
		return err
	}
	if err := wm.ActivateWindow(target.ID); err != nil {
		return fmt.Errorf("activate window %q (0x%x): %w", target.WMClass, target.ID, err)
	}
	return nil
}

func resolveTargetWindow(windows []x11.AppWindow, act action.Action) (x11.AppWindow, error) {
	if act.WindowID != nil && *act.WindowID != 0 {
		for _, w := range windows {
			if w.ID == *act.WindowID {
				return w, nil
			}
		}
		return x11.AppWindow{}, fmt.Errorf("window_id 0x%x not found among UI windows; call desktop_windows first", *act.WindowID)
	}
	if act.App == nil {
		return x11.AppWindow{}, fmt.Errorf("activate action requires window_id or non-empty app")
	}
	q := strings.ToLower(strings.TrimSpace(*act.App))
	best := -1
	bestScore := 0
	for i, w := range windows {
		cls := strings.ToLower(w.WMClass)
		inst := strings.ToLower(w.Instance)
		title := strings.ToLower(w.Title)
		score := 0
		switch {
		case cls == q || inst == q:
			score = 4
		case strings.Contains(cls, q) || strings.Contains(inst, q):
			score = 3
		case strings.Contains(title, q):
			score = 2
		}
		if score == 0 {
			continue
		}
		if score > bestScore || (score == bestScore && best >= 0 && windows[best].Minimized && !w.Minimized) {
			best = i
			bestScore = score
		}
	}
	if best < 0 {
		labels := make([]string, 0, len(windows))
		for _, w := range windows {
			labels = append(labels, fmt.Sprintf("%s(%s)", w.WMClass, w.Title))
		}
		return x11.AppWindow{}, fmt.Errorf("no UI window matches app %q; available: %s", q, strings.Join(labels, ", "))
	}
	return windows[best], nil
}

func (s *Server) resolveCropOrZoom(in StateInput, encW, encH int) (cropX, cropY, cropW, cropH *float64, err error) {
	hasZoom := in.ZoomX != nil || in.ZoomY != nil || in.ZoomRadius != nil
	hasCrop := in.CropX != nil || in.CropY != nil || in.CropW != nil || in.CropH != nil
	if hasZoom && hasCrop {
		return nil, nil, nil, nil, fmt.Errorf("cannot combine zoom_* and crop_* parameters in the same desktop_state call")
	}
	if !hasZoom {
		return in.CropX, in.CropY, in.CropW, in.CropH, nil
	}
	if in.ZoomX == nil || in.ZoomY == nil {
		return nil, nil, nil, nil, fmt.Errorf("zoom requires both zoom_x and zoom_y")
	}

	radius := 150.0
	switch s.cfg.CoordScale {
	case action.ScaleNormalized1:
		radius = 0.15
	case action.ScalePixel:
		radius = 150.0
	}
	if in.ZoomRadius != nil {
		if *in.ZoomRadius <= 0 {
			return nil, nil, nil, nil, fmt.Errorf("zoom_radius must be positive")
		}
		radius = *in.ZoomRadius
	}

	x := *in.ZoomX - radius
	y := *in.ZoomY - radius
	w := radius * 2
	h := radius * 2
	return &x, &y, &w, &h, nil
}

func (s *Server) formatWindowBounds(wb *x11.WindowBounds, mon x11.Monitor, encW, encH int) *windowBoundsMeta {
	if wb == nil || mon.Width <= 1 || mon.Height <= 1 {
		return nil
	}
	topLeft := s.formatCursor(wb.X, wb.Y, mon, encW, encH)
	botRight := s.formatCursor(wb.X+wb.Width-1, wb.Y+wb.Height-1, mon, encW, encH)
	w := botRight.X - topLeft.X
	h := botRight.Y - topLeft.Y
	if w < 0 {
		w = 0
	}
	if h < 0 {
		h = 0
	}
	if s.cfg.CoordScale == action.ScaleNormalized1 {
		w = math.Round(w*10000) / 10000
		h = math.Round(h*10000) / 10000
	}
	return &windowBoundsMeta{
		X:      topLeft.X,
		Y:      topLeft.Y,
		Width:  w,
		Height: h,
	}
}

func (s *Server) buildNormalizedAction(rawAct action.Action, markID *int, encW, encH int) (action.Action, error) {
	actType := action.ActionType(strings.ToLower(strings.TrimSpace(string(rawAct.Type))))
	rawAct.Type = actType
	if actType == action.ActDone || actType == action.ActFail {
		return action.Action{}, fmt.Errorf("action type %q is not executable via MCP", actType)
	}

	// Resolve Set-of-Mark ID to exact normalized coordinates when mark_id is supplied.
	if markID != nil {
		if actType != action.ActClick && actType != action.ActDoubleClick && actType != action.ActRightClick {
			return action.Action{}, fmt.Errorf("mark_id is only supported for click, double_click, or right_click (got %q)", actType)
		}
		cm, ok := s.targets.Get(*markID)
		if !ok {
			return action.Action{}, fmt.Errorf("mark_id %d not found in latest marks (call desktop_state with zoom_x/zoom_y or include_marks=true first)", *markID)
		}
		nx, ny := cm.nx, cm.ny
		rawAct.X = &nx
		rawAct.Y = &ny
		return action.NormalizeAndValidate(rawAct, action.ScaleNormalized1, encW, encH)
	}

	// Forgiving alias: if the model calls click/double_click/right_click with text and no x/y,
	// treat it as click_text instead of failing a turn on schema mismatch.
	if (actType == action.ActClick || actType == action.ActDoubleClick || actType == action.ActRightClick) &&
		rawAct.X == nil && rawAct.Y == nil && rawAct.Text != nil && strings.TrimSpace(*rawAct.Text) != "" {
		rawAct.Type = action.ActClickText
		if rawAct.Button == "" {
			switch actType {
			case action.ActDoubleClick:
				rawAct.Button = "double"
			case action.ActRightClick:
				rawAct.Button = "right"
			default:
				rawAct.Button = "left"
			}
		}
	}

	return action.NormalizeAndValidate(rawAct, s.cfg.CoordScale, encW, encH)
}

func (s *Server) computeCropPixelRect(frame *image.RGBA, encW, encH int, cropX, cropY, cropW, cropH *float64) (image.Rectangle, error) {
	if cropX == nil || cropY == nil || cropW == nil || cropH == nil {
		return image.Rectangle{}, fmt.Errorf("crop requires all four fields: crop_x, crop_y, crop_w, crop_h")
	}
	if *cropW <= 0 || *cropH <= 0 {
		return image.Rectangle{}, fmt.Errorf("crop_w and crop_h must be positive")
	}
	nx0, ny0, err := s.toNormalized(*cropX, *cropY, encW, encH)
	if err != nil {
		return image.Rectangle{}, err
	}
	nx1, ny1, err := s.toNormalized(*cropX+*cropW, *cropY+*cropH, encW, encH)
	if err != nil {
		return image.Rectangle{}, err
	}
	nx0 = max(0.0, min(1.0, nx0))
	ny0 = max(0.0, min(1.0, ny0))
	nx1 = max(0.0, min(1.0, nx1))
	ny1 = max(0.0, min(1.0, ny1))
	if nx1 <= nx0 || ny1 <= ny0 {
		return image.Rectangle{}, fmt.Errorf("invalid crop bounds after clamping")
	}
	b := frame.Bounds()
	w, h := b.Dx(), b.Dy()
	px0 := int(math.Floor(nx0 * float64(w)))
	py0 := int(math.Floor(ny0 * float64(h)))
	px1 := int(math.Ceil(nx1 * float64(w)))
	py1 := int(math.Ceil(ny1 * float64(h)))
	if px1 <= px0 {
		px1 = min(w, px0+1)
	}
	if py1 <= py0 {
		py1 = min(h, py0+1)
	}
	return image.Rect(b.Min.X+px0, b.Min.Y+py0, b.Min.X+px1, b.Min.Y+py1), nil
}

func (s *Server) prepareScreenshot(
	frame *image.RGBA,
	mon x11.Monitor,
	useGrid bool,
	cropX, cropY, cropW, cropH *float64,
	tag string,
) (*screenshotMeta, *mcp.ImageContent, error) {
	return s.prepareScreenshotWithMarks(frame, mon, useGrid, cropX, cropY, cropW, cropH, nil, tag)
}

func (s *Server) prepareScreenshotWithMarks(
	frame *image.RGBA,
	mon x11.Monitor,
	useGrid bool,
	cropX, cropY, cropW, cropH *float64,
	marks []x11.OverlayBadge,
	tag string,
) (*screenshotMeta, *mcp.ImageContent, error) {
	encW, encH := x11.ScaledSize(mon.Width, mon.Height, s.cfg.MaxImageDim)

	xMin, yMin, xMax, yMax := s.scaleRange(encW, encH)
	cropped := false
	workFrame := frame

	if cropX != nil || cropY != nil || cropW != nil || cropH != nil {
		if cropX == nil || cropY == nil || cropW == nil || cropH == nil {
			return nil, nil, fmt.Errorf("crop requires all four fields: crop_x, crop_y, crop_w, crop_h")
		}
		if *cropW <= 0 || *cropH <= 0 {
			return nil, nil, fmt.Errorf("crop_w and crop_h must be positive")
		}
		fullXMin, fullYMin, fullXMax, fullYMax := xMin, yMin, xMax, yMax
		nx0, ny0, err := s.toNormalized(*cropX, *cropY, encW, encH)
		if err != nil {
			return nil, nil, err
		}
		nx1, ny1, err := s.toNormalized(*cropX+*cropW, *cropY+*cropH, encW, encH)
		if err != nil {
			return nil, nil, err
		}
		// Clamp slight edge overshoot (e.g. crop_x=800, crop_w=250 -> right edge 1000) cleanly.
		cXMin, cYMin := *cropX, *cropY
		cXMax, cYMax := *cropX+*cropW, *cropY+*cropH
		if nx0 < 0 {
			nx0 = 0
			cXMin = fullXMin
		}
		if ny0 < 0 {
			ny0 = 0
			cYMin = fullYMin
		}
		if nx1 > 1 {
			nx1 = 1
			cXMax = fullXMax
		}
		if ny1 > 1 {
			ny1 = 1
			cYMax = fullYMax
		}
		sub, err := x11.CropNormalized(frame, nx0, ny0, nx1, ny1)
		if err != nil {
			return nil, nil, err
		}
		workFrame = sub
		cropped = true
		xMin = cXMin
		yMin = cYMin
		xMax = cXMax
		yMax = cYMax
	}

	var scaled *image.RGBA
	if cropped {
		// Zoom small crops up (max 3x, capped at min(MaxImageDim, 896)) so tiny targets are legible.
		zoomTarget := min(s.cfg.MaxImageDim, 896)
		scaled = x11.ZoomToMinMaxDim(workFrame, zoomTarget, 3.0)
	} else {
		scaled = x11.ResizeMaxDim(workFrame, s.cfg.MaxImageDim)
	}
	if useGrid {
		scaled = x11.DrawCoordGrid(scaled, xMin, yMin, xMax, yMax, 10)
	}
	if len(marks) > 0 {
		scaledMarks := scaleOverlayBadges(marks, workFrame.Bounds().Dx(), workFrame.Bounds().Dy(), scaled.Bounds().Dx(), scaled.Bounds().Dy())
		scaled = x11.DrawTargets(scaled, scaledMarks)
	}

	encoded, outW, outH, err := x11.EncodeImage(scaled, s.cfg.ImageFormat, 0, s.cfg.JPEGQuality)
	if err != nil {
		return nil, nil, err
	}

	meta := &screenshotMeta{
		Width:   outW,
		Height:  outH,
		Format:  s.cfg.ImageFormat,
		Grid:    useGrid,
		Cropped: cropped,
		ViewBounds: &viewBounds{
			XMin: xMin,
			YMin: yMin,
			XMax: xMax,
			YMax: yMax,
		},
	}

	if s.cfg.ImageMode == ImageModeFile {
		path, err := s.saveFrameFile(encoded, tag)
		if err != nil {
			return nil, nil, err
		}
		meta.FilePath = path
		return meta, nil, nil
	}

	mime := "image/jpeg"
	if s.cfg.ImageFormat == "png" {
		mime = "image/png"
	}
	return meta, &mcp.ImageContent{
		Data:     encoded,
		MIMEType: mime,
	}, nil
}

func (s *Server) scaleRange(encW, encH int) (xMin, yMin, xMax, yMax float64) {
	switch s.cfg.CoordScale {
	case action.ScalePixel:
		return 0, 0, float64(encW), float64(encH)
	case action.ScaleNormalized1:
		return 0, 0, 1, 1
	default: // grid_1000
		return 0, 0, 1000, 1000
	}
}

func (s *Server) toNormalized(x, y float64, encW, encH int) (float64, float64, error) {
	switch s.cfg.CoordScale {
	case action.ScaleGrid1000:
		return x / 1000.0, y / 1000.0, nil
	case action.ScalePixel:
		if encW <= 0 || encH <= 0 {
			return 0, 0, fmt.Errorf("invalid encoded dimensions %dx%d", encW, encH)
		}
		return x / float64(encW), y / float64(encH), nil
	case action.ScaleNormalized1:
		return x, y, nil
	default:
		return 0, 0, fmt.Errorf("unknown coord_scale %q", s.cfg.CoordScale)
	}
}

func (s *Server) formatCursor(cx, cy int, mon x11.Monitor, encW, encH int) cursorMeta {
	if mon.Width <= 1 || mon.Height <= 1 {
		return cursorMeta{}
	}
	nx := float64(cx-mon.X) / float64(mon.Width-1)
	ny := float64(cy-mon.Y) / float64(mon.Height-1)
	if nx < 0 {
		nx = 0
	} else if nx > 1 {
		nx = 1
	}
	if ny < 0 {
		ny = 0
	} else if ny > 1 {
		ny = 1
	}

	switch s.cfg.CoordScale {
	case action.ScalePixel:
		return cursorMeta{
			X: math.Round(nx * float64(encW)),
			Y: math.Round(ny * float64(encH)),
		}
	case action.ScaleNormalized1:
		return cursorMeta{
			X: math.Round(nx*10000) / 10000,
			Y: math.Round(ny*10000) / 10000,
		}
	default: // grid_1000
		return cursorMeta{
			X: math.Round(nx * 1000),
			Y: math.Round(ny * 1000),
		}
	}
}

func (s *Server) saveFrameFile(data []byte, tag string) (string, error) {
	dir := s.cfg.LogDir
	if dir == "" {
		s.tempMu.Lock()
		if s.tempDir == "" {
			td, err := os.MkdirTemp("", "computer-use-mcp-*")
			if err != nil {
				s.tempMu.Unlock()
				return "", fmt.Errorf("create temp frame dir: %w", err)
			}
			s.tempDir = td
		}
		dir = s.tempDir
		s.tempMu.Unlock()
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create frame dir: %w", err)
	}
	ext := "jpg"
	if s.cfg.ImageFormat == "png" {
		ext = "png"
	}
	n := s.frameSeq.Add(1)
	name := fmt.Sprintf("mcp_%04d_%s.%s", n, tag, ext)
	fullPath := filepath.Join(dir, name)
	if err := os.WriteFile(fullPath, data, 0o600); err != nil {
		return "", fmt.Errorf("write frame file: %w", err)
	}
	return fullPath, nil
}

func (s *Server) writeAudit(tool string, in any, res any, start time.Time) {
	entry := auditEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
		Seq:       s.auditSeq.Add(1),
		Tool:      tool,
		Input:     sanitizeAuditInput(in),
		Result:    sanitizeAuditResult(res),
		ElapsedMs: time.Since(start).Milliseconds(),
	}
	b, err := json.Marshal(entry)
	if err != nil {
		s.warn("marshal mcp audit entry failed", "tool", tool, "err", err)
		return
	}
	b = append(b, '\n')

	s.logMu.Lock()
	defer s.logMu.Unlock()
	if s.logFile == nil {
		return
	}
	if err := s.rotateAuditLocked(int64(len(b))); err != nil {
		s.warn("rotate mcp audit log failed", "err", err)
	}
	if s.logFile == nil {
		return
	}
	if _, err := s.logFile.Write(b); err != nil {
		s.warn("write mcp audit log failed", "tool", tool, "err", err)
	}
}

const defaultAuditMaxBytes = 10 << 20

func (s *Server) warn(msg string, args ...any) {
	if s.deps.Logger != nil {
		s.deps.Logger.Warn(msg, args...)
	}
}

// rotateAuditLocked rotates session.jsonl to session.jsonl.1 when the next entry
// would exceed auditMaxBytes. The caller must hold logMu.
func (s *Server) rotateAuditLocked(next int64) error {
	if s.logFile == nil || s.logPath == "" || s.auditMaxBytes <= 0 {
		return nil
	}
	st, err := s.logFile.Stat()
	if err != nil {
		return err
	}
	if st.Size()+next <= s.auditMaxBytes {
		return nil
	}
	if err := s.logFile.Close(); err != nil {
		return err
	}
	s.logFile = nil
	backup := s.logPath + ".1"
	_ = os.Remove(backup)
	if err := os.Rename(s.logPath, backup); err != nil {
		if f, oerr := os.OpenFile(s.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); oerr == nil {
			s.logFile = f
		}
		return err
	}
	f, err := os.OpenFile(s.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	s.logFile = f
	return nil
}

func redactedTextPtr(p *string) *string {
	if p == nil {
		return nil
	}
	masked := "[REDACTED]"
	return &masked
}

func sanitizeActionInput(v ActionInput) ActionInput {
	if strings.EqualFold(strings.TrimSpace(v.Type), string(action.ActType)) {
		v.Text = redactedTextPtr(v.Text)
	}
	return v
}

func sanitizeSequenceInput(v SequenceInput) SequenceInput {
	out := v
	steps := make([]SequenceStep, len(v.Steps))
	copy(steps, v.Steps)
	for i := range steps {
		if strings.EqualFold(strings.TrimSpace(steps[i].Type), string(action.ActType)) {
			steps[i].Text = redactedTextPtr(steps[i].Text)
		}
	}
	out.Steps = steps
	return out
}

func sanitizeAuditInput(in any) any {
	switch v := in.(type) {
	case ActionInput:
		return sanitizeActionInput(v)
	case *ActionInput:
		if v == nil {
			return nil
		}
		return sanitizeActionInput(*v)
	case SequenceInput:
		return sanitizeSequenceInput(v)
	case *SequenceInput:
		if v == nil {
			return nil
		}
		return sanitizeSequenceInput(*v)
	default:
		return in
	}
}

func sanitizeAuditResult(res any) any {
	redactClipboard := func(p *string) *string {
		if p == nil {
			return nil
		}
		masked := "[REDACTED]"
		return &masked
	}
	switch v := res.(type) {
	case statePayload:
		v.Clipboard = redactClipboard(v.Clipboard)
		return v
	case *statePayload:
		if v == nil {
			return nil
		}
		out := *v
		out.Clipboard = redactClipboard(out.Clipboard)
		return out
	default:
		return res
	}
}

func buildToolResult(payload any, img *mcp.ImageContent, isError bool) *mcp.CallToolResult {
	b, _ := json.Marshal(payload)
	content := []mcp.Content{
		&mcp.TextContent{Text: string(b)},
	}
	if img != nil {
		content = append(content, img)
	}
	return &mcp.CallToolResult{
		Content: content,
		IsError: isError,
	}
}
