package safety

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/input"
	"computer-use/internal/locate"
	"computer-use/internal/x11"
)

// ErrEmergencyStop is returned when fail-safe corner or emergency hotkey triggers.
var ErrEmergencyStop = errors.New("emergency stop triggered")

// GateVerdict indicates how the safety gate handles a proposed action.
type GateVerdict string

const (
	VerdictAllow   GateVerdict = "allow"
	VerdictBlock   GateVerdict = "block"
	VerdictConfirm GateVerdict = "confirm"
)

// GateDecision captures the safety evaluation output.
type GateDecision struct {
	Verdict GateVerdict
	Reason  string
}

// DangerZone defines a normalized [0,1] rectangular region requiring human confirmation.
type DangerZone struct {
	Name string
	MinX float64
	MinY float64
	MaxX float64
	MaxY float64
}

func (z DangerZone) Contains(x, y float64) bool {
	return x >= z.MinX && x <= z.MaxX && y >= z.MinY && y <= z.MaxY
}

// SafetyConfig configures deterministic action gating and fail-safe parameters.
type SafetyConfig struct {
	BlockedCombos       []string
	DangerZones         []DangerZone
	ConfirmTextKeywords []string      // High-risk semantic targets requiring confirmation in click_text/click_near
	FailSafeCorner      int           // Pixels from primary monitor top-left (default 5)
	ConfirmTimeout      time.Duration // Default 30s
	AutoDenyHigh        bool          // If true, block confirmable actions without prompting
}

// DefaultSafetyConfig returns conservative defaults for an Xfce desktop.
func DefaultSafetyConfig() SafetyConfig {
	return SafetyConfig{
		BlockedCombos: []string{
			"ctrl+alt+delete",
			"ctrl+alt+backspace",
			"alt+f4",
			"super+l",
			"ctrl+alt+l",
		},
		DangerZones: []DangerZone{
			// Typical top panel / window close corner in Xfce.
			{Name: "top_system_panel", MinX: 0.0, MinY: 0.0, MaxX: 1.0, MaxY: 0.032},
		},
		ConfirmTextKeywords: []string{
			"彻底删除",
			"永久删除",
			"确认删除",
			"删除账号",
			"注销账号",
			"注销账户",
			"清空全部",
			"确认支付",
			"立即付款",
			"确认转账",
			"delete account",
			"permanently delete",
			"format disk",
			"factory reset",
		},
		FailSafeCorner: 5,
		ConfirmTimeout: 30 * time.Second,
	}
}

type confirmRead struct {
	line string
	err  error
}

// SafetyGate enforces deterministic action allow/block/confirm rules and fail-safe checks.
type SafetyGate struct {
	cfg        SafetyConfig
	blocked    map[string]bool
	in         io.Reader
	out        io.Writer
	readOnce   sync.Once
	lineCh     chan confirmRead
	hadTimeout bool
}

// NewSafetyGate initializes a SafetyGate with normalized blocked key combinations.
func NewSafetyGate(cfg SafetyConfig, in io.Reader, out io.Writer) *SafetyGate {
	if cfg.FailSafeCorner <= 0 {
		cfg.FailSafeCorner = 5
	}
	if cfg.ConfirmTimeout <= 0 {
		cfg.ConfirmTimeout = 30 * time.Second
	}
	blocked := make(map[string]bool, len(cfg.BlockedCombos))
	for _, raw := range cfg.BlockedCombos {
		if norm, err := input.NormalizeCombo(raw); err == nil {
			blocked[norm] = true
		}
	}
	return &SafetyGate{
		cfg:     cfg,
		blocked: blocked,
		in:      in,
		out:     out,
	}
}

// CheckFailSafe returns ErrEmergencyStop if the pointer is within the top-left corner
// of the target monitor.
func (g *SafetyGate) CheckFailSafe(cursorX, cursorY int, mon x11.Monitor) error {
	relX := cursorX - mon.X
	relY := cursorY - mon.Y
	if relX >= 0 && relX <= g.cfg.FailSafeCorner && relY >= 0 && relY <= g.cfg.FailSafeCorner {
		return fmt.Errorf("%w: cursor entered top-left fail-safe corner (%d, %d)", ErrEmergencyStop, relX, relY)
	}
	return nil
}

// Evaluate inspects a validated Action and returns allow / block / confirm.
func (g *SafetyGate) Evaluate(act action.Action) GateDecision {
	if err := act.Normalize(); err != nil {
		return GateDecision{Verdict: VerdictBlock, Reason: err.Error()}
	}
	if err := act.Validate(); err != nil {
		return GateDecision{Verdict: VerdictBlock, Reason: err.Error()}
	}

	switch act.Type {
	case action.ActWait, action.ActDone, action.ActFail:
		return GateDecision{Verdict: VerdictAllow}

	case action.ActKey:
		if act.Key != nil && g.blocked[*act.Key] {
			return GateDecision{
				Verdict: VerdictBlock,
				Reason:  fmt.Sprintf("blocked dangerous key combo %q", *act.Key),
			}
		}
		return GateDecision{Verdict: VerdictAllow}

	case action.ActClick, action.ActDoubleClick, action.ActRightClick:
		if act.X != nil && act.Y != nil {
			for _, z := range g.cfg.DangerZones {
				if z.Contains(*act.X, *act.Y) {
					if g.cfg.AutoDenyHigh {
						return GateDecision{
							Verdict: VerdictBlock,
							Reason:  fmt.Sprintf("target (%.3f, %.3f) is inside danger zone %q", *act.X, *act.Y, z.Name),
						}
					}
					return GateDecision{
						Verdict: VerdictConfirm,
						Reason:  fmt.Sprintf("target (%.3f, %.3f) is inside danger zone %q", *act.X, *act.Y, z.Name),
					}
				}
			}
		}
		return GateDecision{Verdict: VerdictAllow}

	case action.ActDrag, action.ActStroke:
		points := make([]action.Point, 0, len(act.Points)+2)
		if act.X != nil && act.Y != nil {
			points = append(points, action.Point{X: *act.X, Y: *act.Y})
		}
		points = append(points, act.Points...)
		if act.EndX != nil && act.EndY != nil {
			points = append(points, action.Point{X: *act.EndX, Y: *act.EndY})
		}
		label := "drag"
		if act.Type == action.ActStroke {
			label = "stroke"
		}
		for _, z := range g.cfg.DangerZones {
			for _, p := range points {
				if z.Contains(p.X, p.Y) {
					reason := fmt.Sprintf("%s intersects danger zone %q", label, z.Name)
					if g.cfg.AutoDenyHigh {
						return GateDecision{Verdict: VerdictBlock, Reason: reason}
					}
					return GateDecision{Verdict: VerdictConfirm, Reason: reason}
				}
			}
		}
		return GateDecision{Verdict: VerdictAllow}

	case action.ActClickText, action.ActClickNear:
		label := ""
		if act.Type == action.ActClickText && act.Text != nil {
			label = *act.Text
		} else if act.Type == action.ActClickNear && act.Anchor != nil {
			label = *act.Anchor
		}
		return g.EvaluateLabel(label)

	default:
		return GateDecision{Verdict: VerdictAllow}
	}
}

// EvaluateLabel checks a resolved semantic target label (the OCR text actually
// matched, the AT-SPI label of the selected candidate, or the cached label of a
// mark_id target) against the configured destructive keyword list. Labels and
// keywords are normalized with locate.NormalizeText so full-width characters and
// collapsed whitespace cannot bypass the check.
func (g *SafetyGate) EvaluateLabel(label string) GateDecision {
	normLabel := locate.NormalizeText(label)
	if normLabel == "" {
		return GateDecision{Verdict: VerdictAllow}
	}
	for _, kw := range g.cfg.ConfirmTextKeywords {
		kwNorm := locate.NormalizeText(kw)
		if kwNorm != "" && strings.Contains(normLabel, kwNorm) {
			reason := fmt.Sprintf("semantic target %q matches high-risk keyword %q", label, kw)
			if g.cfg.AutoDenyHigh {
				return GateDecision{Verdict: VerdictBlock, Reason: reason}
			}
			return GateDecision{Verdict: VerdictConfirm, Reason: reason}
		}
	}
	return GateDecision{Verdict: VerdictAllow}
}

func (g *SafetyGate) startLineReader() {
	g.readOnce.Do(func() {
		g.lineCh = make(chan confirmRead, 1)
		go func() {
			defer close(g.lineCh)
			reader := bufio.NewReader(g.in)
			for {
				line, err := reader.ReadString('\n')
				g.lineCh <- confirmRead{line: line, err: err}
				if err != nil {
					return
				}
			}
		}()
	})
}

// ConfirmInTerminal prompts the human operator in the controlling terminal (never opening a GUI popup
// that would steal desktop focus). Defaults to deny on timeout, EOF, or context cancellation.
// Reuses a single background reader goroutine so timed-out prompts never leak or steal future input.
func (g *SafetyGate) ConfirmInTerminal(ctx context.Context, act action.Action, reason string) (bool, error) {
	if g.in == nil || g.out == nil {
		return false, nil
	}

	g.startLineReader()

	// Drain any stale input that arrived only after a previous prompt timed out.
	if g.hadTimeout {
		g.hadTimeout = false
	drain:
		for {
			select {
			case _, ok := <-g.lineCh:
				if !ok {
					return false, nil
				}
			default:
				break drain
			}
		}
	}

	fmt.Fprintf(g.out, "\n[SAFETY CONFIRM] %s\n  action: %s (%s)\n  Allow execution? [y/N] (timeout %s): ",
		reason, act.Signature(), act.Reason, g.cfg.ConfirmTimeout)

	timer := time.NewTimer(g.cfg.ConfirmTimeout)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		fmt.Fprintln(g.out, "\n[SAFETY CONFIRM] cancelled")
		return false, ctx.Err()
	case <-timer.C:
		g.hadTimeout = true
		fmt.Fprintln(g.out, "\n[SAFETY CONFIRM] timed out -> denied")
		return false, nil
	case res, ok := <-g.lineCh:
		if !ok || (res.err != nil && res.line == "") {
			return false, nil
		}
		ans := strings.ToLower(strings.TrimSpace(res.line))
		return ans == "y" || ans == "yes", nil
	}
}
