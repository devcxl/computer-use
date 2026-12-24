package input

import (
	"fmt"
	"slices"
	"strings"
)

// Modifier order used when canonicalizing key combinations.
var modifierOrder = []string{"ctrl", "shift", "alt", "super"}

var keyAliases = map[string]string{
	// Modifiers
	"control":   "ctrl",
	"ctl":       "ctrl",
	"ctrl_l":    "ctrl",
	"ctrl_r":    "ctrl",
	"control_l": "ctrl",
	"control_r": "ctrl",
	"shift_l":   "shift",
	"shift_r":   "shift",
	"alt_l":     "alt",
	"alt_r":     "alt",
	"option":    "alt",
	"opt":       "alt",
	"cmd":       "super",
	"command":   "super",
	"meta":      "super",
	"win":       "super",
	"windows":   "super",
	"super_l":   "super",
	"super_r":   "super",

	// Navigation & editing
	"return":      "enter",
	"cr":          "enter",
	"kp_enter":    "enter",
	"escape":      "esc",
	"bs":          "backspace",
	"back_space":  "backspace",
	"del":         "delete",
	"ins":         "insert",
	"pgup":        "page_up",
	"pageup":      "page_up",
	"prior":       "page_up",
	"pgdn":        "page_down",
	"pagedown":    "page_down",
	"next":        "page_down",
	"spc":         "space",
	" ":           "space",
	"arrow_up":    "up",
	"arrow_down":  "down",
	"arrow_left":  "left",
	"arrow_right": "right",
	"break":       "pause",
	"print":       "print_screen",
	"prtsc":       "print_screen",
	"printscreen": "print_screen",

	// Punctuation symbols
	"-":  "minus",
	"=":  "equal",
	"[":  "bracketleft",
	"]":  "bracketright",
	";":  "semicolon",
	"'":  "apostrophe",
	",":  "comma",
	".":  "period",
	"/":  "slash",
	"\\": "backslash",
	"`":  "grave",
}

// canonicalKeysyms maps canonical key names to X11 keysyms.
var canonicalKeysyms = map[string]uint32{
	// Modifiers
	"ctrl":  0xffe3, // XK_Control_L
	"shift": 0xffe1, // XK_Shift_L
	"alt":   0xffe9, // XK_Alt_L
	"super": 0xffeb, // XK_Super_L

	// Control / navigation keys
	"enter":        0xff0d, // XK_Return
	"esc":          0xff1b, // XK_Escape
	"tab":          0xff09, // XK_Tab
	"backspace":    0xff08, // XK_BackSpace
	"delete":       0xffff, // XK_Delete
	"insert":       0xff63, // XK_Insert
	"space":        0x0020, // XK_space
	"up":           0xff52, // XK_Up
	"down":         0xff54, // XK_Down
	"left":         0xff51, // XK_Left
	"right":        0xff53, // XK_Right
	"home":         0xff50, // XK_Home
	"end":          0xff57, // XK_End
	"page_up":      0xff55, // XK_Page_Up
	"page_down":    0xff56, // XK_Page_Down
	"pause":        0xff13, // XK_Pause
	"print_screen": 0xff61, // XK_Print

	// Function keys
	"f1":  0xffbe,
	"f2":  0xffbf,
	"f3":  0xffc0,
	"f4":  0xffc1,
	"f5":  0xffc2,
	"f6":  0xffc3,
	"f7":  0xffc4,
	"f8":  0xffc5,
	"f9":  0xffc6,
	"f10": 0xffc7,
	"f11": 0xffc8,
	"f12": 0xffc9,

	// Punctuation
	"minus":        0x002d,
	"equal":        0x003d,
	"bracketleft":  0x005b,
	"bracketright": 0x005d,
	"semicolon":    0x003b,
	"apostrophe":   0x0027,
	"comma":        0x002c,
	"period":       0x002e,
	"slash":        0x002f,
	"backslash":    0x005c,
	"grave":        0x0060,
	"plus":         0x002b, // XK_plus (usually Shift+= on US layouts)
}

func init() {
	for ch := byte('a'); ch <= 'z'; ch++ {
		canonicalKeysyms[string(ch)] = uint32(ch)
	}
	for ch := byte('0'); ch <= '9'; ch++ {
		canonicalKeysyms[string(ch)] = uint32(ch)
	}
}

// IsModifier reports whether a canonical key name is a modifier key.
func IsModifier(name string) bool {
	return slices.Contains(modifierOrder, name)
}

// KeysymForCanonical returns the X11 keysym for a canonical key name.
func KeysymForCanonical(name string) (uint32, bool) {
	ks, ok := canonicalKeysyms[name]
	return ks, ok
}

// NormalizeKey normalizes a single key token into its canonical lowercase form.
func NormalizeKey(raw string) (string, error) {
	if raw == " " {
		return "space", nil
	}
	tok := strings.ToLower(strings.TrimSpace(raw))
	if tok == "" {
		return "", fmt.Errorf("empty key token")
	}
	if mapped, ok := keyAliases[tok]; ok {
		tok = mapped
	}
	if _, ok := canonicalKeysyms[tok]; !ok {
		return "", fmt.Errorf("unsupported key %q", raw)
	}
	return tok, nil
}

// SplitCombo parses and normalizes a key combination (e.g. "Shift+Ctrl+V" -> mods=["ctrl","shift"], main="v").
func SplitCombo(raw string) (mods []string, mainKey string, err error) {
	if raw == " " {
		return nil, "space", nil
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, "", fmt.Errorf("empty key combo")
	}
	// Preserve trailing bare space key in combos like "ctrl+ ".
	if strings.HasSuffix(raw, "+ ") && !strings.HasSuffix(raw, "++ ") {
		s = strings.TrimSpace(strings.TrimSuffix(raw, "+ ")) + "+space"
	}

	var parts []string
	switch {
	case s == "+":
		parts = []string{"plus"}
	case strings.HasSuffix(s, "++"):
		prefix := strings.TrimSuffix(s, "++")
		if prefix != "" {
			parts = append(strings.Split(prefix, "+"), "plus")
		} else {
			parts = []string{"plus"}
		}
	default:
		parts = strings.Split(s, "+")
	}

	modSet := make(map[string]bool)

	for _, part := range parts {
		tok, err := NormalizeKey(part)
		if err != nil {
			return nil, "", err
		}
		if IsModifier(tok) {
			modSet[tok] = true
			continue
		}
		if mainKey != "" {
			return nil, "", fmt.Errorf("multiple non-modifier keys in combo %q: %q and %q", raw, mainKey, tok)
		}
		mainKey = tok
	}

	for _, m := range modifierOrder {
		if modSet[m] {
			mods = append(mods, m)
		}
	}

	if len(mods) == 0 && mainKey == "" {
		return nil, "", fmt.Errorf("invalid key combo %q", raw)
	}
	return mods, mainKey, nil
}

// NormalizeCombo parses raw and returns the canonical "+"-joined representation.
func NormalizeCombo(raw string) (string, error) {
	mods, mainKey, err := SplitCombo(raw)
	if err != nil {
		return "", err
	}
	if mainKey != "" {
		mods = append(mods, mainKey)
	}
	return strings.Join(mods, "+"), nil
}
