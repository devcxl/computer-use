package action

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"strings"
	"unicode/utf8"

	"computer-use/internal/input"
)

// ActionType enumerates all supported desktop actions.
type ActionType string

// RunnerSupported reports whether the action type can be executed by the
// standalone run-mode loop (which has no semantic-locate pipeline).
func (t ActionType) RunnerSupported() bool {
	switch t {
	case ActClick, ActDoubleClick, ActRightClick, ActMove, ActDrag, ActStroke, ActScroll, ActKey, ActType, ActWait, ActDone, ActFail:
		return true
	default:
		return false
	}
}

const (
	ActClick         ActionType = "click"
	ActDoubleClick   ActionType = "double_click"
	ActRightClick    ActionType = "right_click"
	ActMove          ActionType = "move"
	ActDrag          ActionType = "drag"
	ActStroke        ActionType = "stroke"
	ActScroll        ActionType = "scroll"
	ActKey           ActionType = "key"
	ActType          ActionType = "type"
	ActWait          ActionType = "wait"
	ActActivate      ActionType = "activate"
	ActLaunch        ActionType = "launch"
	ActClickText     ActionType = "click_text"
	ActClickNear     ActionType = "click_near"
	ActWaitForText   ActionType = "wait_for_text"
	ActWaitForChange ActionType = "wait_for_change"
	ActDone          ActionType = "done"
	ActFail          ActionType = "fail"
)

const (
	DefaultWaitMs          = 1000
	MaxWaitMs              = 10000
	DefaultWaitForTextMs   = 5000
	MaxWaitForTextMs       = 30000
	DefaultMoveMs          = 200
	DefaultDragMs          = 250
	DefaultStrokeMs        = 400
	MaxMotionMs            = 10000
	MaxPathPoints          = 256
	DefaultLaunchTimeoutMs = 8000
	MaxLaunchTimeoutMs     = 30000
	MaxLaunchArgs          = 32
)

// Point is a coordinate pair in the action's coordinate scale.
type Point struct {
	X float64 `json:"x" jsonschema:"X coordinate in coord_scale."`
	Y float64 `json:"y" jsonschema:"Y coordinate in coord_scale."`
}

// CoordScale specifies the coordinate space produced by a VLM.
type CoordScale string

const (
	ScaleNormalized1 CoordScale = "normalized_1" // 0.0 ~ 1.0
	ScaleGrid1000    CoordScale = "grid_1000"    // 0 ~ 1000
	ScalePixel       CoordScale = "pixel"        // 0 ~ imgW/imgH
)

// Action represents a single validated decision from a VLM or scripted runner.
type Action struct {
	Type       ActionType `json:"type"`
	X          *float64   `json:"x,omitempty"`
	Y          *float64   `json:"y,omitempty"`
	EndX       *float64   `json:"end_x,omitempty"`
	EndY       *float64   `json:"end_y,omitempty"`
	Points     []Point    `json:"points,omitempty"`
	Curve      string     `json:"curve,omitempty"`
	DX         *int       `json:"dx,omitempty"`
	DY         *int       `json:"dy,omitempty"`
	Text       *string    `json:"text,omitempty"`
	Key        *string    `json:"key,omitempty"`
	DurationMs *int       `json:"duration_ms,omitempty"`
	WindowID   *uint32    `json:"window_id,omitempty"`
	App        *string    `json:"app,omitempty"`
	Args       []string   `json:"args,omitempty"`
	InputMode  string     `json:"input_mode,omitempty"`
	Anchor     *string    `json:"anchor,omitempty"`
	Direction  string     `json:"direction,omitempty"`
	Kind       string     `json:"kind,omitempty"`
	Index      *int       `json:"index,omitempty"`
	MatchMode  string     `json:"match_mode,omitempty"`
	Scope      string     `json:"scope,omitempty"`
	Region     string     `json:"region,omitempty"`
	Occurrence *int       `json:"occurrence,omitempty"`
	OffsetX    *float64   `json:"offset_x,omitempty"`
	OffsetY    *float64   `json:"offset_y,omitempty"`
	Button     string     `json:"button,omitempty"`
	TimeoutMs  *int       `json:"timeout_ms,omitempty"`
	Thought    string     `json:"thought,omitempty"`
	Reason     string     `json:"reason,omitempty"`
}

// ParseJSON extracts the first JSON object from raw model output, normalizes
// coordinates according to scale, canonicalizes key combinations, and validates the result.
func ParseJSON(raw string, scale CoordScale, imgW, imgH int) (Action, error) {
	jsonStr, err := ExtractJSONObject(raw)
	if err != nil {
		return Action{}, err
	}

	var act Action
	if err := json.Unmarshal([]byte(jsonStr), &act); err != nil {
		return Action{}, fmt.Errorf("unmarshal action json: %w", err)
	}

	return NormalizeAndValidate(act, scale, imgW, imgH)
}

// NormalizeAndValidate normalizes action type, coordinates, key combos, default wait duration,
// and validates all semantic constraints.
func NormalizeAndValidate(act Action, scale CoordScale, imgW, imgH int) (Action, error) {
	act.Type = ActionType(strings.ToLower(strings.TrimSpace(string(act.Type))))

	if err := act.normalizeCoords(scale, imgW, imgH); err != nil {
		return Action{}, err
	}
	if err := act.Normalize(); err != nil {
		return Action{}, err
	}
	if err := act.Validate(); err != nil {
		return Action{}, err
	}
	return act, nil
}

// ExtractJSONObject strips Markdown code fences and returns the first balanced {...} object.
func ExtractJSONObject(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("empty model response")
	}

	// Find first '{' and scan for matching '}' respecting JSON string escapes.
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return "", fmt.Errorf("no json object found in response")
	}

	depth := 0
	inString := false
	escaped := false

	for i := start; i < len(s); i++ {
		c := s[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}

		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start : i+1], nil
			}
		}
	}

	return "", fmt.Errorf("unterminated json object in response")
}

func (a *Action) normalizeCoords(scale CoordScale, imgW, imgH int) error {
	if scale == "" || scale == ScaleNormalized1 {
		return nil
	}

	scaleVal := func(v *float64, denom float64) error {
		if v == nil {
			return nil
		}
		if denom <= 0 {
			return fmt.Errorf("invalid coordinate scale denominator %v", denom)
		}
		n := *v / denom
		*v = n
		return nil
	}

	switch scale {
	case ScaleGrid1000:
		for _, p := range []*float64{a.X, a.Y, a.EndX, a.EndY, a.OffsetX, a.OffsetY} {
			if err := scaleVal(p, 1000.0); err != nil {
				return err
			}
		}
		for i := range a.Points {
			a.Points[i].X /= 1000.0
			a.Points[i].Y /= 1000.0
		}
	case ScalePixel:
		if imgW <= 0 || imgH <= 0 {
			return fmt.Errorf("pixel coord_scale requires positive image dimensions (%dx%d)", imgW, imgH)
		}
		for _, p := range []*float64{a.X, a.EndX, a.OffsetX} {
			if err := scaleVal(p, float64(imgW)); err != nil {
				return err
			}
		}
		for _, p := range []*float64{a.Y, a.EndY, a.OffsetY} {
			if err := scaleVal(p, float64(imgH)); err != nil {
				return err
			}
		}
		for i := range a.Points {
			a.Points[i].X /= float64(imgW)
			a.Points[i].Y /= float64(imgH)
		}
	default:
		return fmt.Errorf("unknown coord_scale %q", scale)
	}
	return nil
}

// Normalize canonicalizes an Action in place: lowercases enum fields, fills
// defaults, trims strings, and applies forgiving aliases. It never rejects an
// action on semantic grounds; call Validate afterwards for that.
func (a *Action) Normalize() error {
	a.Type = ActionType(strings.ToLower(strings.TrimSpace(string(a.Type))))
	switch a.Type {
	case "draw", "path":
		a.Type = ActStroke
	case "hover", "mouse_move":
		a.Type = ActMove
	}
	switch a.Type {
	case ActKey:
		if a.Key != nil && strings.TrimSpace(*a.Key) != "" {
			norm, err := input.NormalizeCombo(*a.Key)
			if err != nil {
				return fmt.Errorf("normalize key %q: %w", *a.Key, err)
			}
			a.Key = &norm
		}
	case ActWait:
		if a.DurationMs == nil {
			d := DefaultWaitMs
			a.DurationMs = &d
		}
	case ActMove:
		if a.DurationMs == nil {
			d := DefaultMoveMs
			a.DurationMs = &d
		}
	case ActDrag:
		if a.DurationMs == nil {
			d := DefaultDragMs
			a.DurationMs = &d
		}
		a.Button = strings.ToLower(strings.TrimSpace(a.Button))
		if a.Button == "" {
			a.Button = "left"
		}
		a.Curve = strings.ToLower(strings.TrimSpace(a.Curve))
		if a.Curve == "" {
			a.Curve = "linear"
		}
	case ActStroke:
		if len(a.Points) == 0 && a.X != nil && a.Y != nil && a.EndX != nil && a.EndY != nil {
			a.Points = []Point{{X: *a.X, Y: *a.Y}, {X: *a.EndX, Y: *a.EndY}}
		}
		if a.DurationMs == nil {
			d := DefaultStrokeMs
			a.DurationMs = &d
		}
		a.Button = strings.ToLower(strings.TrimSpace(a.Button))
		if a.Button == "" {
			a.Button = "left"
		}
		a.Curve = strings.ToLower(strings.TrimSpace(a.Curve))
		if a.Curve == "" {
			a.Curve = "linear"
		}
	case ActWaitForText, ActWaitForChange:
		if a.TimeoutMs == nil {
			d := DefaultWaitForTextMs
			a.TimeoutMs = &d
		}
		if a.Type == ActWaitForText {
			a.MatchMode = strings.ToLower(strings.TrimSpace(a.MatchMode))
			a.Scope = strings.ToLower(strings.TrimSpace(a.Scope))
			a.Region = strings.ToLower(strings.TrimSpace(a.Region))
			a.Button = strings.ToLower(strings.TrimSpace(a.Button))
		}
	case ActActivate:
		if a.App != nil {
			trimmed := strings.TrimSpace(*a.App)
			a.App = &trimmed
		}
	case ActLaunch:
		if a.App != nil {
			trimmed := strings.TrimSpace(*a.App)
			a.App = &trimmed
		}
		if a.TimeoutMs == nil {
			d := DefaultLaunchTimeoutMs
			a.TimeoutMs = &d
		}
	case ActType:
		a.InputMode = strings.ToLower(strings.TrimSpace(a.InputMode))
		if a.InputMode == "" {
			a.InputMode = "paste"
		}
	case ActClickText:
		a.MatchMode = strings.ToLower(strings.TrimSpace(a.MatchMode))
		a.Scope = strings.ToLower(strings.TrimSpace(a.Scope))
		a.Region = strings.ToLower(strings.TrimSpace(a.Region))
		a.Button = strings.ToLower(strings.TrimSpace(a.Button))
	case ActClickNear:
		// Forgiving alias: accept text as anchor if anchor is omitted.
		if (a.Anchor == nil || strings.TrimSpace(*a.Anchor) == "") && a.Text != nil && strings.TrimSpace(*a.Text) != "" {
			cp := strings.TrimSpace(*a.Text)
			a.Anchor = &cp
		}
		a.Direction = strings.ToLower(strings.TrimSpace(a.Direction))
		if a.Direction == "" {
			a.Direction = "right"
		}
		a.Kind = strings.ToLower(strings.TrimSpace(a.Kind))
		if a.Kind == "" {
			a.Kind = "any"
		}
		a.MatchMode = strings.ToLower(strings.TrimSpace(a.MatchMode))
		a.Scope = strings.ToLower(strings.TrimSpace(a.Scope))
		a.Region = strings.ToLower(strings.TrimSpace(a.Region))
		a.Button = strings.ToLower(strings.TrimSpace(a.Button))
	}
	return nil
}

// Validate performs read-only semantic validation of an Action. Call Normalize
// first if the action may contain non-canonical enum spellings or missing defaults.
func (a *Action) Validate() error {
	checkPointValue := func(name string, x, y float64) error {
		if math.IsNaN(x) || math.IsInf(x, 0) || math.IsNaN(y) || math.IsInf(y, 0) {
			return fmt.Errorf("%s %s coordinates must be finite", a.Type, name)
		}
		if x < 0 || x > 1 || y < 0 || y > 1 {
			return fmt.Errorf("%s %s coordinates out of bounds [0,1]: (%.4f, %.4f)", a.Type, name, x, y)
		}
		return nil
	}
	checkPoint := func(name string, x, y *float64) error {
		if x == nil || y == nil {
			return fmt.Errorf("%s requires %s coordinates", a.Type, name)
		}
		return checkPointValue(name, *x, *y)
	}
	checkPoints := func(name string, pts []Point, minCount int) error {
		if len(pts) < minCount {
			return fmt.Errorf("%s requires at least %d %s points, got %d", a.Type, minCount, name, len(pts))
		}
		if len(pts) > MaxPathPoints {
			return fmt.Errorf("%s supports at most %d %s points, got %d", a.Type, MaxPathPoints, name, len(pts))
		}
		for i, p := range pts {
			if err := checkPointValue(fmt.Sprintf("%s[%d]", name, i), p.X, p.Y); err != nil {
				return err
			}
		}
		return nil
	}
	checkDuration := func(field string, v *int, maxVal int) error {
		if v == nil {
			return fmt.Errorf("%s requires %s", a.Type, field)
		}
		if *v <= 0 || *v > maxVal {
			return fmt.Errorf("%s %s must be in (0, %d], got %d", a.Type, field, maxVal, *v)
		}
		return nil
	}

	lower := func(v string) string { return strings.ToLower(strings.TrimSpace(v)) }
	checkEnum := func(field, value string, allowed ...string) error {
		if value == "" {
			return nil
		}
		for _, opt := range allowed {
			if lower(value) == opt {
				return nil
			}
		}
		return fmt.Errorf("%s invalid %s %q", a.Type, field, value)
	}
	checkTimeout := func() error {
		if a.TimeoutMs == nil {
			return fmt.Errorf("%s requires timeout_ms", a.Type)
		}
		if *a.TimeoutMs <= 0 || *a.TimeoutMs > MaxWaitForTextMs {
			return fmt.Errorf("%s timeout_ms must be in (0, %d], got %d", a.Type, MaxWaitForTextMs, *a.TimeoutMs)
		}
		return nil
	}

	switch a.Type {
	case ActClick, ActDoubleClick, ActRightClick:
		return checkPoint("target", a.X, a.Y)

	case ActMove:
		if err := checkPoint("target", a.X, a.Y); err != nil {
			return err
		}
		return checkDuration("duration_ms", a.DurationMs, MaxMotionMs)

	case ActDrag:
		if err := checkPoint("start", a.X, a.Y); err != nil {
			return err
		}
		if err := checkPoint("end", a.EndX, a.EndY); err != nil {
			return err
		}
		if err := checkPoints("waypoint", a.Points, 0); err != nil {
			return err
		}
		if err := checkDuration("duration_ms", a.DurationMs, MaxMotionMs); err != nil {
			return err
		}
		if err := checkEnum("button", a.Button, "left", "middle", "right"); err != nil {
			return err
		}
		return checkEnum("curve", a.Curve, "linear", "smooth")

	case ActStroke:
		if err := checkPoints("path", a.Points, 2); err != nil {
			return err
		}
		if err := checkDuration("duration_ms", a.DurationMs, MaxMotionMs); err != nil {
			return err
		}
		if err := checkEnum("button", a.Button, "left", "middle", "right"); err != nil {
			return err
		}
		return checkEnum("curve", a.Curve, "linear", "smooth")

	case ActScroll:
		if err := checkPoint("target", a.X, a.Y); err != nil {
			return err
		}
		dx, dy := 0, 0
		if a.DX != nil {
			dx = *a.DX
		}
		if a.DY != nil {
			dy = *a.DY
		}
		if dx == 0 && dy == 0 {
			return fmt.Errorf("scroll requires non-zero dx or dy")
		}
		return nil

	case ActKey:
		if a.Key == nil || strings.TrimSpace(*a.Key) == "" {
			return fmt.Errorf("key action requires non-empty key")
		}
		if _, err := input.NormalizeCombo(*a.Key); err != nil {
			return err
		}
		return nil

	case ActType:
		if a.Text == nil || *a.Text == "" {
			return fmt.Errorf("type action requires non-empty text")
		}
		if err := checkEnum("input_mode", a.InputMode, "paste", "keys"); err != nil {
			return err
		}
		if a.InputMode == "keys" {
			for _, r := range *a.Text {
				if _, err := input.KeyComboForChar(r); err != nil {
					return err
				}
			}
		}
		return nil

	case ActWait:
		if a.DurationMs == nil {
			return fmt.Errorf("wait requires duration_ms")
		}
		if *a.DurationMs <= 0 || *a.DurationMs > MaxWaitMs {
			return fmt.Errorf("wait duration_ms must be in (0, %d], got %d", MaxWaitMs, *a.DurationMs)
		}
		return nil

	case ActActivate:
		hasWin := a.WindowID != nil && *a.WindowID != 0
		hasApp := a.App != nil && strings.TrimSpace(*a.App) != ""
		if !hasWin && !hasApp {
			return fmt.Errorf("activate action requires window_id or non-empty app")
		}
		return nil

	case ActLaunch:
		if a.App == nil || strings.TrimSpace(*a.App) == "" {
			return fmt.Errorf("launch action requires non-empty app")
		}
		if a.TimeoutMs == nil {
			return fmt.Errorf("launch requires timeout_ms")
		}
		if *a.TimeoutMs <= 0 || *a.TimeoutMs > MaxLaunchTimeoutMs {
			return fmt.Errorf("launch timeout_ms must be in (0, %d], got %d", MaxLaunchTimeoutMs, *a.TimeoutMs)
		}
		if len(a.Args) > MaxLaunchArgs {
			return fmt.Errorf("launch supports at most %d args, got %d", MaxLaunchArgs, len(a.Args))
		}
		return nil

	case ActClickText, ActWaitForText:
		if a.Text == nil || strings.TrimSpace(*a.Text) == "" {
			return fmt.Errorf("%s requires non-empty text", a.Type)
		}
		if err := checkEnum("match_mode", a.MatchMode, "exact", "contains"); err != nil {
			return err
		}
		if err := checkEnum("scope", a.Scope, "window", "screen"); err != nil {
			return err
		}
		if err := checkEnum("region", a.Region, "top", "bottom", "left", "right", "center"); err != nil {
			return err
		}
		if a.Type == ActClickText {
			if err := checkEnum("button", a.Button, "left", "double", "right"); err != nil {
				return err
			}
			for _, off := range []*float64{a.OffsetX, a.OffsetY} {
				if off != nil && (math.IsNaN(*off) || math.IsInf(*off, 0) || *off < -1 || *off > 1) {
					return fmt.Errorf("click_text offset out of normalized bounds [-1,1]: %v", *off)
				}
			}
			return nil
		}
		return checkTimeout()

	case ActClickNear:
		if a.Anchor == nil || strings.TrimSpace(*a.Anchor) == "" {
			return fmt.Errorf("click_near requires non-empty anchor")
		}
		if a.Direction != "" {
			if err := checkEnum("direction", a.Direction, "right", "left", "below", "above"); err != nil {
				return fmt.Errorf("click_near invalid direction %q (want right, left, below, or above)", a.Direction)
			}
		}
		if a.Kind != "" {
			if err := checkEnum("kind", a.Kind, "any", "icon", "control", "a11y", "input"); err != nil {
				return fmt.Errorf("click_near invalid kind %q (want any, icon, control, a11y, or input)", a.Kind)
			}
		}
		if a.Index != nil && *a.Index < 0 {
			return fmt.Errorf("click_near index must be >= 0, got %d", *a.Index)
		}
		if err := checkEnum("match_mode", a.MatchMode, "exact", "contains"); err != nil {
			return err
		}
		if err := checkEnum("scope", a.Scope, "window", "screen"); err != nil {
			return err
		}
		if err := checkEnum("region", a.Region, "top", "bottom", "left", "right", "center"); err != nil {
			return err
		}
		if err := checkEnum("button", a.Button, "left", "double", "right"); err != nil {
			return err
		}
		return nil

	case ActWaitForChange:
		return checkTimeout()

	case ActDone, ActFail:
		return nil

	default:
		return fmt.Errorf("unknown action type %q", a.Type)
	}
}

// NormToScreen converts normalized [0,1] monitor coordinates to X11 root pixel coordinates.
func NormToScreen(nx, ny float64, monX, monY, monW, monH int) (int, int) {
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

	px := monX + int(math.Round(nx*float64(monW-1)))
	py := monY + int(math.Round(ny*float64(monH-1)))
	return px, py
}

// Signature returns a compact canonical string for loop/repetition detection.
func (a Action) Signature() string {
	var b strings.Builder
	b.WriteString(string(a.Type))
	if a.X != nil && a.Y != nil {
		fmt.Fprintf(&b, "@%d,%d", int(math.Round(*a.X*1000)), int(math.Round(*a.Y*1000)))
	}
	if a.EndX != nil && a.EndY != nil {
		fmt.Fprintf(&b, "->%d,%d", int(math.Round(*a.EndX*1000)), int(math.Round(*a.EndY*1000)))
	}
	if len(a.Points) > 0 {
		h := fnv.New32a()
		for _, p := range a.Points {
			fmt.Fprintf(h, "%.6f,%.6f;", p.X, p.Y)
		}
		fmt.Fprintf(&b, ":path=%d:%08x", len(a.Points), h.Sum32())
	}
	if a.Curve != "" && a.Curve != "linear" {
		fmt.Fprintf(&b, ":curve=%s", a.Curve)
	}
	if a.Button != "" && a.Button != "left" {
		fmt.Fprintf(&b, ":btn=%s", a.Button)
	}
	if a.InputMode != "" && a.InputMode != "paste" {
		fmt.Fprintf(&b, ":input=%s", a.InputMode)
	}
	if len(a.Args) > 0 {
		fmt.Fprintf(&b, ":args=%q", a.Args)
	}
	if a.DX != nil || a.DY != nil {
		dx, dy := 0, 0
		if a.DX != nil {
			dx = *a.DX
		}
		if a.DY != nil {
			dy = *a.DY
		}
		fmt.Fprintf(&b, ":%d,%d", dx, dy)
	}
	if a.Key != nil {
		fmt.Fprintf(&b, ":%s", *a.Key)
	}
	if a.Anchor != nil {
		fmt.Fprintf(&b, ":anchor=%q:%s", *a.Anchor, a.Direction)
	}
	if a.Text != nil {
		fmt.Fprintf(&b, ":%q", *a.Text)
	}
	if a.App != nil {
		fmt.Fprintf(&b, ":%q", *a.App)
	}
	if a.WindowID != nil && *a.WindowID != 0 {
		fmt.Fprintf(&b, "#0x%x", *a.WindowID)
	}
	if a.Region != "" {
		fmt.Fprintf(&b, ":region=%s", a.Region)
	}
	if a.Occurrence != nil {
		fmt.Fprintf(&b, ":occ=%d", *a.Occurrence)
	}
	return b.String()
}

// Redacted returns a copy safe for logs and audit files: typed text is replaced
// with a length marker so secrets typed by the model are not persisted.
func (a Action) Redacted() Action {
	if a.Type == ActType && a.Text != nil {
		mask := fmt.Sprintf("[REDACTED %d chars]", utf8.RuneCountInString(*a.Text))
		a.Text = &mask
	}
	return a
}
