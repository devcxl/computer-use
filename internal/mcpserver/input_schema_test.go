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
	for _, prop := range []string{"type", "x", "y", "text", "anchor", "mark_id", "confirm_danger_zone"} {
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
}
