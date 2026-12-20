package x11

import (
	"testing"

	"github.com/jezek/xgb/xproto"
)

func TestIsKeymapComboPressed(t *testing.T) {
	keys := make([]byte, 32)
	setKC := func(kc xproto.Keycode) {
		keys[int(kc)/8] |= 1 << (uint(kc) % 8)
	}

	// Super_L=133, Super_R=134, F12=96
	groups := []KeycodeGroup{
		{133, 134},
		{96},
	}

	if IsKeymapComboPressed(keys, groups) {
		t.Fatalf("empty keymap should not match")
	}

	// Press only F12 -> not matched
	setKC(96)
	if IsKeymapComboPressed(keys, groups) {
		t.Fatalf("only F12 should not match")
	}

	// Press Super_R (right side modifier) + F12 -> matched
	setKC(134)
	if !IsKeymapComboPressed(keys, groups) {
		t.Fatalf("expected Super_R + F12 to match")
	}
}
