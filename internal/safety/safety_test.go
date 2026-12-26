package safety

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/x11"
)

func TestSafetyGate(t *testing.T) {
	cfg := DefaultSafetyConfig()
	cfg.ConfirmTimeout = 50 * time.Millisecond
	var out bytes.Buffer
	gate := NewSafetyGate(cfg, strings.NewReader("y\n"), &out)

	// Blocked key combo (with alias & reordered modifiers).
	k := "F4+Alt"
	dec := gate.Evaluate(action.Action{Type: action.ActKey, Key: &k})
	if dec.Verdict != VerdictBlock {
		t.Fatalf("expected alt+f4 blocked, got %+v", dec)
	}

	// Click in top system panel requires confirmation.
	x, y := 0.5, 0.01
	dec = gate.Evaluate(action.Action{Type: action.ActClick, X: &x, Y: &y})
	if dec.Verdict != VerdictConfirm {
		t.Fatalf("expected top panel click confirm, got %+v", dec)
	}

	ok, err := gate.ConfirmInTerminal(context.Background(), action.Action{Type: action.ActClick, X: &x, Y: &y}, dec.Reason)
	if err != nil || !ok {
		t.Fatalf("expected terminal confirm yes, got ok=%v err=%v", ok, err)
	}

	// Normal click allowed.
	ny := 0.5
	dec = gate.Evaluate(action.Action{Type: action.ActClick, X: &x, Y: &ny})
	if dec.Verdict != VerdictAllow {
		t.Fatalf("expected center click allow, got %+v", dec)
	}

	// Stroke touching the top panel requires confirmation even if only a waypoint is inside.
	stroke := action.Action{
		Type:   action.ActStroke,
		Points: []action.Point{{X: 0.5, Y: 0.5}, {X: 0.5, Y: 0.01}, {X: 0.8, Y: 0.5}},
	}
	dec = gate.Evaluate(stroke)
	if dec.Verdict != VerdictConfirm || !strings.Contains(dec.Reason, "stroke intersects danger zone") {
		t.Fatalf("expected stroke danger-zone confirm, got %+v", dec)
	}

	// Fail-safe corner check.
	mon := x11.Monitor{X: 1920, Y: 0, Width: 1920, Height: 1080}
	if err := gate.CheckFailSafe(1922, 3, mon); !errors.Is(err, ErrEmergencyStop) {
		t.Fatalf("expected ErrEmergencyStop in corner, got %v", err)
	}
	if err := gate.CheckFailSafe(2500, 500, mon); err != nil {
		t.Fatalf("unexpected fail-safe trigger at center: %v", err)
	}
}

func TestConfirmInTerminalTimeoutDoesNotStealNextInput(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	cfg := DefaultSafetyConfig()
	cfg.ConfirmTimeout = 20 * time.Millisecond
	var out bytes.Buffer
	gate := NewSafetyGate(cfg, pr, &out)

	x, y := 0.5, 0.01
	act := action.Action{Type: action.ActClick, X: &x, Y: &y}

	// First prompt times out -> denied.
	ok, err := gate.ConfirmInTerminal(context.Background(), act, "danger zone")
	if err != nil || ok {
		t.Fatalf("expected timeout deny, got ok=%v err=%v", ok, err)
	}

	// Second prompt gets fresh user "y\n" -> must NOT be stolen by any leaked goroutine.
	go func() {
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte("y\n"))
	}()
	ok, err = gate.ConfirmInTerminal(context.Background(), act, "danger zone")
	if err != nil || !ok {
		t.Fatalf("expected second confirm to succeed after prior timeout, got ok=%v err=%v", ok, err)
	}
}
