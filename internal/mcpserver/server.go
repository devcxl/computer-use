package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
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
	"computer-use/internal/input"
	"computer-use/internal/runtime"
	"computer-use/internal/x11"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	ImageModeInline = "inline"
	ImageModeFile   = "file"
)

// Config configures the MCP desktop automation server.
type Config struct {
	CoordScale    action.CoordScale // Default: grid_1000
	MaxImageDim   int               // Default: 1024
	ImageFormat   string            // Default: jpeg
	JPEGQuality   int               // Default: 80
	ImageMode     string            // inline (default) | file
	GridOverlay   bool              // Default: false (can also be toggled per-call)
	AutoDenyHigh  bool              // If true, never allow confirm_danger_zone override
	ActionTimeout time.Duration     // Default: 20s per tool call
	LogDir        string            // Optional directory for session.jsonl & file-mode frames
}

// DefaultConfig returns balanced defaults tuned for external LLM agents.
func DefaultConfig() Config {
	return Config{
		CoordScale:    action.ScaleGrid1000,
		MaxImageDim:   1024,
		ImageFormat:   "jpeg",
		JPEGQuality:   80,
		ImageMode:     ImageModeInline,
		GridOverlay:   false,
		ActionTimeout: 20 * time.Second,
	}
}

// Dependencies wires desktop IO, safety gate, and post-action waiter into the MCP server.
type Dependencies struct {
	Env     runtime.DesktopEnv
	Backend input.InputBackend
	Text    input.TextInjector
	Safety  *runtime.SafetyGate
	Waiter  *runtime.Waiter
	Logger  *slog.Logger
}

// StateInput defines parameters for the desktop_state tool.
type StateInput struct {
	IncludeScreenshot *bool    `json:"include_screenshot,omitempty" jsonschema:"Include screenshot image (default true). Set false to inspect active window/cursor without image tokens."`
	Grid              *bool    `json:"grid,omitempty" jsonschema:"Overlay a 10x10 coordinate reference grid on the returned screenshot (defaults to server -grid setting)."`
	CropX             *float64 `json:"crop_x,omitempty" jsonschema:"Optional zoom-crop top-left X in the configured coord_scale."`
	CropY             *float64 `json:"crop_y,omitempty" jsonschema:"Optional zoom-crop top-left Y in the configured coord_scale."`
	CropW             *float64 `json:"crop_w,omitempty" jsonschema:"Optional zoom-crop width in the configured coord_scale."`
	CropH             *float64 `json:"crop_h,omitempty" jsonschema:"Optional zoom-crop height in the configured coord_scale."`
}

// ActionInput defines parameters for the desktop_action tool.
type ActionInput struct {
	Type              string   `json:"type" jsonschema:"Atomic action type: click, double_click, right_click, drag, scroll, key, type, or wait."`
	X                 *float64 `json:"x,omitempty" jsonschema:"Target X coordinate in the configured coord_scale."`
	Y                 *float64 `json:"y,omitempty" jsonschema:"Target Y coordinate in the configured coord_scale."`
	EndX              *float64 `json:"end_x,omitempty" jsonschema:"Drag end X coordinate in the configured coord_scale."`
	EndY              *float64 `json:"end_y,omitempty" jsonschema:"Drag end Y coordinate in the configured coord_scale."`
	DX                *int     `json:"dx,omitempty" jsonschema:"Horizontal scroll steps (positive right, negative left)."`
	DY                *int     `json:"dy,omitempty" jsonschema:"Vertical scroll steps (positive down, negative up)."`
	Text              *string  `json:"text,omitempty" jsonschema:"Text to enter for type action (supports Chinese and terminal Ctrl+Shift+V)."`
	Key               *string  `json:"key,omitempty" jsonschema:"Key combination for key action (e.g. ctrl+c, ctrl+shift+v, enter, esc, page_down)."`
	DurationMs        *int     `json:"duration_ms,omitempty" jsonschema:"Wait duration in milliseconds for wait action (default 1000, max 10000)."`
	Reason            string   `json:"reason,omitempty" jsonschema:"Brief description of intent for audit logging."`
	IncludeScreenshot *bool    `json:"include_screenshot,omitempty" jsonschema:"Include post-action screenshot after UI stabilizes (default true)."`
	Grid              *bool    `json:"grid,omitempty" jsonschema:"Overlay coordinate reference grid on the post-action screenshot."`
	ConfirmDangerZone bool     `json:"confirm_danger_zone,omitempty" jsonschema:"Set true only after explicit human confirmation for a danger-zone click/drag (never bypasses blocked key combos)."`
}

type viewBounds struct {
	XMin float64 `json:"x_min"`
	YMin float64 `json:"y_min"`
	XMax float64 `json:"x_max"`
	YMax float64 `json:"y_max"`
}

type screenshotMeta struct {
	Width      int         `json:"width"`
	Height     int         `json:"height"`
	Format     string      `json:"format"`
	Grid       bool        `json:"grid"`
	Cropped    bool        `json:"cropped,omitempty"`
	ViewBounds *viewBounds `json:"view_bounds,omitempty"`
	FilePath   string      `json:"file_path,omitempty"`
}

type cursorMeta struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type statePayload struct {
	Halted       bool            `json:"halted"`
	HaltReason   string          `json:"halt_reason,omitempty"`
	CoordScale   string          `json:"coord_scale"`
	Monitor      x11.Monitor     `json:"monitor"`
	Cursor       cursorMeta      `json:"cursor"`
	ActiveWindow x11.WindowInfo  `json:"active_window"`
	Screenshot   *screenshotMeta `json:"screenshot,omitempty"`
}

type actionPayload struct {
	Status        string          `json:"status"` // ok | blocked | needs_confirmation | loop_guard | halted
	Outcome       string          `json:"outcome,omitempty"`
	Reason        string          `json:"reason,omitempty"`
	Hint          string          `json:"hint,omitempty"`
	CoordScale    string          `json:"coord_scale"`
	PrePostRatio  float64         `json:"pre_post_ratio,omitempty"`
	WindowChanged bool            `json:"window_changed,omitempty"`
	WaitMs        int64           `json:"wait_ms,omitempty"`
	Cursor        cursorMeta      `json:"cursor"`
	ActiveWindow  x11.WindowInfo  `json:"active_window"`
	Screenshot    *screenshotMeta `json:"screenshot,omitempty"`
}

type auditEntry struct {
	Timestamp string `json:"timestamp"`
	Seq       int64  `json:"seq"`
	Tool      string `json:"tool"`
	Input     any    `json:"input"`
	Result    any    `json:"result"`
	ElapsedMs int64  `json:"elapsed_ms"`
}

// Server exposes X11 desktop perception and atomic actions over MCP.
type Server struct {
	cfg      Config
	deps     Dependencies
	mcpSrv   *mcp.Server
	logFile  *os.File
	logMu    sync.Mutex
	tempDir  string
	tempMu   sync.Mutex
	auditSeq atomic.Int64
	frameSeq atomic.Int64

	// execMu serializes desktop actions and captures so parallel LLM tool calls never collide.
	execMu sync.Mutex

	// Loop-guard counters (protected by execMu).
	consecutiveUnchanged int
	lastUnchangedSig     string
	sameUnchangedCount   int

	// Emergency stop latch (protected by haltMu).
	haltMu       sync.Mutex
	halted       bool
	haltReason   string
	activeCancel context.CancelCauseFunc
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
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	if deps.Safety == nil {
		sc := runtime.DefaultSafetyConfig()
		sc.AutoDenyHigh = cfg.AutoDenyHigh
		deps.Safety = runtime.NewSafetyGate(sc, nil, nil)
	}
	if deps.Waiter == nil {
		deps.Waiter = runtime.NewWaiter(runtime.DefaultWaitConfig())
	}

	s := &Server{
		cfg:  cfg,
		deps: deps,
	}

	if cfg.LogDir != "" {
		if err := os.MkdirAll(cfg.LogDir, 0o700); err != nil {
			return nil, fmt.Errorf("create mcp log dir %q: %w", cfg.LogDir, err)
		}
		f, err := os.OpenFile(filepath.Join(cfg.LogDir, "session.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return nil, fmt.Errorf("open mcp audit log: %w", err)
		}
		s.logFile = f
	}

	s.mcpSrv = mcp.NewServer(
		&mcp.Implementation{
			Name:    "computer-use",
			Version: "0.1.0",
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
	s.haltMu.Lock()
	if !s.halted {
		s.halted = true
		s.haltReason = reason
	}
	cancel := s.activeCancel
	s.haltMu.Unlock()

	s.deps.Logger.Warn("mcp emergency stop latched", "reason", reason)
	if cancel != nil {
		cancel(fmt.Errorf("%w: %s", runtime.ErrEmergencyStop, reason))
	}
}

// IsHalted reports whether emergency stop has latched this server session.
func (s *Server) IsHalted() (bool, string) {
	s.haltMu.Lock()
	defer s.haltMu.Unlock()
	return s.halted, s.haltReason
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
	return fmt.Sprintf(
		"Controls the local Linux X11 primary monitor (%dx%d). Coordinate scale: %s (%s). "+
			"Always call desktop_state first to see the screen before acting. "+
			"If emergency stop is triggered by the user, immediately stop all desktop actions and report to the user.",
		mon.Width, mon.Height, s.cfg.CoordScale, coordHint,
	)
}

func (s *Server) registerTools() {
	notDestructive := false
	openWorld := true

	mcp.AddTool(s.mcpSrv, &mcp.Tool{
		Name: "desktop_state",
		Description: fmt.Sprintf(
			"Capture the current X11 primary monitor state (screenshot, active window, cursor, display bounds). "+
				"Coordinates use coord_scale=%q. Supports optional grid overlay and zoom-crop.",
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

	destructive := true
	mcp.AddTool(s.mcpSrv, &mcp.Tool{
		Name: "desktop_action",
		Description: fmt.Sprintf(
			"Execute one atomic X11 desktop action (click, double_click, right_click, drag, scroll, key, type, wait), "+
				"automatically wait for UI stability via two-stage frame diff, and return verification outcome plus optional screenshot. "+
				"Coordinates use coord_scale=%q.",
			s.cfg.CoordScale,
		),
		Annotations: &mcp.ToolAnnotations{
			Title:           "Desktop Action",
			ReadOnlyHint:    false,
			DestructiveHint: &destructive,
			OpenWorldHint:   &openWorld,
		},
	}, s.handleAction)
}

func (s *Server) handleState(ctx context.Context, _ *mcp.CallToolRequest, in StateInput) (*mcp.CallToolResult, any, error) {
	start := time.Now()
	s.execMu.Lock()
	defer s.execMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	halted, haltReason := s.IsHalted()
	mon := s.deps.Env.PrimaryMonitor()
	encW, encH := x11.ScaledSize(mon.Width, mon.Height, s.cfg.MaxImageDim)
	cx, cy, err := s.deps.Env.CursorPos()
	if err != nil {
		return nil, nil, fmt.Errorf("query cursor: %w", err)
	}
	win, err := s.deps.Env.ActiveWindow()
	if err != nil {
		s.deps.Logger.Warn("active window query failed", "err", err)
	}

	payload := statePayload{
		Halted:       halted,
		HaltReason:   haltReason,
		CoordScale:   string(s.cfg.CoordScale),
		Monitor:      mon,
		Cursor:       s.formatCursor(cx, cy, mon, encW, encH),
		ActiveWindow: win,
	}

	includeImg := true
	if in.IncludeScreenshot != nil {
		includeImg = *in.IncludeScreenshot
	}
	useGrid := s.cfg.GridOverlay
	if in.Grid != nil {
		useGrid = *in.Grid
	}

	var imgContent *mcp.ImageContent
	if includeImg {
		frame, err := s.deps.Env.CapturePrimary()
		if err != nil {
			return nil, nil, fmt.Errorf("capture screen: %w", err)
		}
		meta, ic, err := s.prepareScreenshot(frame, mon, useGrid, in.CropX, in.CropY, in.CropW, in.CropH, "state")
		if err != nil {
			return nil, nil, err
		}
		payload.Screenshot = meta
		imgContent = ic
	}

	s.writeAudit("desktop_state", in, payload, start)
	return buildToolResult(payload, imgContent, false), nil, nil
}

func (s *Server) handleAction(ctx context.Context, _ *mcp.CallToolRequest, in ActionInput) (*mcp.CallToolResult, any, error) {
	start := time.Now()
	s.execMu.Lock()
	defer s.execMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	if halted, reason := s.IsHalted(); halted {
		msg := fmt.Sprintf("EMERGENCY STOP ACTIVE (%s). Desktop control is permanently locked for this session; stop all actions and report to the user.", reason)
		payload := actionPayload{
			Status:     "halted",
			Reason:     msg,
			CoordScale: string(s.cfg.CoordScale),
		}
		s.writeAudit("desktop_action", in, payload, start)
		return buildToolResult(payload, nil, true), nil, nil
	}

	mon := s.deps.Env.PrimaryMonitor()
	encW, encH := x11.ScaledSize(mon.Width, mon.Height, s.cfg.MaxImageDim)
	cx, cy, err := s.deps.Env.CursorPos()
	if err != nil {
		return nil, nil, fmt.Errorf("query cursor: %w", err)
	}
	cur := s.formatCursor(cx, cy, mon, encW, encH)
	if err := s.deps.Safety.CheckFailSafe(cx, cy, mon); err != nil {
		s.TriggerEmergencyStop(err.Error())
		payload := actionPayload{
			Status:     "halted",
			Reason:     fmt.Sprintf("EMERGENCY STOP ACTIVE (%v). Stop all actions and report to the user.", err),
			CoordScale: string(s.cfg.CoordScale),
			Cursor:     cur,
		}
		s.writeAudit("desktop_action", in, payload, start)
		return buildToolResult(payload, nil, true), nil, nil
	}

	rawAct := action.Action{
		Type:       action.ActionType(in.Type),
		X:          in.X,
		Y:          in.Y,
		EndX:       in.EndX,
		EndY:       in.EndY,
		DX:         in.DX,
		DY:         in.DY,
		Text:       in.Text,
		Key:        in.Key,
		DurationMs: in.DurationMs,
		Reason:     in.Reason,
	}
	if rawAct.Type == action.ActDone || rawAct.Type == action.ActFail {
		return nil, nil, fmt.Errorf("action type %q is not executable via desktop_action", rawAct.Type)
	}

	act, err := action.NormalizeAndValidate(rawAct, s.cfg.CoordScale, encW, encH)
	if err != nil {
		return nil, nil, err
	}

	// Safety evaluation (no stdin confirmation in MCP mode).
	gate := s.deps.Safety.Evaluate(act)
	win, _ := s.deps.Env.ActiveWindow()
	switch gate.Verdict {
	case runtime.VerdictBlock:
		payload := actionPayload{
			Status:       "blocked",
			Reason:       gate.Reason,
			Hint:         "This action is permanently blocked by safety policy. Do not retry it; choose a safe alternative or inform the user.",
			CoordScale:   string(s.cfg.CoordScale),
			Cursor:       cur,
			ActiveWindow: win,
		}
		s.writeAudit("desktop_action", in, payload, start)
		return buildToolResult(payload, nil, false), nil, nil

	case runtime.VerdictConfirm:
		if s.cfg.AutoDenyHigh {
			payload := actionPayload{
				Status:       "blocked",
				Reason:       "danger zone action auto-denied by server policy: " + gate.Reason,
				Hint:         "Danger-zone actions are disabled in this session. Choose an alternative outside the danger zone or inform the user.",
				CoordScale:   string(s.cfg.CoordScale),
				Cursor:       cur,
				ActiveWindow: win,
			}
			s.writeAudit("desktop_action", in, payload, start)
			return buildToolResult(payload, nil, false), nil, nil
		}
		if !in.ConfirmDangerZone {
			payload := actionPayload{
				Status:       "needs_confirmation",
				Reason:       gate.Reason,
				Hint:         "Ask the human user for explicit confirmation before retrying this danger-zone action with confirm_danger_zone=true.",
				CoordScale:   string(s.cfg.CoordScale),
				Cursor:       cur,
				ActiveWindow: win,
			}
			s.writeAudit("desktop_action", in, payload, start)
			return buildToolResult(payload, nil, false), nil, nil
		}
	}

	// Soft loop guard: block repeating the exact same ineffective action >= 4 times in a row.
	sig := act.Signature()
	if act.Type != action.ActWait && sig == s.lastUnchangedSig && s.sameUnchangedCount >= 4 {
		payload := actionPayload{
			Status:       "loop_guard",
			Reason:       fmt.Sprintf("blocked repeating the exact same ineffective action %q %d times in a row", sig, s.sameUnchangedCount),
			Hint:         "Re-inspect the screen using desktop_state (consider grid=true or crop_x/y/w/h) and try different coordinates or another approach.",
			CoordScale:   string(s.cfg.CoordScale),
			Cursor:       cur,
			ActiveWindow: win,
		}
		s.writeAudit("desktop_action", in, payload, start)
		return buildToolResult(payload, nil, false), nil, nil
	}

	preFrame, err := s.deps.Env.CapturePrimary()
	if err != nil {
		return nil, nil, fmt.Errorf("capture pre-action frame: %w", err)
	}

	// Create per-action cancellable context wired to emergency stop latch.
	actCtx, actCancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(s.cfg.ActionTimeout, func() {
		actCancel(context.DeadlineExceeded)
	})
	defer timer.Stop()

	s.haltMu.Lock()
	if s.halted {
		reason := s.haltReason
		s.haltMu.Unlock()
		actCancel(nil)
		payload := actionPayload{
			Status:     "halted",
			Reason:     fmt.Sprintf("EMERGENCY STOP ACTIVE (%s). Stop all actions and report to the user.", reason),
			CoordScale: string(s.cfg.CoordScale),
		}
		s.writeAudit("desktop_action", in, payload, start)
		return buildToolResult(payload, nil, true), nil, nil
	}
	s.activeCancel = actCancel
	s.haltMu.Unlock()

	defer func() {
		s.haltMu.Lock()
		s.activeCancel = nil
		s.haltMu.Unlock()
		actCancel(nil)
	}()

	if err := runtime.ExecuteAction(actCtx, s.deps.Backend, s.deps.Text, act, mon, win); err != nil {
		if halted, reason := s.IsHalted(); halted || errors.Is(context.Cause(actCtx), runtime.ErrEmergencyStop) {
			payload := actionPayload{
				Status:     "halted",
				Reason:     fmt.Sprintf("EMERGENCY STOP TRIGGERED during execution (%s). Stop all actions and report to the user.", reason),
				CoordScale: string(s.cfg.CoordScale),
			}
			s.writeAudit("desktop_action", in, payload, start)
			return buildToolResult(payload, nil, true), nil, nil
		}
		return nil, nil, fmt.Errorf("execute %s: %w", act.Type, err)
	}

	var postFrame *image.RGBA
	postWin := win
	payload := actionPayload{
		Status:     "ok",
		CoordScale: string(s.cfg.CoordScale),
	}

	if act.Type == action.ActWait {
		payload.Outcome = "waited"
		postFrame, _ = s.deps.Env.CapturePrimary()
		postWin, _ = s.deps.Env.ActiveWindow()
	} else {
		postCX, postCY, _ := s.deps.Env.CursorPos()
		waitRes, err := s.deps.Waiter.WaitAfterAction(
			actCtx,
			preFrame,
			win,
			act,
			postCX-mon.X,
			postCY-mon.Y,
			func() (*image.RGBA, x11.WindowInfo, error) {
				f, err := s.deps.Env.CapturePrimary()
				if err != nil {
					return nil, x11.WindowInfo{}, err
				}
				w, _ := s.deps.Env.ActiveWindow()
				return f, w, nil
			},
		)
		if err != nil {
			if halted, reason := s.IsHalted(); halted || errors.Is(context.Cause(actCtx), runtime.ErrEmergencyStop) {
				haltPayload := actionPayload{
					Status:     "halted",
					Reason:     fmt.Sprintf("EMERGENCY STOP TRIGGERED during verification (%s). Stop all actions and report to the user.", reason),
					CoordScale: string(s.cfg.CoordScale),
				}
				s.writeAudit("desktop_action", in, haltPayload, start)
				return buildToolResult(haltPayload, nil, true), nil, nil
			}
			return nil, nil, fmt.Errorf("wait after %s: %w", act.Type, err)
		}

		postFrame = waitRes.PostFrame
		postWin = waitRes.PostWindow
		payload.Outcome = string(waitRes.Outcome)
		payload.PrePostRatio = waitRes.PrePostRatio
		payload.WindowChanged = waitRes.WindowChanged
		payload.WaitMs = waitRes.ElapsedMs

		if waitRes.Outcome == runtime.OutcomeUnchanged {
			s.consecutiveUnchanged++
			if sig == s.lastUnchangedSig {
				s.sameUnchangedCount++
			} else {
				s.lastUnchangedSig = sig
				s.sameUnchangedCount = 1
			}
			if s.consecutiveUnchanged >= 2 {
				payload.Hint = fmt.Sprintf(
					"Last %d actions produced no visible UI change. Inspect the screenshot carefully, adjust coordinates (you can call desktop_state with grid=true or crop_x/y/w/h), or try another strategy.",
					s.consecutiveUnchanged,
				)
			}
		} else {
			s.consecutiveUnchanged = 0
			s.lastUnchangedSig = ""
			s.sameUnchangedCount = 0
		}
	}

	endCX, endCY, _ := s.deps.Env.CursorPos()
	payload.Cursor = s.formatCursor(endCX, endCY, mon, encW, encH)
	payload.ActiveWindow = postWin

	includeImg := true
	if in.IncludeScreenshot != nil {
		includeImg = *in.IncludeScreenshot
	}
	useGrid := s.cfg.GridOverlay
	if in.Grid != nil {
		useGrid = *in.Grid
	}

	var imgContent *mcp.ImageContent
	if includeImg && postFrame != nil {
		meta, ic, err := s.prepareScreenshot(postFrame, mon, useGrid, nil, nil, nil, nil, "action")
		if err != nil {
			return nil, nil, err
		}
		payload.Screenshot = meta
		imgContent = ic
	}

	s.writeAudit("desktop_action", in, payload, start)
	return buildToolResult(payload, imgContent, false), nil, nil
}

func (s *Server) prepareScreenshot(
	frame *image.RGBA,
	mon x11.Monitor,
	useGrid bool,
	cropX, cropY, cropW, cropH *float64,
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
		// Zoom small crops up (max 3x, capped at min(MaxImageDim, 768)) so tiny targets are legible.
		zoomTarget := min(s.cfg.MaxImageDim, 768)
		scaled = x11.ZoomToMinMaxDim(workFrame, zoomTarget, 3.0)
	} else {
		scaled = x11.ResizeMaxDim(workFrame, s.cfg.MaxImageDim)
	}
	if useGrid {
		scaled = x11.DrawCoordGrid(scaled, xMin, yMin, xMax, yMax, 10)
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
	s.logMu.Lock()
	defer s.logMu.Unlock()
	if s.logFile == nil {
		return
	}
	entry := auditEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
		Seq:       s.auditSeq.Add(1),
		Tool:      tool,
		Input:     in,
		Result:    res,
		ElapsedMs: time.Since(start).Milliseconds(),
	}
	if b, err := json.Marshal(entry); err == nil {
		_, _ = s.logFile.Write(append(b, '\n'))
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
