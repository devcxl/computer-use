package action

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"computer-use/internal/input"
)

// ActionType enumerates all supported desktop actions.
type ActionType string

const (
	ActClick       ActionType = "click"
	ActDoubleClick ActionType = "double_click"
	ActRightClick  ActionType = "right_click"
	ActDrag        ActionType = "drag"
	ActScroll      ActionType = "scroll"
	ActKey         ActionType = "key"
	ActType        ActionType = "type"
	ActWait        ActionType = "wait"
	ActActivate      ActionType = "activate"
	ActClickText     ActionType = "click_text"
	ActClickNear     ActionType = "click_near"
	ActWaitForText   ActionType = "wait_for_text"
	ActWaitForChange ActionType = "wait_for_change"
	ActDone          ActionType = "done"
	ActFail          ActionType = "fail"
)

const (
	DefaultWaitMs        = 1000
	MaxWaitMs            = 10000
	DefaultWaitForTextMs = 5000
	MaxWaitForTextMs     = 30000
)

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
	DX         *int       `json:"dx,omitempty"`
	DY         *int       `json:"dy,omitempty"`
	Text       *string    `json:"text,omitempty"`
	Key        *string    `json:"key,omitempty"`
	DurationMs *int       `json:"duration_ms,omitempty"`
	WindowID   *uint32    `json:"window_id,omitempty"`
	App        *string    `json:"app,omitempty"`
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

	if act.Type == ActKey && act.Key != nil {
		norm, err := input.NormalizeCombo(*act.Key)
		if err != nil {
			return Action{}, fmt.Errorf("normalize key %q: %w", *act.Key, err)
		}
		act.Key = &norm
	}

	if act.Type == ActWait && act.DurationMs == nil {
		d := DefaultWaitMs
		act.DurationMs = &d
	}
	if (act.Type == ActWaitForText || act.Type == ActWaitForChange) && act.TimeoutMs == nil {
		d := DefaultWaitForTextMs
		act.TimeoutMs = &d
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
	default:
		return fmt.Errorf("unknown coord_scale %q", scale)
	}
	return nil
}

// Validate checks semantic correctness of all required fields and coordinate bounds.
func (a *Action) Validate() error {
	checkPoint := func(name string, x, y *float64) error {
		if x == nil || y == nil {
			return fmt.Errorf("%s requires %s coordinates", a.Type, name)
		}
		if math.IsNaN(*x) || math.IsInf(*x, 0) || math.IsNaN(*y) || math.IsInf(*y, 0) {
			return fmt.Errorf("%s %s coordinates must be finite", a.Type, name)
		}
		if *x < 0 || *x > 1 || *y < 0 || *y > 1 {
			return fmt.Errorf("%s %s coordinates out of bounds [0,1]: (%.4f, %.4f)", a.Type, name, *x, *y)
		}
		return nil
	}

	switch a.Type {
	case ActClick, ActDoubleClick, ActRightClick:
		return checkPoint("target", a.X, a.Y)

	case ActDrag:
		if err := checkPoint("start", a.X, a.Y); err != nil {
			return err
		}
		return checkPoint("end", a.EndX, a.EndY)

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
		norm, err := input.NormalizeCombo(*a.Key)
		if err != nil {
			return err
		}
		a.Key = &norm
		return nil

	case ActType:
		if a.Text == nil || *a.Text == "" {
			return fmt.Errorf("type action requires non-empty text")
		}
		return nil

	case ActWait:
		if a.DurationMs == nil {
			d := DefaultWaitMs
			a.DurationMs = &d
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
		if a.App != nil {
			trimmed := strings.TrimSpace(*a.App)
			a.App = &trimmed
		}
		return nil

	case ActClickText, ActWaitForText:
		if a.Text == nil || strings.TrimSpace(*a.Text) == "" {
			return fmt.Errorf("%s requires non-empty text", a.Type)
		}
		if a.MatchMode != "" {
			a.MatchMode = strings.ToLower(strings.TrimSpace(a.MatchMode))
			if a.MatchMode != "exact" && a.MatchMode != "contains" {
				return fmt.Errorf("%s invalid match_mode %q (want exact or contains)", a.Type, a.MatchMode)
			}
		}
		if a.Scope != "" {
			a.Scope = strings.ToLower(strings.TrimSpace(a.Scope))
			if a.Scope != "window" && a.Scope != "screen" {
				return fmt.Errorf("%s invalid scope %q (want window or screen)", a.Type, a.Scope)
			}
		}
		if a.Region != "" {
			a.Region = strings.ToLower(strings.TrimSpace(a.Region))
			switch a.Region {
			case "top", "bottom", "left", "right", "center":
			default:
				return fmt.Errorf("%s invalid region %q", a.Type, a.Region)
			}
		}
		if a.Type == ActClickText {
			if a.Button != "" {
				a.Button = strings.ToLower(strings.TrimSpace(a.Button))
				if a.Button != "left" && a.Button != "double" && a.Button != "right" {
					return fmt.Errorf("click_text invalid button %q (want left, double, or right)", a.Button)
				}
			}
			for _, off := range []*float64{a.OffsetX, a.OffsetY} {
				if off != nil && (math.IsNaN(*off) || math.IsInf(*off, 0) || *off < -1 || *off > 1) {
					return fmt.Errorf("click_text offset out of normalized bounds [-1,1]: %v", *off)
				}
			}
		} else {
			if a.TimeoutMs == nil {
				d := DefaultWaitForTextMs
				a.TimeoutMs = &d
			}
			if *a.TimeoutMs <= 0 || *a.TimeoutMs > MaxWaitForTextMs {
				return fmt.Errorf("wait_for_text timeout_ms must be in (0, %d], got %d", MaxWaitForTextMs, *a.TimeoutMs)
			}
		}
		return nil

	case ActClickNear:
		// Forgiving alias: accept text as anchor if anchor is omitted.
		if (a.Anchor == nil || strings.TrimSpace(*a.Anchor) == "") && a.Text != nil && strings.TrimSpace(*a.Text) != "" {
			cp := strings.TrimSpace(*a.Text)
			a.Anchor = &cp
		}
		if a.Anchor == nil || strings.TrimSpace(*a.Anchor) == "" {
			return fmt.Errorf("click_near requires non-empty anchor")
		}
		a.Direction = strings.ToLower(strings.TrimSpace(a.Direction))
		if a.Direction == "" {
			a.Direction = "right"
		}
		switch a.Direction {
		case "right", "left", "below", "above":
		default:
			return fmt.Errorf("click_near invalid direction %q (want right, left, below, or above)", a.Direction)
		}
		a.Kind = strings.ToLower(strings.TrimSpace(a.Kind))
		if a.Kind == "" {
			a.Kind = "any"
		}
		switch a.Kind {
		case "any", "icon", "control", "a11y", "input":
		default:
			return fmt.Errorf("click_near invalid kind %q (want any, icon, control, a11y, or input)", a.Kind)
		}
		if a.Index != nil && *a.Index < 0 {
			return fmt.Errorf("click_near index must be >= 0, got %d", *a.Index)
		}
		if a.MatchMode != "" {
			a.MatchMode = strings.ToLower(strings.TrimSpace(a.MatchMode))
			if a.MatchMode != "exact" && a.MatchMode != "contains" {
				return fmt.Errorf("click_near invalid match_mode %q (want exact or contains)", a.MatchMode)
			}
		}
		if a.Scope != "" {
			a.Scope = strings.ToLower(strings.TrimSpace(a.Scope))
			if a.Scope != "window" && a.Scope != "screen" {
				return fmt.Errorf("click_near invalid scope %q (want window or screen)", a.Scope)
			}
		}
		if a.Region != "" {
			a.Region = strings.ToLower(strings.TrimSpace(a.Region))
			switch a.Region {
			case "top", "bottom", "left", "right", "center":
			default:
				return fmt.Errorf("click_near invalid region %q", a.Region)
			}
		}
		if a.Button != "" {
			a.Button = strings.ToLower(strings.TrimSpace(a.Button))
			if a.Button != "left" && a.Button != "double" && a.Button != "right" {
				return fmt.Errorf("click_near invalid button %q (want left, double, or right)", a.Button)
			}
		}
		return nil

	case ActWaitForChange:
		if a.TimeoutMs == nil {
			d := DefaultWaitForTextMs
			a.TimeoutMs = &d
		}
		if *a.TimeoutMs <= 0 || *a.TimeoutMs > MaxWaitForTextMs {
			return fmt.Errorf("wait_for_change timeout_ms must be in (0, %d], got %d", MaxWaitForTextMs, *a.TimeoutMs)
		}
		return nil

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
