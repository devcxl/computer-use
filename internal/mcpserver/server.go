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

	"computer-use/internal/a11y"
	"computer-use/internal/action"
	"computer-use/internal/input"
	"computer-use/internal/ocr"
	"computer-use/internal/runtime"
	"computer-use/internal/uidet"
	"computer-use/internal/x11"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	ImageModeInline = "inline"
	ImageModeFile   = "file"
)

// Config configures the MCP desktop automation server.
type Config struct {
	CoordScale     action.CoordScale // Default: grid_1000
	MaxImageDim    int               // Default: 1024
	ImageFormat    string            // Default: jpeg
	JPEGQuality    int               // Default: 75
	ImageMode      string            // inline (default) | file
	GridOverlay    bool              // Default: false (can also be toggled per-call)
	AutoMarks      bool              // Default: false (if true, full-screen desktop_state also draws Set-of-Mark badges)
	TakeoverThresh int               // Pixels of unexpected pointer movement triggering user_takeover (default 60, <0 disables)
	AutoDenyHigh   bool              // If true, never allow confirm_danger_zone override
	ActionTimeout  time.Duration     // Default: 20s per tool call
	LogDir         string            // Optional directory for session.jsonl & file-mode frames
}

// DefaultConfig returns balanced production defaults tuned for 1080p/2K desktops and external VLM agents.
func DefaultConfig() Config {
	return Config{
		CoordScale:     action.ScaleGrid1000,
		MaxImageDim:    1024,
		ImageFormat:    "jpeg",
		JPEGQuality:    75,
		ImageMode:      ImageModeInline,
		GridOverlay:    false,
		AutoMarks:      false,
		TakeoverThresh: 60,
		ActionTimeout:  20 * time.Second,
	}
}

// Dependencies wires desktop IO, safety gate, post-action waiter, and optional OCR/UIDet/a11y/clipboard into the MCP server.
type Dependencies struct {
	Env       runtime.DesktopEnv
	Backend   input.InputBackend
	Text      input.TextInjector
	Clipboard input.Clipboard // Optional X11 clipboard reader for desktop_state(include_clipboard=true)
	OCR       ocr.Recognizer  // Optional embedded ONNX or HTTP OCR engine
	UIDet     uidet.Detector  // Optional embedded OmniParser ONNX UI icon/control detector
	A11y      a11y.Provider   // Optional Linux AT-SPI2 accessibility tree provider
	Safety    *runtime.SafetyGate
	Waiter    *runtime.Waiter
	Logger    *slog.Logger
}

// StateInput defines parameters for the desktop_state tool.
type StateInput struct {
	IncludeScreenshot *bool    `json:"include_screenshot,omitempty" jsonschema:"Include screenshot image (default true). Set false to inspect active window/cursor/clipboard/UI without image tokens."`
	IncludeOCR        *bool    `json:"include_ocr,omitempty" jsonschema:"Run local OCR and return structured text entries with coordinates in coord_scale. When zoom_*/crop_* is set, runs native-resolution OCR on the cropped region (default false)."`
	IncludeMarks      *bool    `json:"include_marks,omitempty" jsonschema:"Detect clickable targets (AT-SPI2 controls, OCR text, and visual icons/switches), draw Set-of-Mark numbered badges ([1],[2],...) on the screenshot, and return marks with mark_id (defaults to true when zoom_*/crop_* is set, false otherwise)."`
	IncludeUI         *bool    `json:"include_ui,omitempty" jsonschema:"Query Linux AT-SPI2 accessibility tree for the active window to return structured interactive controls with role, checked/expanded state, and current input value (default false)."`
	IncludeClipboard  *bool    `json:"include_clipboard,omitempty" jsonschema:"Read current X11 clipboard text (truncated to 8KB; default false so secrets are not exposed unless explicitly requested)."`
	OCRScope          string   `json:"ocr_scope,omitempty" jsonschema:"OCR capture scope when include_ocr=true on uncropped view: window (default, active window only) or screen (full monitor)."`
	Grid              *bool    `json:"grid,omitempty" jsonschema:"Overlay a coordinate reference grid on the returned screenshot (defaults to server -grid setting)."`
	ZoomX             *float64 `json:"zoom_x,omitempty" jsonschema:"Preferred centered zoom X coordinate in coord_scale (cannot combine with crop_*). Auto-enables Set-of-Mark badges unless include_marks=false."`
	ZoomY             *float64 `json:"zoom_y,omitempty" jsonschema:"Preferred centered zoom Y coordinate in coord_scale (cannot combine with crop_*)."`
	ZoomRadius        *float64 `json:"zoom_radius,omitempty" jsonschema:"Half-size of centered zoom box in coord_scale (default 150 for grid_1000/pixel, 0.15 for normalized_1)."`
	CropX             *float64 `json:"crop_x,omitempty" jsonschema:"Optional exact crop top-left X in coord_scale."`
	CropY             *float64 `json:"crop_y,omitempty" jsonschema:"Optional exact crop top-left Y in coord_scale."`
	CropW             *float64 `json:"crop_w,omitempty" jsonschema:"Optional exact crop width in coord_scale."`
	CropH             *float64 `json:"crop_h,omitempty" jsonschema:"Optional exact crop height in coord_scale."`
}

// SequenceStep defines one atomic action inside desktop_sequence.
type SequenceStep struct {
	Type              string   `json:"type" jsonschema:"Atomic action type: click, double_click, right_click, drag, scroll, key, type, wait, activate, click_text, click_near, wait_for_text, or wait_for_change."`
	MarkID            *int     `json:"mark_id,omitempty" jsonschema:"Target mark ID from the latest desktop_state marks/ui_elements or unchanged nearby_targets (replaces x/y for click, double_click, right_click)."`
	X                 *float64 `json:"x,omitempty" jsonschema:"Target X coordinate in coord_scale."`
	Y                 *float64 `json:"y,omitempty" jsonschema:"Target Y coordinate in coord_scale."`
	EndX              *float64 `json:"end_x,omitempty" jsonschema:"Drag end X coordinate in coord_scale."`
	EndY              *float64 `json:"end_y,omitempty" jsonschema:"Drag end Y coordinate in coord_scale."`
	DX                *int     `json:"dx,omitempty" jsonschema:"Horizontal scroll steps (positive right, negative left)."`
	DY                *int     `json:"dy,omitempty" jsonschema:"Vertical scroll steps (positive down, negative up)."`
	Text              *string  `json:"text,omitempty" jsonschema:"Text for type, click_text, or wait_for_text action."`
	Key               *string  `json:"key,omitempty" jsonschema:"Key combination for key action, e.g. ctrl+c, ctrl+shift+v, enter, esc."`
	DurationMs        *int     `json:"duration_ms,omitempty" jsonschema:"Wait duration in ms for wait action (default 1000, max 10000)."`
	WindowID          *uint32  `json:"window_id,omitempty" jsonschema:"Target window_id from desktop_windows for activate action."`
	App               *string  `json:"app,omitempty" jsonschema:"Target app name, WM_CLASS, or title substring for activate action."`
	Anchor            *string  `json:"anchor,omitempty" jsonschema:"Anchor label text for click_near (e.g. '无限配额' or 'sk-')."`
	Direction         string   `json:"direction,omitempty" jsonschema:"Direction from anchor for click_near: right (default), left, below, or above."`
	Kind              string   `json:"kind,omitempty" jsonschema:"Control kind filter for click_near: any (default), icon, control, a11y, or input."`
	Index             *int     `json:"index,omitempty" jsonschema:"Zero-based nearest target index along direction for click_near (default 0)."`
	MatchMode         string   `json:"match_mode,omitempty" jsonschema:"OCR match mode for click_text/click_near/wait_for_text: contains (default) or exact."`
	Scope             string   `json:"scope,omitempty" jsonschema:"OCR scope for click_text/click_near/wait_for_text: window (default) or screen."`
	Region            string   `json:"region,omitempty" jsonschema:"Optional region filter for click_text/click_near/wait_for_text: top, bottom, left, right, or center."`
	Occurrence        *int     `json:"occurrence,omitempty" jsonschema:"Match index when multiple occurrences exist (0=first, -1=last). Omit to fail safely on ambiguity."`
	OffsetX           *float64 `json:"offset_x,omitempty" jsonschema:"Optional X offset in coord_scale added to matched text center (e.g. click input field beside label)."`
	OffsetY           *float64 `json:"offset_y,omitempty" jsonschema:"Optional Y offset in coord_scale added to matched text center."`
	Button            string   `json:"button,omitempty" jsonschema:"Mouse button for click_text/click_near: left (default), double, or right."`
	TimeoutMs         *int     `json:"timeout_ms,omitempty" jsonschema:"Timeout in ms for wait_for_text/wait_for_change (default 5000, max 30000)."`
	ExpectChange      bool     `json:"expect_change,omitempty" jsonschema:"If true, verify screen or active window changed after this step (up to 600ms) and abort sequence with nearby_targets if unchanged."`
	DelayMs           *int     `json:"delay_ms,omitempty" jsonschema:"Optional delay in ms after this step before the next step (default step_delay_ms, max 5000)."`
	Reason            string   `json:"reason,omitempty" jsonschema:"Brief description of intent for audit logging."`
	ConfirmDangerZone bool     `json:"confirm_danger_zone,omitempty" jsonschema:"Set true only after explicit human confirmation for a danger-zone or high-risk semantic action."`
}

// SequenceInput defines parameters for the desktop_sequence batch tool.
type SequenceInput struct {
	Steps             []SequenceStep `json:"steps" jsonschema:"Ordered list of 1..20 atomic actions to execute consecutively without intermediate screenshots."`
	StepDelayMs       *int           `json:"step_delay_ms,omitempty" jsonschema:"Default delay in ms between consecutive steps (default 60, max 2000)."`
	IncludeScreenshot *bool          `json:"include_screenshot,omitempty" jsonschema:"Include one final screenshot after the entire sequence stabilizes (default true)."`
	Grid              *bool          `json:"grid,omitempty" jsonschema:"Overlay coordinate reference grid on the final screenshot."`
}

// ActionInput defines parameters for the desktop_action tool.
type ActionInput struct {
	Type              string   `json:"type" jsonschema:"Atomic action type: click, double_click, right_click, drag, scroll, key, type, wait, activate, click_text, click_near, wait_for_text, or wait_for_change."`
	MarkID            *int     `json:"mark_id,omitempty" jsonschema:"Target mark ID from the latest desktop_state marks/ui_elements or unchanged nearby_targets (replaces x/y for click, double_click, right_click)."`
	X                 *float64 `json:"x,omitempty" jsonschema:"Target X coordinate in the configured coord_scale."`
	Y                 *float64 `json:"y,omitempty" jsonschema:"Target Y coordinate in the configured coord_scale."`
	EndX              *float64 `json:"end_x,omitempty" jsonschema:"Drag end X coordinate in the configured coord_scale."`
	EndY              *float64 `json:"end_y,omitempty" jsonschema:"Drag end Y coordinate in the configured coord_scale."`
	DX                *int     `json:"dx,omitempty" jsonschema:"Horizontal scroll steps (positive right, negative left)."`
	DY                *int     `json:"dy,omitempty" jsonschema:"Vertical scroll steps (positive down, negative up)."`
	Text              *string  `json:"text,omitempty" jsonschema:"Text for type, click_text, or wait_for_text action."`
	Key               *string  `json:"key,omitempty" jsonschema:"Key combination for key action (e.g. ctrl+c, ctrl+shift+v, enter, esc, page_down)."`
	DurationMs        *int     `json:"duration_ms,omitempty" jsonschema:"Wait duration in milliseconds for wait action (default 1000, max 10000)."`
	WindowID          *uint32  `json:"window_id,omitempty" jsonschema:"Target window_id from desktop_windows for activate action."`
	App               *string  `json:"app,omitempty" jsonschema:"Target app name, WM_CLASS, or title substring for activate action."`
	Anchor            *string  `json:"anchor,omitempty" jsonschema:"Anchor label text for click_near (e.g. '无限配额' or 'sk-')."`
	Direction         string   `json:"direction,omitempty" jsonschema:"Direction from anchor for click_near: right (default), left, below, or above."`
	Kind              string   `json:"kind,omitempty" jsonschema:"Control kind filter for click_near: any (default), icon, control, a11y, or input."`
	Index             *int     `json:"index,omitempty" jsonschema:"Zero-based nearest target index along direction for click_near (default 0)."`
	MatchMode         string   `json:"match_mode,omitempty" jsonschema:"OCR match mode for click_text/click_near/wait_for_text: contains (default) or exact."`
	Scope             string   `json:"scope,omitempty" jsonschema:"OCR scope for click_text/click_near/wait_for_text: window (default) or screen."`
	Region            string   `json:"region,omitempty" jsonschema:"Optional region filter for click_text/click_near/wait_for_text: top, bottom, left, right, or center."`
	Occurrence        *int     `json:"occurrence,omitempty" jsonschema:"Match index when multiple occurrences exist (0=first, -1=last). Omit to fail safely on ambiguity."`
	OffsetX           *float64 `json:"offset_x,omitempty" jsonschema:"Optional X offset in coord_scale added to matched text center."`
	OffsetY           *float64 `json:"offset_y,omitempty" jsonschema:"Optional Y offset in coord_scale added to matched text center."`
	Button            string   `json:"button,omitempty" jsonschema:"Mouse button for click_text/click_near: left (default), double, or right."`
	TimeoutMs         *int     `json:"timeout_ms,omitempty" jsonschema:"Timeout in ms for wait_for_text/wait_for_change (default 5000, max 30000)."`
	Reason            string   `json:"reason,omitempty" jsonschema:"Brief description of intent for audit logging."`
	IncludeScreenshot *bool    `json:"include_screenshot,omitempty" jsonschema:"Include post-action screenshot after UI stabilizes (default true)."`
	Grid              *bool    `json:"grid,omitempty" jsonschema:"Overlay coordinate reference grid on the post-action screenshot."`
	ConfirmDangerZone bool     `json:"confirm_danger_zone,omitempty" jsonschema:"Set true only after explicit human confirmation for a danger-zone or high-risk semantic action (never bypasses blocked key combos)."`
}

// WindowsInput defines parameters for the desktop_windows tool.
type WindowsInput struct {
	Query *string `json:"query,omitempty" jsonschema:"Optional case-insensitive filter matched against title, wm_class, or wm_instance."`
}

type windowEntry struct {
	x11.AppWindow
	CoordBounds *windowBoundsMeta `json:"coord_bounds,omitempty"`
}

type windowsPayload struct {
	Halted       bool           `json:"halted"`
	HaltReason   string         `json:"halt_reason,omitempty"`
	CoordScale   string         `json:"coord_scale"`
	ActiveWindow x11.WindowInfo `json:"active_window"`
	Count        int            `json:"count"`
	Windows      []windowEntry  `json:"windows"`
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

type windowBoundsMeta struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type statePayload struct {
	Halted             bool              `json:"halted"`
	HaltReason         string            `json:"halt_reason,omitempty"`
	CoordScale         string            `json:"coord_scale"`
	Monitor            x11.Monitor       `json:"monitor"`
	Cursor             cursorMeta        `json:"cursor"`
	ActiveWindow       x11.WindowInfo    `json:"active_window"`
	ActiveWindowBounds *windowBoundsMeta `json:"active_window_bounds,omitempty"`
	Screenshot         *screenshotMeta   `json:"screenshot,omitempty"`
	OCR                []ocrTextEntry    `json:"ocr,omitempty"`
	OCRScope           string            `json:"ocr_scope,omitempty"`
	Marks              []uiMarkEntry     `json:"marks,omitempty"`
	UIElements         []uiMarkEntry     `json:"ui_elements,omitempty"`
	Clipboard          *string           `json:"clipboard,omitempty"`
}

type actionPayload struct {
	Status             string            `json:"status"` // ok | blocked | needs_confirmation | loop_guard | not_found | ambiguous | halted
	Outcome            string            `json:"outcome,omitempty"`
	Reason             string            `json:"reason,omitempty"`
	Hint               string            `json:"hint,omitempty"`
	CoordScale         string            `json:"coord_scale"`
	PrePostRatio       float64           `json:"pre_post_ratio,omitempty"`
	WindowChanged      bool              `json:"window_changed,omitempty"`
	WaitMs             int64             `json:"wait_ms,omitempty"`
	Cursor             cursorMeta        `json:"cursor"`
	ActiveWindow       x11.WindowInfo    `json:"active_window"`
	ActiveWindowBounds *windowBoundsMeta `json:"active_window_bounds,omitempty"`
	OCR                *ocrLocateInfo    `json:"ocr,omitempty"`
	NearbyTargets      []uiMarkEntry     `json:"nearby_targets,omitempty"`
	Screenshot         *screenshotMeta   `json:"screenshot,omitempty"`
}

type sequenceStepResult struct {
	Index  int            `json:"index"`
	Action string         `json:"action"`
	Status string         `json:"status"` // ok | blocked | needs_confirmation | not_found | ambiguous | halted | error
	Reason string         `json:"reason,omitempty"`
	OCR    *ocrLocateInfo `json:"ocr,omitempty"`
}

type sequencePayload struct {
	Status             string               `json:"status"` // ok | blocked | needs_confirmation | not_found | ambiguous | stale_target | unchanged | user_takeover | halted
	Outcome            string               `json:"outcome,omitempty"`
	Reason             string               `json:"reason,omitempty"`
	Hint               string               `json:"hint,omitempty"`
	CoordScale         string               `json:"coord_scale"`
	CompletedSteps     int                  `json:"completed_steps"`
	TotalSteps         int                  `json:"total_steps"`
	StepResults        []sequenceStepResult `json:"step_results"`
	PrePostRatio       float64              `json:"pre_post_ratio,omitempty"`
	WindowChanged      bool                 `json:"window_changed,omitempty"`
	WaitMs             int64                `json:"wait_ms,omitempty"`
	Cursor             cursorMeta           `json:"cursor"`
	ActiveWindow       x11.WindowInfo       `json:"active_window"`
	ActiveWindowBounds *windowBoundsMeta    `json:"active_window_bounds,omitempty"`
	NearbyTargets      []uiMarkEntry        `json:"nearby_targets,omitempty"`
	Screenshot         *screenshotMeta      `json:"screenshot,omitempty"`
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

	// Loop-guard counters & cached Set-of-Mark targets (protected by execMu).
	consecutiveUnchanged int
	lastUnchangedSig     string
	sameUnchangedCount   int
	lastMarks            map[int]cachedMark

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
	if cfg.TakeoverThresh == 0 {
		cfg.TakeoverThresh = def.TakeoverThresh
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
	ocrHint := ""
	if s.deps.OCR != nil || s.deps.A11y != nil {
		ocrHint = "(5) Semantic locating is enabled: prefer click_text, click_near (e.g. click switch/icon right of a label without zooming), wait_for_text, and wait_for_change inside desktop_sequence; pass include_ocr=true, include_marks=true (full-screen icon/button Set-of-Mark), or include_ui=true (switch/input state) on desktop_state. "
	}
	return fmt.Sprintf(
		"Controls the local Linux X11 primary monitor (%dx%d). Coordinate scale: %s (%s). "+
			"Efficiency rules: (1) Call desktop_state once at the start; do NOT call desktop_state again right after desktop_action or desktop_sequence because they already return the updated screenshot. "+
			"(2) Prefer desktop_sequence to batch deterministic multi-step actions (use expect_change=true on critical submit/navigation steps so the sequence aborts safely if a click misses). "+
			"(3) For unlabeled icons/switches next to labels, use click_near(anchor, direction, kind) directly; otherwise call desktop_state(zoom_x, zoom_y) or include_marks=true to get numbered Set-of-Mark badges and click via mark_id. If a click returns unchanged with nearby_targets, click the matching mark_id without zooming. "+
			"(4) Use desktop_windows + activate to focus apps; transfer secrets via key ctrl+v rather than reading into context (use include_clipboard=true only when needed). If status=user_takeover, pause and let the user finish or re-observe. "+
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

	destructive := true
	mcp.AddTool(s.mcpSrv, &mcp.Tool{
		Name: "desktop_action",
		Description: fmt.Sprintf(
			"Execute one atomic X11 desktop action (click, double_click, right_click, drag, scroll, key, type, wait, activate, click_text, click_near, wait_for_text, wait_for_change), "+
				"wait for UI stability, and return verification outcome plus updated screenshot. "+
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
			"Execute a batch of 1..20 atomic X11 actions consecutively in ONE round-trip (click/mark_id, click_text, click_near, wait_for_text, wait_for_change, type, key, activate, scroll, drag, wait) "+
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
	s.execMu.Lock()
	defer s.execMu.Unlock()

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

func (s *Server) executeAction(ctx context.Context, act action.Action, mon x11.Monitor, win x11.WindowInfo) error {
	if act.Type == action.ActActivate {
		return s.activateWindow(act)
	}
	return runtime.ExecuteAction(ctx, s.deps.Backend, s.deps.Text, act, mon, win)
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

	includeImg := true
	if in.IncludeScreenshot != nil {
		includeImg = *in.IncludeScreenshot
	}
	includeOCR := in.IncludeOCR != nil && *in.IncludeOCR
	includeUI := in.IncludeUI != nil && *in.IncludeUI
	includeClipboard := in.IncludeClipboard != nil && *in.IncludeClipboard
	useGrid := s.cfg.GridOverlay
	if in.Grid != nil {
		useGrid = *in.Grid
	}

	// Resolve optional centered zoom into crop_x/y/w/h before capturing.
	cropX, cropY, cropW, cropH, err := s.resolveCropOrZoom(in, encW, encH)
	if err != nil {
		return nil, nil, err
	}
	hasCrop := cropX != nil || cropY != nil || cropW != nil || cropH != nil

	// Auto-enable Set-of-Mark numbered badges on zoomed/cropped views (or full-screen if AutoMarks is configured).
	includeMarks := hasCrop || s.cfg.AutoMarks
	if in.IncludeMarks != nil {
		includeMarks = *in.IncludeMarks
	}

	// Run independent X11 queries concurrently (xgb.Conn is goroutine-safe).
	var (
		cx, cy    int
		cursorErr error
		win       x11.WindowInfo
		winErr    error
		frame     *image.RGBA
		capErr    error
		wg        sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		cx, cy, cursorErr = s.deps.Env.CursorPos()
	}()
	go func() {
		defer wg.Done()
		win, winErr = s.deps.Env.ActiveWindow()
	}()
	if includeImg || includeOCR || includeMarks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			frame, capErr = s.deps.Env.CapturePrimary()
		}()
	}
	wg.Wait()

	if cursorErr != nil {
		return nil, nil, fmt.Errorf("query cursor: %w", cursorErr)
	}
	if winErr != nil {
		s.deps.Logger.Warn("active window query failed", "err", winErr)
	}
	if capErr != nil {
		return nil, nil, fmt.Errorf("capture screen: %w", capErr)
	}

	payload := statePayload{
		Halted:             halted,
		HaltReason:         haltReason,
		CoordScale:         string(s.cfg.CoordScale),
		Monitor:            mon,
		Cursor:             s.formatCursor(cx, cy, mon, encW, encH),
		ActiveWindow:       win,
		ActiveWindowBounds: s.formatWindowBounds(win.Bounds, mon, encW, encH),
	}

	// Resolve pixel crop rect in frame coordinates when zoom/crop is active.
	var cropRect image.Rectangle
	if hasCrop && frame != nil {
		cr, cerr := s.computeCropPixelRect(frame, encW, encH, cropX, cropY, cropW, cropH)
		if cerr != nil {
			return nil, nil, cerr
		}
		cropRect = cr
	}

	var cropOCRScan *ocrScanResult
	if includeOCR {
		var (
			scan ocrScanResult
			oerr error
		)
		if hasCrop && !cropRect.Empty() {
			// Run native-resolution OCR on the zoomed/cropped region instead of downscaled full screen.
			scan, oerr = s.runOCRInRect(ctx, frame, cropRect, mon, 0)
			if oerr == nil {
				cropOCRScan = &scan
			}
		} else {
			scan, oerr = s.runOCR(ctx, frame, mon, win, in.OCRScope)
		}
		if oerr != nil {
			return nil, nil, oerr
		}
		payload.OCR = s.formatOCRItems(scan, mon, encW, encH)
		payload.OCRScope = scan.Scope
	}

	var overlayMarks []x11.OverlayMark
	if includeMarks && frame != nil {
		targetRect := frame.Bounds()
		maxM := 45
		if hasCrop && !cropRect.Empty() {
			targetRect = cropRect
			maxM = 28
		}
		entries, overlays, cache := s.buildRegionMarks(ctx, frame, targetRect, mon, win, encW, encH, cropOCRScan, nil, maxM)
		if len(entries) > 0 {
			payload.Marks = entries
			overlayMarks = overlays
			s.lastMarks = cache
		}
	}

	if includeUI {
		uiElems, uiCache, uerr := s.buildWindowUIElements(ctx, frame, mon, win, encW, encH)
		if uerr != nil {
			s.deps.Logger.Warn("AT-SPI2 UI query failed", "err", uerr)
		} else if len(uiElems) > 0 {
			payload.UIElements = uiElems
			if len(overlayMarks) == 0 && len(uiCache) > 0 {
				s.lastMarks = uiCache
			}
		}
	}

	if includeClipboard {
		if s.deps.Clipboard == nil {
			return nil, nil, fmt.Errorf("clipboard reader is not configured in this server")
		}
		clipText, _, cerr := s.deps.Clipboard.Read(ctx)
		if cerr != nil {
			return nil, nil, fmt.Errorf("read clipboard: %w", cerr)
		}
		trunc := truncateClipboard(clipText, 8192)
		payload.Clipboard = &trunc
	}

	var imgContent *mcp.ImageContent
	if includeImg {
		meta, ic, err := s.prepareScreenshotWithMarks(frame, mon, useGrid, cropX, cropY, cropW, cropH, overlayMarks, "state")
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

	act, err := s.buildNormalizedAction(action.Action{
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
		WindowID:   in.WindowID,
		App:        in.App,
		Anchor:     in.Anchor,
		Direction:  in.Direction,
		Kind:       in.Kind,
		Index:      in.Index,
		MatchMode:  in.MatchMode,
		Scope:      in.Scope,
		Region:     in.Region,
		Occurrence: in.Occurrence,
		OffsetX:    in.OffsetX,
		OffsetY:    in.OffsetY,
		Button:     in.Button,
		TimeoutMs:  in.TimeoutMs,
		Reason:     in.Reason,
	}, in.MarkID, encW, encH)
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
	actTimeout := s.cfg.ActionTimeout
	if (act.Type == action.ActWaitForText || act.Type == action.ActWaitForChange) && act.TimeoutMs != nil {
		if need := time.Duration(*act.TimeoutMs)*time.Millisecond + 3*time.Second; need > actTimeout {
			actTimeout = need
		}
	}
	actCtx, actCancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(actTimeout, func() {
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

	var postFrame *image.RGBA
	postWin := win
	payload := actionPayload{
		Status:     "ok",
		CoordScale: string(s.cfg.CoordScale),
	}

	includeImg := true
	if in.IncludeScreenshot != nil {
		includeImg = *in.IncludeScreenshot
	}
	useGrid := s.cfg.GridOverlay
	if in.Grid != nil {
		useGrid = *in.Grid
	}

	if in.MarkID != nil {
		if cm, ok := s.lastMarks[*in.MarkID]; ok {
			if stale, staleReason := isMarkStale(preFrame, win, cm); stale {
				px, py := action.NormToScreen(cm.nx, cm.ny, mon.X, mon.Y, mon.Width, mon.Height)
				payload.Status = "stale_target"
				payload.Reason = staleReason
				payload.Hint = "Target area changed since mark_id was captured. Inspect nearby_targets or the fresh screenshot before clicking."
				payload.Cursor = cur
				payload.ActiveWindow = win
				payload.ActiveWindowBounds = s.formatWindowBounds(win.Bounds, mon, encW, encH)
				payload.NearbyTargets = s.detectNearbyTargets(actCtx, preFrame, px-mon.X, py-mon.Y, mon, win, encW, encH)
				var imgContent *mcp.ImageContent
				if includeImg && preFrame != nil {
					if meta, ic, perr := s.prepareScreenshot(preFrame, mon, useGrid, nil, nil, nil, nil, "action"); perr == nil {
						payload.Screenshot = meta
						imgContent = ic
					}
				}
				s.writeAudit("desktop_action", in, payload, start)
				return buildToolResult(payload, imgContent, false), nil, nil
			}
		}
	}

	if act.Type == action.ActWaitForChange {
		initPt := image.Pt(cx, cy)
		changed, takeoverReason, lastFrame, lastWin, elapsedMs, err := s.executeWaitForChange(actCtx, preFrame, act, mon, win, &initPt)
		if err != nil {
			if halted, reason := s.IsHalted(); halted || errors.Is(context.Cause(actCtx), runtime.ErrEmergencyStop) {
				haltPayload := actionPayload{
					Status:     "halted",
					Reason:     fmt.Sprintf("EMERGENCY STOP TRIGGERED during wait_for_change (%s). Stop all actions and report to the user.", reason),
					CoordScale: string(s.cfg.CoordScale),
				}
				s.writeAudit("desktop_action", in, haltPayload, start)
				return buildToolResult(haltPayload, nil, true), nil, nil
			}
			return nil, nil, fmt.Errorf("wait_for_change: %w", err)
		}
		postFrame = lastFrame
		postWin = lastWin
		payload.WaitMs = elapsedMs
		if takeoverReason != "" {
			payload.Status = "user_takeover"
			payload.Outcome = "takeover"
			payload.Reason = takeoverReason
			payload.Hint = "The human user moved the pointer. Pause automation and re-observe before continuing."
		} else if changed {
			payload.Outcome = "changed"
			s.consecutiveUnchanged = 0
			s.lastUnchangedSig = ""
			s.sameUnchangedCount = 0
		} else {
			payload.Outcome = "timeout"
			payload.Hint = "No visible screen or window change occurred before timeout."
		}
	} else if act.Type == action.ActWaitForText {
		matched, ocrInfo, lastFrame, lastWin, elapsedMs, err := s.executeWaitForText(actCtx, preFrame, act, mon, win, encW, encH)
		if err != nil {
			if halted, reason := s.IsHalted(); halted || errors.Is(context.Cause(actCtx), runtime.ErrEmergencyStop) {
				haltPayload := actionPayload{
					Status:     "halted",
					Reason:     fmt.Sprintf("EMERGENCY STOP TRIGGERED during wait_for_text (%s). Stop all actions and report to the user.", reason),
					CoordScale: string(s.cfg.CoordScale),
				}
				s.writeAudit("desktop_action", in, haltPayload, start)
				return buildToolResult(haltPayload, nil, true), nil, nil
			}
			return nil, nil, fmt.Errorf("wait_for_text: %w", err)
		}
		postFrame = lastFrame
		postWin = lastWin
		payload.OCR = ocrInfo
		payload.WaitMs = elapsedMs
		if matched {
			payload.Outcome = "matched"
			s.consecutiveUnchanged = 0
			s.lastUnchangedSig = ""
			s.sameUnchangedCount = 0
		} else {
			payload.Status = "not_found"
			payload.Outcome = "timeout"
			payload.Reason = fmt.Sprintf("timed out waiting for text %q after %d ms", *act.Text, elapsedMs)
			payload.Hint = "Target text did not appear before timeout. Inspect the screenshot to verify current UI state."
		}
	} else {
		execAct := act
		if act.Type == action.ActClickText || act.Type == action.ActClickNear {
			var (
				resolved  action.Action
				ocrInfo   *ocrLocateInfo
				nearCands []uiMarkEntry
				locStatus string
				locReason string
				locHint   string
				locErr    error
			)
			if act.Type == action.ActClickNear {
				resolved, ocrInfo, nearCands, locStatus, locReason, locHint, locErr = s.resolveClickNear(actCtx, preFrame, act, mon, win, encW, encH)
			} else {
				resolved, ocrInfo, locStatus, locReason, locHint, locErr = s.resolveClickText(actCtx, preFrame, act, mon, win, encW, encH)
			}
			if locErr != nil {
				return nil, nil, fmt.Errorf("%s locate: %w", act.Type, locErr)
			}
			payload.OCR = ocrInfo
			if locStatus != "ok" {
				payload.Status = locStatus
				payload.Reason = locReason
				payload.Hint = locHint
				payload.NearbyTargets = nearCands
				payload.Cursor = cur
				payload.ActiveWindow = win
				payload.ActiveWindowBounds = s.formatWindowBounds(win.Bounds, mon, encW, encH)
				var imgContent *mcp.ImageContent
				if includeImg && preFrame != nil {
					if meta, ic, perr := s.prepareScreenshot(preFrame, mon, useGrid, nil, nil, nil, nil, "action"); perr == nil {
						payload.Screenshot = meta
						imgContent = ic
					}
				}
				s.writeAudit("desktop_action", in, payload, start)
				return buildToolResult(payload, imgContent, false), nil, nil
			}
			// Always gate the resolved coordinates through SafetyGate before clicking.
			resolvedGate := s.deps.Safety.Evaluate(resolved)
			switch resolvedGate.Verdict {
			case runtime.VerdictBlock:
				payload.Status = "blocked"
				payload.Reason = resolvedGate.Reason
				payload.Hint = "Resolved target is blocked by safety policy."
				payload.Cursor = cur
				payload.ActiveWindow = win
				payload.ActiveWindowBounds = s.formatWindowBounds(win.Bounds, mon, encW, encH)
				s.writeAudit("desktop_action", in, payload, start)
				return buildToolResult(payload, nil, false), nil, nil
			case runtime.VerdictConfirm:
				if s.cfg.AutoDenyHigh {
					payload.Status = "blocked"
					payload.Reason = "resolved target auto-denied: " + resolvedGate.Reason
					payload.Cursor = cur
					payload.ActiveWindow = win
					payload.ActiveWindowBounds = s.formatWindowBounds(win.Bounds, mon, encW, encH)
					s.writeAudit("desktop_action", in, payload, start)
					return buildToolResult(payload, nil, false), nil, nil
				}
				if !in.ConfirmDangerZone {
					payload.Status = "needs_confirmation"
					payload.Reason = resolvedGate.Reason
					payload.Hint = "Resolved target landed in a danger zone. Ask the human user for explicit confirmation before retrying with confirm_danger_zone=true."
					payload.Cursor = cur
					payload.ActiveWindow = win
					payload.ActiveWindowBounds = s.formatWindowBounds(win.Bounds, mon, encW, encH)
					s.writeAudit("desktop_action", in, payload, start)
					return buildToolResult(payload, nil, false), nil, nil
				}
			}
			execAct = resolved
		}

		if err := s.executeAction(actCtx, execAct, mon, win); err != nil {
			if halted, reason := s.IsHalted(); halted || errors.Is(context.Cause(actCtx), runtime.ErrEmergencyStop) {
				haltPayload := actionPayload{
					Status:     "halted",
					Reason:     fmt.Sprintf("EMERGENCY STOP TRIGGERED during execution (%s). Stop all actions and report to the user.", reason),
					CoordScale: string(s.cfg.CoordScale),
				}
				s.writeAudit("desktop_action", in, haltPayload, start)
				return buildToolResult(haltPayload, nil, true), nil, nil
			}
			return nil, nil, fmt.Errorf("execute %s: %w", execAct.Type, err)
		}

		if execAct.Type == action.ActWait {
			payload.Outcome = "waited"
			postFrame, _ = s.deps.Env.CapturePrimary()
			postWin, _ = s.deps.Env.ActiveWindow()
		} else {
			postCX, postCY, _ := s.deps.Env.CursorPos()
			waitRes, err := s.deps.Waiter.WaitAfterAction(
				actCtx,
				preFrame,
				win,
				execAct,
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
				return nil, nil, fmt.Errorf("wait after %s: %w", execAct.Type, err)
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
				// Safe miss recovery: when a click produced no visible UI change, scan nearby
				// clickable controls around the click point so the model can click mark_id directly without zooming.
				if !waitRes.WindowChanged && postFrame != nil && execAct.X != nil && execAct.Y != nil &&
					(execAct.Type == action.ActClick || execAct.Type == action.ActDoubleClick || execAct.Type == action.ActRightClick) {
					px, py := action.NormToScreen(*execAct.X, *execAct.Y, mon.X, mon.Y, mon.Width, mon.Height)
					nearby := s.detectNearbyTargets(actCtx, postFrame, px-mon.X, py-mon.Y, mon, postWin, encW, encH)
					if len(nearby) > 0 {
						payload.NearbyTargets = nearby
						payload.Hint = "Click produced no visible UI change. Check nearby_targets around the clicked point and retry directly using mark_id (no zoom needed)."
					}
				}
				if payload.Hint == "" && s.consecutiveUnchanged >= 2 {
					payload.Hint = fmt.Sprintf(
						"Last %d actions produced no visible UI change. Inspect the screenshot carefully, adjust coordinates (you can call desktop_state with zoom_x/zoom_y for auto Set-of-Mark badges), or try another strategy.",
						s.consecutiveUnchanged,
					)
				}
			} else {
				s.consecutiveUnchanged = 0
				s.lastUnchangedSig = ""
				s.sameUnchangedCount = 0
			}
		}
	}

	endCX, endCY, _ := s.deps.Env.CursorPos()
	payload.Cursor = s.formatCursor(endCX, endCY, mon, encW, encH)
	payload.ActiveWindow = postWin
	payload.ActiveWindowBounds = s.formatWindowBounds(postWin.Bounds, mon, encW, encH)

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

func (s *Server) handleSequence(ctx context.Context, _ *mcp.CallToolRequest, in SequenceInput) (*mcp.CallToolResult, any, error) {
	start := time.Now()
	s.execMu.Lock()
	defer s.execMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if len(in.Steps) == 0 {
		return nil, nil, fmt.Errorf("desktop_sequence requires at least 1 step")
	}
	if len(in.Steps) > 20 {
		return nil, nil, fmt.Errorf("desktop_sequence supports at most 20 steps, got %d", len(in.Steps))
	}

	if halted, reason := s.IsHalted(); halted {
		msg := fmt.Sprintf("EMERGENCY STOP ACTIVE (%s). Desktop control is permanently locked for this session; stop all actions and report to the user.", reason)
		payload := sequencePayload{
			Status:     "halted",
			Reason:     msg,
			CoordScale: string(s.cfg.CoordScale),
			TotalSteps: len(in.Steps),
		}
		s.writeAudit("desktop_sequence", in, payload, start)
		return buildToolResult(payload, nil, true), nil, nil
	}

	defaultStepDelay := 60 * time.Millisecond
	if in.StepDelayMs != nil {
		if *in.StepDelayMs < 0 || *in.StepDelayMs > 2000 {
			return nil, nil, fmt.Errorf("step_delay_ms must be in [0, 2000], got %d", *in.StepDelayMs)
		}
		defaultStepDelay = time.Duration(*in.StepDelayMs) * time.Millisecond
	}

	mon := s.deps.Env.PrimaryMonitor()
	encW, encH := x11.ScaledSize(mon.Width, mon.Height, s.cfg.MaxImageDim)

	// Pre-validate and normalize every step before executing anything.
	normalized := make([]action.Action, len(in.Steps))
	for i, st := range in.Steps {
		if st.DelayMs != nil && (*st.DelayMs < 0 || *st.DelayMs > 5000) {
			return nil, nil, fmt.Errorf("step %d delay_ms must be in [0, 5000], got %d", i, *st.DelayMs)
		}
		act, err := s.buildNormalizedAction(action.Action{
			Type:       action.ActionType(st.Type),
			X:          st.X,
			Y:          st.Y,
			EndX:       st.EndX,
			EndY:       st.EndY,
			DX:         st.DX,
			DY:         st.DY,
			Text:       st.Text,
			Key:        st.Key,
			DurationMs: st.DurationMs,
			WindowID:   st.WindowID,
			App:        st.App,
			Anchor:     st.Anchor,
			Direction:  st.Direction,
			Kind:       st.Kind,
			Index:      st.Index,
			MatchMode:  st.MatchMode,
			Scope:      st.Scope,
			Region:     st.Region,
			Occurrence: st.Occurrence,
			OffsetX:    st.OffsetX,
			OffsetY:    st.OffsetY,
			Button:     st.Button,
			TimeoutMs:  st.TimeoutMs,
			Reason:     st.Reason,
		}, st.MarkID, encW, encH)
		if err != nil {
			return nil, nil, fmt.Errorf("step %d invalid: %w", i, err)
		}
		normalized[i] = act
	}

	// Capture initial cursor, window, and preFrame concurrently.
	var (
		cx, cy    int
		cursorErr error
		preWin    x11.WindowInfo
		preFrame  *image.RGBA
		capErr    error
		wg        sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		cx, cy, cursorErr = s.deps.Env.CursorPos()
	}()
	go func() {
		defer wg.Done()
		preWin, _ = s.deps.Env.ActiveWindow()
	}()
	go func() {
		defer wg.Done()
		preFrame, capErr = s.deps.Env.CapturePrimary()
	}()
	wg.Wait()

	if cursorErr != nil {
		return nil, nil, fmt.Errorf("query cursor: %w", cursorErr)
	}
	if capErr != nil {
		return nil, nil, fmt.Errorf("capture pre-sequence frame: %w", capErr)
	}
	if err := s.deps.Safety.CheckFailSafe(cx, cy, mon); err != nil {
		s.TriggerEmergencyStop(err.Error())
		payload := sequencePayload{
			Status:     "halted",
			Reason:     fmt.Sprintf("EMERGENCY STOP ACTIVE (%v). Stop all actions and report to the user.", err),
			CoordScale: string(s.cfg.CoordScale),
			TotalSteps: len(in.Steps),
			Cursor:     s.formatCursor(cx, cy, mon, encW, encH),
		}
		s.writeAudit("desktop_sequence", in, payload, start)
		return buildToolResult(payload, nil, true), nil, nil
	}

	seqTimeout := max(s.cfg.ActionTimeout, time.Duration(len(in.Steps))*5*time.Second)
	for _, a := range normalized {
		if (a.Type == action.ActWaitForText || a.Type == action.ActWaitForChange) && a.TimeoutMs != nil {
			seqTimeout += time.Duration(*a.TimeoutMs) * time.Millisecond
		}
	}
	if seqTimeout > 90*time.Second {
		seqTimeout = 90 * time.Second
	}
	actCtx, actCancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(seqTimeout, func() {
		actCancel(context.DeadlineExceeded)
	})
	defer timer.Stop()

	s.haltMu.Lock()
	if s.halted {
		reason := s.haltReason
		s.haltMu.Unlock()
		actCancel(nil)
		payload := sequencePayload{
			Status:     "halted",
			Reason:     fmt.Sprintf("EMERGENCY STOP ACTIVE (%s). Stop all actions and report to the user.", reason),
			CoordScale: string(s.cfg.CoordScale),
			TotalSteps: len(in.Steps),
		}
		s.writeAudit("desktop_sequence", in, payload, start)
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

	results := make([]sequenceStepResult, 0, len(normalized))
	payload := sequencePayload{
		Status:     "ok",
		CoordScale: string(s.cfg.CoordScale),
		TotalSteps: len(normalized),
	}

	curWin := preWin
	var lastExecuted action.Action
	var lastStepFrame *image.RGBA
	var botCursor *image.Point
	hasExecuted := false

	for i, act := range normalized {
		if halted, reason := s.IsHalted(); halted {
			payload.Status = "halted"
			payload.Reason = fmt.Sprintf("EMERGENCY STOP ACTIVE at step %d (%s). Stop all actions and report to the user.", i, reason)
			results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "halted", Reason: reason})
			break
		}
		if curCX, curCY, err := s.deps.Env.CursorPos(); err == nil {
			if err := s.deps.Safety.CheckFailSafe(curCX, curCY, mon); err != nil {
				s.TriggerEmergencyStop(err.Error())
				payload.Status = "halted"
				payload.Reason = fmt.Sprintf("EMERGENCY STOP ACTIVE at step %d (%v). Stop all actions and report to the user.", i, err)
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "halted", Reason: err.Error()})
				break
			}
			// Soft physical user takeover check: if user dragged pointer away from our last automated position.
			if botCursor != nil && s.cfg.TakeoverThresh > 0 {
				if reason := checkTakeoverDelta(curCX, curCY, *botCursor, s.cfg.TakeoverThresh); reason != "" {
					payload.Status = "user_takeover"
					payload.Outcome = "takeover"
					payload.Reason = fmt.Sprintf("step %d aborted: %s", i, reason)
					payload.Hint = "Human user took over the mouse. Pause and re-observe before continuing."
					results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "user_takeover", Reason: reason})
					goto finalize
				}
			}
		}

		// Local pixel fingerprint stale check for mark_id steps.
		if in.Steps[i].MarkID != nil {
			if cm, ok := s.lastMarks[*in.Steps[i].MarkID]; ok {
				checkFrame := preFrame
				if i > 0 {
					if f, ferr := s.deps.Env.CapturePrimary(); ferr == nil {
						checkFrame = f
					}
					if w, werr := s.deps.Env.ActiveWindow(); werr == nil {
						curWin = w
					}
				}
				if stale, staleReason := isMarkStale(checkFrame, curWin, cm); stale {
					px, py := action.NormToScreen(cm.nx, cm.ny, mon.X, mon.Y, mon.Width, mon.Height)
					payload.Status = "stale_target"
					payload.Reason = fmt.Sprintf("step %d stale_target: %s", i, staleReason)
					payload.Hint = "Target area changed since mark_id was captured. Inspect nearby_targets or screenshot before retrying."
					payload.NearbyTargets = s.detectNearbyTargets(actCtx, checkFrame, px-mon.X, py-mon.Y, mon, curWin, encW, encH)
					lastStepFrame = checkFrame
					results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "stale_target", Reason: staleReason})
					goto finalize
				}
			}
		}

		if act.Type == action.ActWaitForChange {
			stepFrame := preFrame
			if i > 0 {
				if f, ferr := s.deps.Env.CapturePrimary(); ferr == nil {
					stepFrame = f
				}
				if w, werr := s.deps.Env.ActiveWindow(); werr == nil {
					curWin = w
				}
			}
			changed, takeoverReason, lastFrame, lastWin, elapsedMs, err := s.executeWaitForChange(actCtx, stepFrame, act, mon, curWin, botCursor)
			if err != nil {
				if halted, reason := s.IsHalted(); halted || errors.Is(context.Cause(actCtx), runtime.ErrEmergencyStop) {
					payload.Status = "halted"
					payload.Reason = fmt.Sprintf("EMERGENCY STOP TRIGGERED at step %d (%s). Stop all actions and report to the user.", i, reason)
					results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "halted", Reason: reason})
					break
				}
				return nil, nil, fmt.Errorf("execute sequence step %d (wait_for_change): %w", i, err)
			}
			curWin = lastWin
			lastStepFrame = lastFrame
			if takeoverReason != "" {
				payload.Status = "user_takeover"
				payload.Outcome = "takeover"
				payload.Reason = fmt.Sprintf("step %d aborted: %s", i, takeoverReason)
				payload.Hint = "Human user took over the mouse. Pause and re-observe before continuing."
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "user_takeover", Reason: takeoverReason})
				goto finalize
			}
			if !changed {
				payload.Status = "unchanged"
				payload.Outcome = "timeout"
				payload.Reason = fmt.Sprintf("step %d timed out waiting for UI change after %d ms", i, elapsedMs)
				payload.Hint = "Screen did not change before timeout. Inspect the screenshot."
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "unchanged", Reason: payload.Reason})
				goto finalize
			}
			hasExecuted = true
			lastExecuted = act
			payload.CompletedSteps++
			results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "ok"})
			continue
		}

		if act.Type == action.ActWaitForText {
			stepFrame := preFrame
			if i > 0 {
				if f, ferr := s.deps.Env.CapturePrimary(); ferr == nil {
					stepFrame = f
				}
				if w, werr := s.deps.Env.ActiveWindow(); werr == nil {
					curWin = w
				}
			}
			matched, ocrInfo, lastFrame, lastWin, elapsedMs, err := s.executeWaitForText(actCtx, stepFrame, act, mon, curWin, encW, encH)
			if err != nil {
				if halted, reason := s.IsHalted(); halted || errors.Is(context.Cause(actCtx), runtime.ErrEmergencyStop) {
					payload.Status = "halted"
					payload.Reason = fmt.Sprintf("EMERGENCY STOP TRIGGERED at step %d (%s). Stop all actions and report to the user.", i, reason)
					results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "halted", Reason: reason})
					break
				}
				return nil, nil, fmt.Errorf("execute sequence step %d (wait_for_text): %w", i, err)
			}
			curWin = lastWin
			lastStepFrame = lastFrame
			if !matched {
				payload.Status = "not_found"
				payload.Outcome = "timeout"
				payload.Reason = fmt.Sprintf("step %d timed out waiting for text %q after %d ms", i, *act.Text, elapsedMs)
				payload.Hint = "Target text did not appear before timeout. Inspect the returned screenshot to decide next steps."
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "not_found", Reason: payload.Reason, OCR: ocrInfo})
				goto finalize
			}
			hasExecuted = true
			lastExecuted = act
			payload.CompletedSteps++
			results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "ok", OCR: ocrInfo})
			continue
		}

		// Gate semantic action keywords (e.g. destructive click_text/click_near labels) before resolving/clicking.
		if act.Type == action.ActClickText || act.Type == action.ActClickNear {
			semGate := s.deps.Safety.Evaluate(act)
			if semGate.Verdict == runtime.VerdictBlock || (semGate.Verdict == runtime.VerdictConfirm && (s.cfg.AutoDenyHigh || !in.Steps[i].ConfirmDangerZone)) {
				stName := "needs_confirmation"
				hintMsg := "High-risk semantic target requires human confirmation before retrying with confirm_danger_zone=true."
				if semGate.Verdict == runtime.VerdictBlock || s.cfg.AutoDenyHigh {
					stName = "blocked"
					hintMsg = "High-risk action blocked by server policy."
				}
				payload.Status = stName
				payload.Reason = fmt.Sprintf("step %d %s: %s", i, stName, semGate.Reason)
				payload.Hint = hintMsg
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: stName, Reason: semGate.Reason})
				goto finalize
			}
		}

		execAct := act
		var stepOCR *ocrLocateInfo
		if act.Type == action.ActClickText || act.Type == action.ActClickNear {
			stepFrame := preFrame
			if i > 0 {
				if f, ferr := s.deps.Env.CapturePrimary(); ferr == nil {
					stepFrame = f
				}
				if w, werr := s.deps.Env.ActiveWindow(); werr == nil {
					curWin = w
				}
			}
			var (
				resolved  action.Action
				ocrInfo   *ocrLocateInfo
				nearCands []uiMarkEntry
				locStatus string
				locReason string
				locHint   string
				locErr    error
			)
			if act.Type == action.ActClickNear {
				resolved, ocrInfo, nearCands, locStatus, locReason, locHint, locErr = s.resolveClickNear(actCtx, stepFrame, act, mon, curWin, encW, encH)
			} else {
				resolved, ocrInfo, locStatus, locReason, locHint, locErr = s.resolveClickText(actCtx, stepFrame, act, mon, curWin, encW, encH)
			}
			if locErr != nil {
				return nil, nil, fmt.Errorf("execute sequence step %d (%s): %w", i, act.Type, locErr)
			}
			stepOCR = ocrInfo
			lastStepFrame = stepFrame
			if locStatus != "ok" {
				payload.Status = locStatus
				payload.Reason = fmt.Sprintf("step %d %s: %s", i, locStatus, locReason)
				payload.Hint = locHint
				payload.NearbyTargets = nearCands
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: locStatus, Reason: locReason, OCR: ocrInfo})
				goto finalize
			}
			execAct = resolved
		}

		gate := s.deps.Safety.Evaluate(execAct)
		switch gate.Verdict {
		case runtime.VerdictBlock:
			payload.Status = "blocked"
			payload.Reason = fmt.Sprintf("step %d blocked: %s", i, gate.Reason)
			payload.Hint = "This step is permanently blocked by safety policy. Do not retry it; choose a safe alternative."
			results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "blocked", Reason: gate.Reason, OCR: stepOCR})
			goto finalize
		case runtime.VerdictConfirm:
			if s.cfg.AutoDenyHigh {
				payload.Status = "blocked"
				payload.Reason = fmt.Sprintf("step %d auto-denied: %s", i, gate.Reason)
				payload.Hint = "Danger-zone actions are disabled in this session."
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "blocked", Reason: gate.Reason, OCR: stepOCR})
				goto finalize
			}
			if !in.Steps[i].ConfirmDangerZone {
				payload.Status = "needs_confirmation"
				payload.Reason = fmt.Sprintf("step %d requires confirmation: %s", i, gate.Reason)
				payload.Hint = "Ask the human user for explicit confirmation before retrying with confirm_danger_zone=true on that step."
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "needs_confirmation", Reason: gate.Reason, OCR: stepOCR})
				goto finalize
			}
		}

		// Refresh active window before text typing so terminal shortcut detection sees any focus switch from prior steps.
		if execAct.Type == action.ActType && i > 0 {
			if w, err := s.deps.Env.ActiveWindow(); err == nil {
				curWin = w
			}
		}

		// Capture pre-step frame if caller requested per-step expect_change verification.
		var stepBeforeFrame *image.RGBA
		stepBeforeWin := curWin
		if in.Steps[i].ExpectChange {
			if i == 0 {
				stepBeforeFrame = preFrame
			} else if f, ferr := s.deps.Env.CapturePrimary(); ferr == nil {
				stepBeforeFrame = f
			}
		}

		if err := s.executeAction(actCtx, execAct, mon, curWin); err != nil {
			if halted, reason := s.IsHalted(); halted || errors.Is(context.Cause(actCtx), runtime.ErrEmergencyStop) {
				payload.Status = "halted"
				payload.Reason = fmt.Sprintf("EMERGENCY STOP TRIGGERED at step %d (%s). Stop all actions and report to the user.", i, reason)
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "halted", Reason: reason, OCR: stepOCR})
				break
			}
			return nil, nil, fmt.Errorf("execute sequence step %d (%s): %w", i, execAct.Type, err)
		}

		if execAct.Type == action.ActActivate {
			botCursor = nil
		} else if postX, postY, cerr := s.deps.Env.CursorPos(); cerr == nil {
			pt := image.Pt(postX, postY)
			botCursor = &pt
		}

		hasExecuted = true
		lastExecuted = execAct
		payload.CompletedSteps++
		results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: "ok", OCR: stepOCR})
		if execAct.Type == action.ActActivate {
			if w, err := s.deps.Env.ActiveWindow(); err == nil {
				curWin = w
			}
		}

		if in.Steps[i].ExpectChange && stepBeforeFrame != nil {
			checkTimeout := 600
			checkAct := action.Action{Type: action.ActWaitForChange, TimeoutMs: &checkTimeout}
			changed, takeoverReason, afterFrame, afterWin, _, _ := s.executeWaitForChange(actCtx, stepBeforeFrame, checkAct, mon, stepBeforeWin, botCursor)
			curWin = afterWin
			lastStepFrame = afterFrame
			if takeoverReason != "" {
				payload.Status = "user_takeover"
				payload.Outcome = "takeover"
				payload.Reason = fmt.Sprintf("step %d aborted: %s", i, takeoverReason)
				payload.Hint = "Human user took over the mouse. Pause and re-observe before continuing."
				goto finalize
			}
			if !changed {
				payload.Status = "unchanged"
				payload.Outcome = "unchanged"
				payload.Reason = fmt.Sprintf("step %d (%s) had expect_change=true but produced no visible UI change", i, act.Signature())
				payload.Hint = "Sequence aborted before running remaining steps. Inspect nearby_targets and retry with mark_id."
				if execAct.X != nil && execAct.Y != nil && afterFrame != nil {
					px, py := action.NormToScreen(*execAct.X, *execAct.Y, mon.X, mon.Y, mon.Width, mon.Height)
					payload.NearbyTargets = s.detectNearbyTargets(actCtx, afterFrame, px-mon.X, py-mon.Y, mon, afterWin, encW, encH)
				}
				goto finalize
			}
		}

		if i < len(normalized)-1 && execAct.Type != action.ActWait {
			delay := defaultStepDelay
			if in.Steps[i].DelayMs != nil {
				delay = time.Duration(*in.Steps[i].DelayMs) * time.Millisecond
			}
			if delay > 0 {
				t := time.NewTimer(delay)
				select {
				case <-actCtx.Done():
					t.Stop()
					if halted, reason := s.IsHalted(); halted || errors.Is(context.Cause(actCtx), runtime.ErrEmergencyStop) {
						payload.Status = "halted"
						payload.Reason = fmt.Sprintf("EMERGENCY STOP TRIGGERED after step %d (%s). Stop all actions and report to the user.", i, reason)
						goto finalize
					}
					return nil, nil, context.Cause(actCtx)
				case <-t.C:
				}
			}
		}
	}

finalize:
	payload.StepResults = results
	if payload.Status == "halted" {
		s.writeAudit("desktop_sequence", in, payload, start)
		return buildToolResult(payload, nil, true), nil, nil
	}

	var postFrame *image.RGBA
	postWin := curWin
	if payload.Status == "ok" && hasExecuted && (lastExecuted.Type == action.ActWaitForText || lastExecuted.Type == action.ActWaitForChange) {
		// Last step was a satisfied wait_for_text / wait_for_change; skip redundant Waiter polling.
		if lastExecuted.Type == action.ActWaitForChange {
			payload.Outcome = "changed"
		} else {
			payload.Outcome = "matched"
		}
		postFrame = lastStepFrame
		if postFrame == nil {
			postFrame, _ = s.deps.Env.CapturePrimary()
		}
		postWin = curWin
		s.consecutiveUnchanged = 0
		s.lastUnchangedSig = ""
		s.sameUnchangedCount = 0
	} else if payload.Status != "ok" {
		// Sequence aborted early (e.g. stale_target, unchanged expect_change, user_takeover, not_found, blocked).
		postFrame = lastStepFrame
		if postFrame == nil {
			postFrame, _ = s.deps.Env.CapturePrimary()
		}
		postWin = curWin
	} else if hasExecuted {
		if lastExecuted.Type == action.ActWait {
			payload.Outcome = "waited"
			postFrame, _ = s.deps.Env.CapturePrimary()
			postWin, _ = s.deps.Env.ActiveWindow()
		} else {
			postCX, postCY, _ := s.deps.Env.CursorPos()
			waitRes, err := s.deps.Waiter.WaitAfterAction(
				actCtx,
				preFrame,
				preWin,
				lastExecuted,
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
					payload.Status = "halted"
					payload.Reason = fmt.Sprintf("EMERGENCY STOP TRIGGERED during verification (%s). Stop all actions and report to the user.", reason)
					s.writeAudit("desktop_sequence", in, payload, start)
					return buildToolResult(payload, nil, true), nil, nil
				}
				return nil, nil, fmt.Errorf("wait after sequence: %w", err)
			}
			postFrame = waitRes.PostFrame
			postWin = waitRes.PostWindow
			payload.Outcome = string(waitRes.Outcome)
			payload.PrePostRatio = waitRes.PrePostRatio
			payload.WindowChanged = waitRes.WindowChanged
			payload.WaitMs = waitRes.ElapsedMs

			if waitRes.Outcome != runtime.OutcomeUnchanged {
				s.consecutiveUnchanged = 0
				s.lastUnchangedSig = ""
				s.sameUnchangedCount = 0
			}
		}
	} else {
		postFrame = lastStepFrame
		if postFrame == nil {
			postFrame = preFrame
		}
		postWin = curWin
	}

	endCX, endCY, _ := s.deps.Env.CursorPos()
	payload.Cursor = s.formatCursor(endCX, endCY, mon, encW, encH)
	payload.ActiveWindow = postWin
	payload.ActiveWindowBounds = s.formatWindowBounds(postWin.Bounds, mon, encW, encH)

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
		meta, ic, err := s.prepareScreenshot(postFrame, mon, useGrid, nil, nil, nil, nil, "sequence")
		if err != nil {
			return nil, nil, err
		}
		payload.Screenshot = meta
		imgContent = ic
	}

	s.writeAudit("desktop_sequence", in, payload, start)
	return buildToolResult(payload, imgContent, false), nil, nil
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
		cm, ok := s.lastMarks[*markID]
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
	marks []x11.OverlayMark,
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
		scaledMarks := scaleOverlayMarks(marks, workFrame.Bounds().Dx(), workFrame.Bounds().Dy(), scaled.Bounds().Dx(), scaled.Bounds().Dy())
		scaled = x11.DrawMarks(scaled, scaledMarks)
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
