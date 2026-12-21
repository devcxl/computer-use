package a11y

import (
	"image"
	"testing"

	"computer-use/internal/locate"
)

func TestHasStateBitmask(t *testing.T) {
	// Set SHOWING (25), CHECKED (4), CHECKABLE (41 -> word 1, bit 9)
	states := []uint32{
		(1 << stateShowing) | (1 << stateChecked),
		1 << (stateCheckable - 32),
	}
	if !hasState(states, stateShowing) || !hasState(states, stateChecked) || !hasState(states, stateCheckable) {
		t.Fatalf("expected showing, checked, checkable to be set")
	}
	if hasState(states, stateFocused) || hasState(states, stateDefunct) {
		t.Fatalf("unexpected bits set")
	}
}

func TestMatchElementsAriaLabel(t *testing.T) {
	base := image.Rect(100, 50, 1100, 850)
	checked := true
	elems := []Element{
		{
			Role:        "button",
			Description: "复制密钥", // pure icon button with tooltip/aria-label only
			Box:         image.Rect(500, 300, 524, 324),
			Interactive: true,
		},
		{
			Role:        "switch",
			Name:        "无限配额",
			Box:         image.Rect(900, 480, 944, 504),
			Checked:     &checked,
			Interactive: true,
		},
		{
			Role:        "button",
			Name:        "复制密钥",
			Box:         image.Rect(500, 600, 524, 624),
			Disabled:    true, // disabled items should not match
			Interactive: true,
		},
	}

	cand, _, err := Match(elems, base, locate.Query{Text: "复制密钥"})
	if err != nil {
		t.Fatalf("expected match on icon description, got err: %v", err)
	}
	// Relative to base (100, 50), box is (400..424, 250..274) -> center (412, 262)
	if cand.CenterX != 412 || cand.CenterY != 262 {
		t.Fatalf("unexpected center (%d,%d), want (412,262)", cand.CenterX, cand.CenterY)
	}
}
