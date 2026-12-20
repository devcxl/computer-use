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
