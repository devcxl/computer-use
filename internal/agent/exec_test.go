package agent

import (
	"context"
	"testing"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/input"
	"computer-use/internal/x11"
)

func TestExecuteActionMoveDragStroke(t *testing.T) {
	mon := x11.Monitor{X: 0, Y: 0, Width: 101, Height: 101}
	win := x11.WindowInfo{WMClass: "test"}

	mi := &mockInput{}
	move := action.Action{Type: action.ActMove, X: f64(0.5), Y: f64(0.5)}
	if err := move.Normalize(); err != nil {
		t.Fatal(err)
	}
	if err := ExecuteAction(context.Background(), mi, mi, move, mon, win); err != nil {
		t.Fatalf("move: %v", err)
	}
	if len(mi.moves) != 1 || mi.moves[0] != [2]int{50, 50} || mi.moveDuration[0] != 200*time.Millisecond {
		t.Fatalf("unexpected MoveTo calls: %v durations=%v", mi.moves, mi.moveDuration)
	}

	// Drag with a waypoint: start -> waypoint -> end, custom button/duration.
	drag := action.Action{
		Type: action.ActDrag,
		X:    f64(0.0), Y: f64(0.0),
		EndX: f64(1.0), EndY: f64(1.0),
		Points: []action.Point{{X: 0.5, Y: 0.5}},
		Button: "middle", Curve: "linear",
	}
	if err := drag.Normalize(); err != nil {
		t.Fatal(err)
	}
	if err := ExecuteAction(context.Background(), mi, mi, drag, mon, win); err != nil {
		t.Fatalf("drag: %v", err)
	}
	if len(mi.paths) != 1 || len(mi.paths[0]) != 3 {
		t.Fatalf("unexpected drag path: %v", mi.paths)
	}
	if mi.paths[0][0] != (input.Point{X: 0, Y: 0}) || mi.paths[0][1] != (input.Point{X: 50, Y: 50}) || mi.paths[0][2] != (input.Point{X: 100, Y: 100}) {
		t.Fatalf("unexpected drag path points: %v", mi.paths[0])
	}
	if mi.pathButtons[0] != input.ButtonMiddle || mi.pathDuration[0] != 250*time.Millisecond {
		t.Fatalf("unexpected drag options: button=%v duration=%v", mi.pathButtons[0], mi.pathDuration[0])
	}

	// Smooth stroke expands the path while preserving endpoints.
	dur := 600
	stroke := action.Action{
		Type:       action.ActStroke,
		Points:     []action.Point{{X: 0.1, Y: 0.2}, {X: 0.5, Y: 0.5}, {X: 0.9, Y: 0.8}},
		Curve:      "smooth",
		Button:     "right",
		DurationMs: &dur,
	}
	if err := stroke.Normalize(); err != nil {
		t.Fatal(err)
	}
	if err := ExecuteAction(context.Background(), mi, mi, stroke, mon, win); err != nil {
		t.Fatalf("stroke: %v", err)
	}
	if len(mi.paths) != 2 {
		t.Fatalf("expected second path, got %d", len(mi.paths))
	}
	sp := mi.paths[1]
	if len(sp) <= 3 {
		t.Fatalf("expected smooth stroke to expand path, got %d points", len(sp))
	}
	if sp[0] != (input.Point{X: 10, Y: 20}) || sp[len(sp)-1] != (input.Point{X: 90, Y: 80}) {
		t.Fatalf("stroke endpoints wrong: first=%v last=%v", sp[0], sp[len(sp)-1])
	}
	if mi.pathButtons[1] != input.ButtonRight || mi.pathDuration[1] != 600*time.Millisecond {
		t.Fatalf("unexpected stroke options: button=%v duration=%v", mi.pathButtons[1], mi.pathDuration[1])
	}
}
