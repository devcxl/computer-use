package input

import (
	"context"
	"fmt"
	"strings"
)

var asciiKeyNames = map[rune]string{
	' ':  "space",
	'-':  "minus",
	'=':  "equal",
	'[':  "bracketleft",
	']':  "bracketright",
	';':  "semicolon",
	'\'': "apostrophe",
	',':  "comma",
	'.':  "period",
	'/':  "slash",
	'\\': "backslash",
	'`':  "grave",
	'+':  "plus",
}

var shiftedSymbols = map[rune]string{
	'!': "shift+1",
	'@': "shift+2",
	'#': "shift+3",
	'$': "shift+4",
	'%': "shift+5",
	'^': "shift+6",
	'&': "shift+7",
	'*': "shift+8",
	'(': "shift+9",
	')': "shift+0",
	'_': "shift+minus",
	'{': "shift+bracketleft",
	'}': "shift+bracketright",
	'|': "shift+backslash",
	':': "shift+semicolon",
	'"': "shift+apostrophe",
	'<': "shift+comma",
	'>': "shift+period",
	'?': "shift+slash",
	'~': "shift+grave",
}

// KeyComboForChar maps one ASCII character to a canonical key combination.
func KeyComboForChar(r rune) (string, error) {
	switch {
	case r == '\n':
		return "enter", nil
	case r == '\t':
		return "tab", nil
	case r >= 'a' && r <= 'z':
		return string(r), nil
	case r >= 'A' && r <= 'Z':
		return "shift+" + strings.ToLower(string(r)), nil
	case r >= '0' && r <= '9':
		return string(r), nil
	}
	if combo, ok := asciiKeyNames[r]; ok {
		return combo, nil
	}
	if combo, ok := shiftedSymbols[r]; ok {
		return combo, nil
	}
	return "", fmt.Errorf("keys input mode cannot type character %q (U+%04X): only ASCII is supported; use input_mode=paste", r, r)
}

// TypeTextKeys injects text as individual key press/release combinations.
// It is intended for search-as-you-type inputs that ignore clipboard paste.
func TypeTextKeys(ctx context.Context, backend InputBackend, text string) error {
	for _, r := range text {
		if err := ctx.Err(); err != nil {
			return err
		}
		combo, err := KeyComboForChar(r)
		if err != nil {
			return err
		}
		if err := backend.Key(ctx, combo); err != nil {
			return fmt.Errorf("send key %q for %q: %w", combo, r, err)
		}
	}
	return nil
}
