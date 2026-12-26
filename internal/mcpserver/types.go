package mcpserver

import (
	"computer-use/internal/safety"
	"log/slog"
	"time"

	"computer-use/internal/a11y"
	"computer-use/internal/action"
	"computer-use/internal/agent"
	"computer-use/internal/input"
	"computer-use/internal/ocr"
	"computer-use/internal/uidet"
	"computer-use/internal/x11"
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
	TakeoverThresh int               // Pixels of unexpected pointer movement triggering user_takeover (0 = default 60, <0 disables; CLI maps 0 to -1 to disable)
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
	Env       agent.DesktopEnv
	Backend   input.InputBackend
	Text      input.TextInjector
	Clipboard input.Clipboard // Optional X11 clipboard reader for desktop_state(include_clipboard=true)
	OCR       ocr.Recognizer  // Optional embedded ONNX or HTTP OCR engine
	UIDet     uidet.Detector  // Optional embedded OmniParser ONNX UI icon/control detector
	A11y      a11y.Provider   // Optional Linux AT-SPI2 accessibility tree provider
	Safety    *safety.SafetyGate
	Waiter    *agent.Waiter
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
	Scope             string   `json:"scope,omitempty" jsonschema:"Screenshot/marks/OCR region: screen (default) or window (auto-crop to active window bounds; cannot combine with zoom_*/crop_*)."`
	WindowOnly        *bool    `json:"window_only,omitempty" jsonschema:"Alias for scope=window: auto-crop screenshot/marks/OCR to the active window."`
	OCRMaxItems       *int     `json:"ocr_max_items,omitempty" jsonschema:"Maximum OCR entries returned (default 40, max 500; 0 = unlimited)."`
	Grid              *bool    `json:"grid,omitempty" jsonschema:"Overlay a coordinate reference grid on the returned screenshot (defaults to server -grid setting)."`
	ZoomX             *float64 `json:"zoom_x,omitempty" jsonschema:"Preferred centered zoom X coordinate in coord_scale (cannot combine with crop_*). Auto-enables Set-of-Mark badges unless include_marks=false."`
	ZoomY             *float64 `json:"zoom_y,omitempty" jsonschema:"Preferred centered zoom Y coordinate in coord_scale (cannot combine with crop_*)."`
	ZoomRadius        *float64 `json:"zoom_radius,omitempty" jsonschema:"Half-size of centered zoom box in coord_scale (default 150 for grid_1000/pixel, 0.15 for normalized_1)."`
	CropX             *float64 `json:"crop_x,omitempty" jsonschema:"Optional exact crop top-left X in coord_scale."`
	CropY             *float64 `json:"crop_y,omitempty" jsonschema:"Optional exact crop top-left Y in coord_scale."`
	CropW             *float64 `json:"crop_w,omitempty" jsonschema:"Optional exact crop width in coord_scale."`
	CropH             *float64 `json:"crop_h,omitempty" jsonschema:"Optional exact crop height in coord_scale."`
}

// ActionParams holds the fields shared by desktop_action and each desktop_sequence
// step. Embedded into ActionInput and SequenceStep so the JSON schema and the
// toAction conversion live in exactly one place.
type ActionParams struct {
	Type       string         `json:"type" jsonschema:"Atomic action type: click, double_click, right_click, move, drag, stroke, scroll, key, type, wait, activate, launch, click_text, click_near, wait_for_text, or wait_for_change."`
	X          *float64       `json:"x,omitempty" jsonschema:"Target X coordinate in coord_scale."`
	Y          *float64       `json:"y,omitempty" jsonschema:"Target Y coordinate in coord_scale."`
	EndX       *float64       `json:"end_x,omitempty" jsonschema:"Drag end X coordinate in coord_scale."`
	EndY       *float64       `json:"end_y,omitempty" jsonschema:"Drag end Y coordinate in coord_scale."`
	Points     []action.Point `json:"points,omitempty" jsonschema:"Path points in coord_scale, each {\"x\":...,\"y\":...}. For stroke: full path (>=2 points, press at first point, release at last). For drag: optional intermediate waypoints between x/y and end_x/end_y."`
	Curve      string         `json:"curve,omitempty" jsonschema:"Trajectory interpolation for drag/stroke: linear (default) or smooth (Catmull-Rom curve through the points)."`
	DX         *int           `json:"dx,omitempty" jsonschema:"Horizontal scroll wheel notches (positive right, negative left; 1 step ≈ 100px, clamped to ±10 per call)."`
	DY         *int           `json:"dy,omitempty" jsonschema:"Vertical scroll wheel notches (positive down, negative up; 1 step ≈ 100px, use 1-3 for a small scroll, clamped to ±10 per call)."`
	Text       *string        `json:"text,omitempty" jsonschema:"Text for type, click_text, or wait_for_text action."`
	Key        *string        `json:"key,omitempty" jsonschema:"Key combination for key action, e.g. ctrl+c, ctrl+shift+v, enter, esc."`
	DurationMs *int           `json:"duration_ms,omitempty" jsonschema:"Duration in ms for wait (default 1000), move (default 200), drag (default 250), or stroke (default 400); max 10000."`
	WindowID   *uint32        `json:"window_id,omitempty" jsonschema:"Target window_id for activate; optional required active window_id for key/type focus guard (returns focus_mismatch instead of sending input to another window)."`
	App        *string        `json:"app,omitempty" jsonschema:"Target app name, WM_CLASS, or title substring for activate; desktop id, name, or wm_class for launch (use desktop_apps to discover)."`
	Args       []string       `json:"args,omitempty" jsonschema:"Optional extra command-line arguments for launch action (max 32)."`
	InputMode  string         `json:"input_mode,omitempty" jsonschema:"Text input mode for type: paste (default, clipboard paste, supports Unicode) or keys (individual key events for search-as-you-type inputs; ASCII only)."`
	Anchor     *string        `json:"anchor,omitempty" jsonschema:"Anchor label text for click_near (e.g. '无限配额' or 'sk-')."`
	Direction  string         `json:"direction,omitempty" jsonschema:"Direction from anchor for click_near: right (default), left, below, or above."`
	Kind       string         `json:"kind,omitempty" jsonschema:"Control kind filter for click_near: any (default), icon, control, a11y, or input."`
	Index      *int           `json:"index,omitempty" jsonschema:"Zero-based nearest target index along direction for click_near (default 0)."`
	MatchMode  string         `json:"match_mode,omitempty" jsonschema:"OCR match mode for click_text/click_near/wait_for_text: contains (default) or exact."`
	Scope      string         `json:"scope,omitempty" jsonschema:"OCR scope for click_text/click_near/wait_for_text: window (default) or screen."`
	Region     string         `json:"region,omitempty" jsonschema:"Optional region filter for click_text/click_near/wait_for_text: top, bottom, left, right, or center."`
	Occurrence *int           `json:"occurrence,omitempty" jsonschema:"Match index when multiple occurrences exist (0=first, -1=last). Omit to fail safely on ambiguity."`
	OffsetX    *float64       `json:"offset_x,omitempty" jsonschema:"Optional X offset in coord_scale added to the matched text/target center (click_text/click_near)."`
	OffsetY    *float64       `json:"offset_y,omitempty" jsonschema:"Optional Y offset in coord_scale added to the matched text/target center (click_text/click_near)."`
	Button     string         `json:"button,omitempty" jsonschema:"Mouse button for drag/stroke: left (default), middle, or right; for click_text/click_near: left (default), double, or right."`
	TimeoutMs  *int           `json:"timeout_ms,omitempty" jsonschema:"Timeout in ms for wait_for_text/wait_for_change (default 5000) or launch window wait (default 8000); max 30000."`
	Reason     string         `json:"reason,omitempty" jsonschema:"Brief description of intent for audit logging."`
}

func (p ActionParams) toAction() action.Action {
	return action.Action{
		Type:       action.ActionType(p.Type),
		X:          p.X,
		Y:          p.Y,
		EndX:       p.EndX,
		EndY:       p.EndY,
		Points:     p.Points,
		Curve:      p.Curve,
		DX:         p.DX,
		DY:         p.DY,
		Text:       p.Text,
		Key:        p.Key,
		DurationMs: p.DurationMs,
		WindowID:   p.WindowID,
		App:        p.App,
		Args:       p.Args,
		InputMode:  p.InputMode,
		Anchor:     p.Anchor,
		Direction:  p.Direction,
		Kind:       p.Kind,
		Index:      p.Index,
		MatchMode:  p.MatchMode,
		Scope:      p.Scope,
		Region:     p.Region,
		Occurrence: p.Occurrence,
		OffsetX:    p.OffsetX,
		OffsetY:    p.OffsetY,
		Button:     p.Button,
		TimeoutMs:  p.TimeoutMs,
		Reason:     p.Reason,
	}
}

// SequenceStep adds per-step sequencing controls on top of ActionParams.
type SequenceStep struct {
	ActionParams
	MarkID            *int `json:"mark_id,omitempty" jsonschema:"Target mark ID from the latest desktop_state marks/ui_elements or unchanged nearby_targets (replaces x/y for click, double_click, right_click)."`
	ExpectChange      bool `json:"expect_change,omitempty" jsonschema:"If true, verify screen or active window changed after this step (up to 600ms) and abort sequence with nearby_targets if unchanged."`
	DelayMs           *int `json:"delay_ms,omitempty" jsonschema:"Optional delay in ms after this step before the next step (default step_delay_ms, max 5000)."`
	ConfirmDangerZone bool `json:"confirm_danger_zone,omitempty" jsonschema:"Set true only after explicit human confirmation for a danger-zone or high-risk semantic action."`
}

// ScreenshotOptions controls the final screenshot/OCR region returned by
// desktop_action and desktop_sequence.
type ScreenshotOptions struct {
	ScreenshotScope string   `json:"screenshot_scope,omitempty" jsonschema:"Post-action screenshot/OCR region: screen (default) or window (auto-crop to active window bounds)."`
	CropX           *float64 `json:"crop_x,omitempty" jsonschema:"Optional post-action screenshot crop top-left X in coord_scale (requires all crop_* fields; cannot combine with screenshot_scope=window)."`
	CropY           *float64 `json:"crop_y,omitempty" jsonschema:"Optional post-action screenshot crop top-left Y in coord_scale."`
	CropW           *float64 `json:"crop_w,omitempty" jsonschema:"Optional post-action screenshot crop width in coord_scale."`
	CropH           *float64 `json:"crop_h,omitempty" jsonschema:"Optional post-action screenshot crop height in coord_scale."`
	IncludeOCR      *bool    `json:"include_ocr,omitempty" jsonschema:"Run OCR on the returned post-action screenshot region and return entries in post_ocr (default false)."`
	OCRMaxItems     *int     `json:"ocr_max_items,omitempty" jsonschema:"Maximum post-action OCR entries returned (default 40, max 500; 0 = unlimited)."`
}

// SequenceInput defines parameters for the desktop_sequence batch tool.
type SequenceInput struct {
	Steps             []SequenceStep `json:"steps" jsonschema:"Ordered list of 1..20 atomic actions to execute consecutively without intermediate screenshots."`
	StepDelayMs       *int           `json:"step_delay_ms,omitempty" jsonschema:"Default delay in ms between consecutive steps (default 60, max 2000)."`
	IncludeScreenshot *bool          `json:"include_screenshot,omitempty" jsonschema:"Include one final screenshot after the entire sequence stabilizes (default true)."`
	Grid              *bool          `json:"grid,omitempty" jsonschema:"Overlay coordinate reference grid on the final screenshot."`
	ScreenshotOptions
}

// ActionInput defines parameters for the single desktop_action tool.
type ActionInput struct {
	ActionParams
	MarkID            *int  `json:"mark_id,omitempty" jsonschema:"Target mark ID from the latest desktop_state marks/ui_elements or unchanged nearby_targets (replaces x/y for click, double_click, right_click)."`
	IncludeScreenshot *bool `json:"include_screenshot,omitempty" jsonschema:"Include post-action screenshot after UI stabilizes (default true)."`
	Grid              *bool `json:"grid,omitempty" jsonschema:"Overlay coordinate reference grid on the post-action screenshot."`
	ConfirmDangerZone bool  `json:"confirm_danger_zone,omitempty" jsonschema:"Set true only after explicit human confirmation for a danger-zone or high-risk semantic action (never bypasses blocked key combos)."`
	ScreenshotOptions
}

// WindowsInput defines parameters for the desktop_windows tool.
type WindowsInput struct {
	Query *string `json:"query,omitempty" jsonschema:"Optional case-insensitive filter matched against title, wm_class, or wm_instance."`
}

// AppsInput defines parameters for the desktop_apps tool.
type AppsInput struct {
	Query         *string `json:"query,omitempty" jsonschema:"Optional case-insensitive filter matched against desktop id, name, wm_class, exec, or categories."`
	IncludeHidden *bool   `json:"include_hidden,omitempty" jsonschema:"Include entries marked Hidden or NoDisplay (default false)."`
	RunningOnly   *bool   `json:"running_only,omitempty" jsonschema:"Only return applications with a currently open window (default false)."`
	Limit         *int    `json:"limit,omitempty" jsonschema:"Maximum number of apps returned (default 50, max 500; 0 = unlimited). Running apps are sorted first."`
}

type appEntry struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	NameDefault string   `json:"name_default,omitempty"`
	Exec        string   `json:"exec,omitempty"`
	Icon        string   `json:"icon,omitempty"`
	Categories  []string `json:"categories,omitempty"`
	Terminal    bool     `json:"terminal,omitempty"`
	WMClass     string   `json:"wm_class,omitempty"`
	Running     bool     `json:"running"`
	WindowID    *uint32  `json:"window_id,omitempty"`
	WindowTitle string   `json:"window_title,omitempty"`
	Minimized   bool     `json:"minimized,omitempty"`
}

type appsPayload struct {
	Halted     bool       `json:"halted"`
	HaltReason string     `json:"halt_reason,omitempty"`
	Count      int        `json:"count"`
	Total      int        `json:"total"`
	Apps       []appEntry `json:"apps"`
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
	OCRTotal           int               `json:"ocr_total,omitempty"`
	OCRTruncated       bool              `json:"ocr_truncated,omitempty"`
	Marks              []uiTarget        `json:"marks,omitempty"`
	UIElements         []uiTarget        `json:"ui_elements,omitempty"`
	Clipboard          *string           `json:"clipboard,omitempty"`
}

type actionPayload struct {
	Status             string            `json:"status"` // statusOK | statusBlocked | statusNeedsConfirmation | statusLoopGuard | statusNotFound | statusAmbiguous | statusStaleTarget | statusFocusMismatch | statusUserTakeover | statusHalted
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
	PostOCR            []ocrTextEntry    `json:"post_ocr,omitempty"`
	PostOCRScope       string            `json:"post_ocr_scope,omitempty"`
	PostOCRTotal       int               `json:"post_ocr_total,omitempty"`
	PostOCRTruncated   bool              `json:"post_ocr_truncated,omitempty"`
	NearbyTargets      []uiTarget        `json:"nearby_targets,omitempty"`
	Screenshot         *screenshotMeta   `json:"screenshot,omitempty"`
}

type sequenceStepResult struct {
	Index  int            `json:"index"`
	Action string         `json:"action"`
	Status string         `json:"status"` // statusOK | statusBlocked | statusNeedsConfirmation | statusNotFound | statusAmbiguous | statusHalted | statusError
	Reason string         `json:"reason,omitempty"`
	OCR    *ocrLocateInfo `json:"ocr,omitempty"`
}

type sequencePayload struct {
	Status             string               `json:"status"` // statusOK | statusBlocked | statusNeedsConfirmation | statusNotFound | statusAmbiguous | statusStaleTarget | statusUnchanged | statusUserTakeover | statusHalted | statusError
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
	PostOCR            []ocrTextEntry       `json:"post_ocr,omitempty"`
	PostOCRScope       string               `json:"post_ocr_scope,omitempty"`
	PostOCRTotal       int                  `json:"post_ocr_total,omitempty"`
	PostOCRTruncated   bool                 `json:"post_ocr_truncated,omitempty"`
	NearbyTargets      []uiTarget           `json:"nearby_targets,omitempty"`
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
