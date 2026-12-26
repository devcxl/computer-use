package mcpserver

import (
	"testing"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/input"
)

func TestDesktopActionTrajectoryActions(t *testing.T) {
	srv, _, fi, _ := newLabelTestServer(t, false, nil, nil)

	// Move: smooth cursor glide with explicit duration.
	p := callTool(t, srv, "desktop_action", map[string]any{
		"type": "move", "x": 500, "y": 250, "duration_ms": 150,
		"include_screenshot": false,
	})
	if p["status"] != statusOK {
		t.Fatalf("move status=%v reason=%v", p["status"], p["reason"])
	}
	if len(fi.moves) != 1 || fi.moves[0][0] < 499 || fi.moves[0][0] > 501 || fi.moves[0][1] < 249 || fi.moves[0][1] > 251 {
		t.Fatalf("unexpected move target: %v", fi.moves)
	}
	if fi.moveDurations[0] != 150*time.Millisecond {
		t.Fatalf("unexpected move duration: %v", fi.moveDurations[0])
	}

	// Stroke: freehand path with grid_1000 points, custom duration and right button.
	p = callTool(t, srv, "desktop_action", map[string]any{
		"type": "stroke",
		"points": []any{
			map[string]any{"x": 100, "y": 100},
			map[string]any{"x": 500, "y": 500},
			map[string]any{"x": 900, "y": 900},
		},
		"duration_ms": 600, "button": "right",
		"include_screenshot": false,
	})
	if p["status"] != statusOK {
		t.Fatalf("stroke status=%v reason=%v", p["status"], p["reason"])
	}
	if len(fi.paths) != 1 || len(fi.paths[0]) != 3 {
		t.Fatalf("unexpected stroke path: %v", fi.paths)
	}
	sp := fi.paths[0]
	if sp[0] != (input.Point{X: 100, Y: 100}) || sp[1] != (input.Point{X: 500, Y: 500}) || sp[2] != (input.Point{X: 899, Y: 899}) {
		t.Fatalf("unexpected stroke points: %v", sp)
	}
	if fi.pathButtons[0] != input.ButtonRight || fi.pathDurations[0] != 600*time.Millisecond {
		t.Fatalf("unexpected stroke options: button=%v duration=%v", fi.pathButtons[0], fi.pathDurations[0])
	}

	// Drag with an intermediate waypoint and smooth curve.
	p = callTool(t, srv, "desktop_action", map[string]any{
		"type": "drag", "x": 100, "y": 100, "end_x": 900, "end_y": 900,
		"points": []any{map[string]any{"x": 500, "y": 500}},
		"curve":  "smooth", "duration_ms": 300,
		"include_screenshot": false,
	})
	if p["status"] != statusOK {
		t.Fatalf("drag status=%v reason=%v", p["status"], p["reason"])
	}
	if len(fi.paths) != 2 {
		t.Fatalf("expected second path, got %d", len(fi.paths))
	}
	dp := fi.paths[1]
	if len(dp) <= 3 {
		t.Fatalf("expected smooth drag path to expand, got %d points", len(dp))
	}
	if dp[0] != (input.Point{X: 100, Y: 100}) || dp[len(dp)-1] != (input.Point{X: 899, Y: 899}) {
		t.Fatalf("drag endpoints wrong: first=%v last=%v", dp[0], dp[len(dp)-1])
	}
	if fi.pathButtons[1] != input.ButtonLeft || fi.pathDurations[1] != 300*time.Millisecond {
		t.Fatalf("unexpected drag options: button=%v duration=%v", fi.pathButtons[1], fi.pathDurations[1])
	}
}

func TestSequenceBudgetIncludesMotionDurations(t *testing.T) {
	zero := 0
	strokeMs, moveMs, dragMs := 400, 200, 250
	steps := []SequenceStep{
		{ActionParams: ActionParams{Type: "stroke"}, DelayMs: &zero},
		{ActionParams: ActionParams{Type: "move"}, DelayMs: &zero},
		{ActionParams: ActionParams{Type: "drag"}},
	}
	normalized := []action.Action{
		{Type: action.ActStroke, DurationMs: &strokeMs},
		{Type: action.ActMove, DurationMs: &moveMs},
		{Type: action.ActDrag, DurationMs: &dragMs},
	}
	base := 20 * time.Second
	got := estimateSequenceBudget(normalized, steps, 60*time.Millisecond, base)
	want := base + 3*2*time.Second + time.Duration(strokeMs+moveMs+dragMs)*time.Millisecond
	if got != want {
		t.Fatalf("budget = %s, want %s", got, want)
	}
}
