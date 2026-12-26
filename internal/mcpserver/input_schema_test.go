package mcpserver

import (
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// ActionInput and SequenceStep embed ActionParams; the MCP SDK must flatten
// those fields into the tool input schema so the JSON contract stays identical.
func TestEmbeddedActionParamsFlattenIntoSchema(t *testing.T) {
	actionSchema, err := jsonschema.For[ActionInput](nil)
	if err != nil {
		t.Fatalf("ActionInput schema: %v", err)
	}
	for _, prop := range []string{"type", "x", "y", "end_x", "end_y", "points", "curve", "duration_ms", "button", "text", "input_mode", "window_id", "args", "timeout_ms", "anchor", "mark_id", "confirm_danger_zone", "screenshot_scope", "crop_x", "crop_y", "crop_w", "crop_h", "include_ocr", "ocr_max_items"} {
		if _, ok := actionSchema.Properties[prop]; !ok {
			t.Errorf("ActionInput schema missing %q; embedded ActionParams were not flattened", prop)
		}
	}

	seqSchema, err := jsonschema.For[SequenceInput](nil)
	if err != nil {
		t.Fatalf("SequenceInput schema: %v", err)
	}
	steps, ok := seqSchema.Properties["steps"]
	if !ok || steps.Items == nil {
		t.Fatalf("SequenceInput schema missing steps items: %#v", seqSchema.Properties)
	}
	for _, prop := range []string{"type", "anchor", "mark_id", "expect_change", "delay_ms"} {
		if _, ok := steps.Items.Properties[prop]; !ok {
			t.Errorf("SequenceStep schema missing %q; embedded ActionParams were not flattened", prop)
		}
	}

	stateSchema, err := jsonschema.For[StateInput](nil)
	if err != nil {
		t.Fatalf("StateInput schema: %v", err)
	}
	for _, prop := range []string{"scope", "window_only", "ocr_max_items"} {
		if _, ok := stateSchema.Properties[prop]; !ok {
			t.Errorf("StateInput schema missing %q", prop)
		}
	}
	appsSchema, err := jsonschema.For[AppsInput](nil)
	if err != nil {
		t.Fatalf("AppsInput schema: %v", err)
	}
	if _, ok := appsSchema.Properties["limit"]; !ok {
		t.Error("AppsInput schema missing limit")
	}
}
