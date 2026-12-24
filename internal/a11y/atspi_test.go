package a11y

import (
	"context"
	"image"
	"testing"

	"computer-use/internal/locate"
	"computer-use/internal/x11"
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

func TestEffectiveFilterRect(t *testing.T) {
	win := x11.WindowInfo{ID: 1, Bounds: &x11.WindowBounds{X: 100, Y: 100, Width: 400, Height: 300}}
	winRect := image.Rect(100, 100, 500, 400)
	clip := image.Rect(300, 200, 800, 600)
	got := effectiveFilterRect(clip, win)
	want := clip.Intersect(winRect)
	if got != want {
		t.Fatalf("effectiveFilterRect = %v, want %v", got, want)
	}
	if got := effectiveFilterRect(image.Rectangle{}, win); got != winRect {
		t.Fatalf("empty clip should use window bounds, got %v", got)
	}
	if got := effectiveFilterRect(clip, x11.WindowInfo{ID: 1}); got != clip {
		t.Fatalf("missing window bounds should use clip, got %v", got)
	}
	if got := effectiveFilterRect(image.Rectangle{}, x11.WindowInfo{}); !got.Empty() {
		t.Fatalf("both empty should be empty, got %v", got)
	}
}

func TestQueryWindowCanceledContext(t *testing.T) {
	p := NewATSPIProvider(DefaultConfig())
	defer p.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.QueryWindow(ctx, x11.WindowInfo{ID: 1}, image.Rectangle{}); err == nil {
		t.Fatal("expected canceled context to surface an error")
	}
}
