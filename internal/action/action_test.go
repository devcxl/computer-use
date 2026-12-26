package action

import (
	"math"
	"testing"
)

func TestParseJSONAndScales(t *testing.T) {
	rawMarkdown := "Here is the next action:\n```json\n{\"type\":\"click\",\"x\":500,\"y\":250,\"thought\":\"click button\",\"reason\":\"open menu\"}\n```\nDone."
	act, err := ParseJSON(rawMarkdown, ScaleGrid1000, 1280, 720)
	if err != nil {
		t.Fatalf("ParseJSON grid_1000 failed: %v", err)
	}
	if act.Type != ActClick {
		t.Fatalf("got type %q, want click", act.Type)
	}
	if math.Abs(*act.X-0.5) > 1e-6 || math.Abs(*act.Y-0.25) > 1e-6 {
		t.Fatalf("unexpected normalized coords: (%v, %v)", *act.X, *act.Y)
	}

	rawPixel := `{"type":"drag","x":128,"y":360,"end_x":640,"end_y":720,"reason":"select text"}`
	dragAct, err := ParseJSON(rawPixel, ScalePixel, 1280, 720)
	if err != nil {
		t.Fatalf("ParseJSON pixel failed: %v", err)
	}
	if math.Abs(*dragAct.X-0.1) > 1e-6 || math.Abs(*dragAct.EndX-0.5) > 1e-6 || math.Abs(*dragAct.EndY-1.0) > 1e-6 {
		t.Fatalf("unexpected drag coords: start=(%v,%v) end=(%v,%v)", *dragAct.X, *dragAct.Y, *dragAct.EndX, *dragAct.EndY)
	}

	rawKey := `{"type":"key","key":"Shift+Control+V","thought":"paste in terminal"}`
	keyAct, err := ParseJSON(rawKey, ScaleNormalized1, 0, 0)
	if err != nil {
		t.Fatalf("ParseJSON key failed: %v", err)
	}
	if *keyAct.Key != "ctrl+shift+v" {
		t.Fatalf("got key %q, want ctrl+shift+v", *keyAct.Key)
	}

	// Ensure strings containing braces don't break object extraction.
	rawBraces := `prefix {"type":"type","text":"hello {world} \"quoted\"","reason":"type json"} trailing`
	typeAct, err := ParseJSON(rawBraces, ScaleNormalized1, 0, 0)
	if err != nil {
		t.Fatalf("ParseJSON with braces failed: %v", err)
	}
	if *typeAct.Text != `hello {world} "quoted"` {
		t.Fatalf("got text %q", *typeAct.Text)
	}
}

func TestActivateValidationAndSignature(t *testing.T) {
	app := " wechat "
	act, err := NormalizeAndValidate(Action{Type: ActActivate, App: &app}, ScaleGrid1000, 896, 504)
	if err != nil {
		t.Fatalf("valid activate app rejected: %v", err)
	}
	if act.App == nil || *act.App != "wechat" {
		t.Fatalf("expected trimmed app, got %v", act.App)
	}
	if _, err := NormalizeAndValidate(Action{Type: ActActivate}, ScaleGrid1000, 896, 504); err == nil {
		t.Fatalf("expected error when activate has neither window_id nor app")
	}
	id := uint32(42)
	act, err = NormalizeAndValidate(Action{Type: ActActivate, WindowID: &id}, ScaleGrid1000, 896, 504)
	if err != nil {
		t.Fatalf("valid activate window_id rejected: %v", err)
	}
	if act.Signature() != "activate#0x2a" {
		t.Fatalf("unexpected signature %q", act.Signature())
	}
}

func TestValidateRejectsInvalid(t *testing.T) {
	badCases := []string{
		`{"type":"click","x":1.2,"y":0.5}`,
		`{"type":"click","x":0.5}`,
		`{"type":"drag","x":0.1,"y":0.1}`,
		`{"type":"scroll","x":0.5,"y":0.5,"dx":0,"dy":0}`,
		`{"type":"type","text":""}`,
		`{"type":"wait","duration_ms":99999}`,
		`{"type":"unknown_act"}`,
		`not json at all`,
	}
	for _, raw := range badCases {
		if _, err := ParseJSON(raw, ScaleNormalized1, 1000, 1000); err == nil {
			t.Errorf("expected error for %s, got nil", raw)
		}
	}
}

func TestNormToScreen(t *testing.T) {
	px, py := NormToScreen(0.0, 0.0, 1920, 0, 1920, 1080)
	if px != 1920 || py != 0 {
		t.Fatalf("origin got (%d,%d), want (1920,0)", px, py)
	}
	px, py = NormToScreen(1.0, 1.0, 1920, 0, 1920, 1080)
	if px != 3839 || py != 1079 {
		t.Fatalf("bottom-right got (%d,%d), want (3839,1079)", px, py)
	}
	px, py = NormToScreen(0.5, 0.5, 0, 0, 1920, 1080)
	if px != 960 || py != 540 {
		t.Fatalf("center got (%d,%d), want (960,540)", px, py)
	}
}

func TestClickTextAndWaitForTextValidation(t *testing.T) {
	act, err := ParseJSON(`{"type":"click_text","text":"标题","region":"bottom","offset_x":100,"offset_y":-20,"button":"double"}`, ScaleGrid1000, 0, 0)
	if err != nil {
		t.Fatalf("ParseJSON click_text failed: %v", err)
	}
	if act.Type != ActClickText || math.Abs(*act.OffsetX-0.1) > 1e-6 || math.Abs(*act.OffsetY-(-0.02)) > 1e-6 {
		t.Fatalf("unexpected click_text action: %+v", act)
	}

	wt, err := ParseJSON(`{"type":"wait_for_text","text":"发布成功"}`, ScaleGrid1000, 0, 0)
	if err != nil {
		t.Fatalf("ParseJSON wait_for_text failed: %v", err)
	}
	if *wt.TimeoutMs != DefaultWaitForTextMs {
		t.Fatalf("expected default timeout %d, got %d", DefaultWaitForTextMs, *wt.TimeoutMs)
	}

	if _, err := ParseJSON(`{"type":"click_text","text":"ok","region":"invalid"}`, ScaleGrid1000, 0, 0); err == nil {
		t.Fatalf("expected error for invalid region")
	}
	if _, err := ParseJSON(`{"type":"wait_for_text","text":"ok","timeout_ms":99999}`, ScaleGrid1000, 0, 0); err == nil {
		t.Fatalf("expected error for excessive timeout_ms")
	}
}

func TestMoveDragStrokeValidationAndScaling(t *testing.T) {
	// Move defaults to a smooth 200ms trajectory.
	move, err := ParseJSON(`{"type":"move","x":500,"y":250}`, ScaleGrid1000, 0, 0)
	if err != nil {
		t.Fatalf("ParseJSON move failed: %v", err)
	}
	if move.Type != ActMove || *move.DurationMs != DefaultMoveMs || math.Abs(*move.X-0.5) > 1e-6 {
		t.Fatalf("unexpected move action: %+v", move)
	}
	hover, err := ParseJSON(`{"type":"hover","x":100,"y":100,"duration_ms":50}`, ScaleGrid1000, 0, 0)
	if err != nil || hover.Type != ActMove || *hover.DurationMs != 50 {
		t.Fatalf("hover alias failed: %+v err=%v", hover, err)
	}

	// Drag accepts waypoints, duration, button, and curve; points scale with coord_scale.
	drag, err := ParseJSON(`{"type":"drag","x":100,"y":100,"end_x":500,"end_y":500,"points":[{"x":200,"y":300}],"duration_ms":600,"button":"right","curve":"smooth"}`, ScaleGrid1000, 0, 0)
	if err != nil {
		t.Fatalf("ParseJSON drag with points failed: %v", err)
	}
	if len(drag.Points) != 1 || math.Abs(drag.Points[0].X-0.2) > 1e-6 || math.Abs(drag.Points[0].Y-0.3) > 1e-6 {
		t.Fatalf("unexpected normalized drag waypoint: %+v", drag.Points)
	}
	if drag.Button != "right" || drag.Curve != "smooth" || *drag.DurationMs != 600 {
		t.Fatalf("unexpected drag options: %+v", drag)
	}

	// Stroke scales every path point from pixels and defaults duration/button/curve.
	stroke, err := ParseJSON(`{"type":"stroke","points":[{"x":128,"y":72},{"x":640,"y":360},{"x":1280,"y":720}]}`, ScalePixel, 1280, 720)
	if err != nil {
		t.Fatalf("ParseJSON stroke failed: %v", err)
	}
	if stroke.Type != ActStroke || len(stroke.Points) != 3 || *stroke.DurationMs != DefaultStrokeMs {
		t.Fatalf("unexpected stroke action: %+v", stroke)
	}
	if math.Abs(stroke.Points[2].X-1.0) > 1e-6 || math.Abs(stroke.Points[2].Y-1.0) > 1e-6 {
		t.Fatalf("stroke points not scaled: %+v", stroke.Points)
	}

	// draw alias + x/y/end fallback.
	draw, err := ParseJSON(`{"type":"draw","x":100,"y":100,"end_x":900,"end_y":900}`, ScaleGrid1000, 0, 0)
	if err != nil || draw.Type != ActStroke || len(draw.Points) != 2 {
		t.Fatalf("draw alias failed: %+v err=%v", draw, err)
	}

	// Signature must distinguish different stroke paths.
	other, err := ParseJSON(`{"type":"stroke","points":[{"x":128,"y":72},{"x":640,"y":360},{"x":1000,"y":720}]}`, ScalePixel, 1280, 720)
	if err != nil {
		t.Fatalf("ParseJSON second stroke failed: %v", err)
	}
	if stroke.Signature() == other.Signature() {
		t.Fatalf("different stroke paths produced identical signature %q", stroke.Signature())
	}

	// Invalid inputs.
	badCases := []string{
		`{"type":"stroke"}`,
		`{"type":"stroke","points":[{"x":0.5,"y":0.5}]}`,
		`{"type":"stroke","points":[{"x":0.5,"y":0.5},{"x":1.2,"y":0.5}]}`,
		`{"type":"stroke","points":[{"x":0.5,"y":0.5},{"x":0.5,"y":0.5}],"curve":"bezier"}`,
		`{"type":"stroke","points":[{"x":0.5,"y":0.5},{"x":0.5,"y":0.5}],"button":"double"}`,
		`{"type":"stroke","points":[{"x":0.5,"y":0.5},{"x":0.5,"y":0.5}],"duration_ms":99999}`,
		`{"type":"drag","x":0.1,"y":0.1,"end_x":0.9,"end_y":0.9,"curve":"invalid"}`,
		`{"type":"drag","x":0.1,"y":0.1,"end_x":0.9,"end_y":0.9,"button":"double"}`,
		`{"type":"drag","x":0.1,"y":0.1,"end_x":0.9,"end_y":0.9,"duration_ms":0}`,
		`{"type":"move","x":0.5,"y":0.5,"duration_ms":0}`,
		`{"type":"move","x":0.5,"y":0.5,"duration_ms":99999}`,
	}
	for _, raw := range badCases {
		if _, err := ParseJSON(raw, ScaleNormalized1, 1000, 1000); err == nil {
			t.Errorf("expected error for %s, got nil", raw)
		}
	}

	// Launch defaults timeout and accepts args; invalid launch inputs fail.
	launch, err := ParseJSON(`{"type":"launch","app":" baidunetdisk ","args":["--foo"]}`, ScaleGrid1000, 0, 0)
	if err != nil {
		t.Fatalf("ParseJSON launch failed: %v", err)
	}
	if launch.Type != ActLaunch || *launch.App != "baidunetdisk" || *launch.TimeoutMs != DefaultLaunchTimeoutMs || len(launch.Args) != 1 {
		t.Fatalf("unexpected launch action: %+v", launch)
	}
	for _, raw := range []string{
		`{"type":"launch"}`,
		`{"type":"launch","app":"x","timeout_ms":0}`,
		`{"type":"launch","app":"x","timeout_ms":99999}`,
	} {
		if _, err := ParseJSON(raw, ScaleNormalized1, 1000, 1000); err == nil {
			t.Errorf("expected error for %s", raw)
		}
	}

	// type input_mode: paste default, keys validates ASCII.
	paste, err := ParseJSON(`{"type":"type","text":"你好"}`, ScaleNormalized1, 0, 0)
	if err != nil || paste.InputMode != "paste" {
		t.Fatalf("unexpected paste type: %+v err=%v", paste, err)
	}
	keys, err := ParseJSON(`{"type":"type","text":"baidu 1","input_mode":"keys"}`, ScaleNormalized1, 0, 0)
	if err != nil || keys.InputMode != "keys" {
		t.Fatalf("unexpected keys type: %+v err=%v", keys, err)
	}
	if _, err := ParseJSON(`{"type":"type","text":"中文","input_mode":"keys"}`, ScaleNormalized1, 0, 0); err == nil {
		t.Fatalf("expected keys input_mode to reject non-ASCII text")
	}
	if _, err := ParseJSON(`{"type":"type","text":"ok","input_mode":"invalid"}`, ScaleNormalized1, 0, 0); err == nil {
		t.Fatalf("expected invalid input_mode error")
	}

	many := `{"type":"stroke","points":[`
	for i := 0; i <= MaxPathPoints; i++ {
		if i > 0 {
			many += ","
		}
		many += `{"x":0.5,"y":0.5}`
	}
	many += `]}`
	if _, err := ParseJSON(many, ScaleNormalized1, 1000, 1000); err == nil {
		t.Fatalf("expected error for too many path points")
	}
}
