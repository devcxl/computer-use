package x11

import (
	"context"
	"fmt"
	"sync"
	"time"

	"computer-use/internal/input"
	"github.com/jezek/xgb/xproto"
)

// modifierAltKeysyms lists both left and right X11 keysyms for modifiers.
var modifierAltKeysyms = map[string][]xproto.Keysym{
	"ctrl":  {0xffe3, 0xffe4}, // Control_L, Control_R
	"shift": {0xffe1, 0xffe2}, // Shift_L, Shift_R
	"alt":   {0xffe9, 0xffea}, // Alt_L, Alt_R
	"super": {0xffeb, 0xffec}, // Super_L, Super_R
}

// KeycodeGroup represents a logical key whose physical state is pressed if ANY
// keycode in the group is currently held down (e.g., either Super_L or Super_R).
type KeycodeGroup []xproto.Keycode

// ResolveComboKeycodeGroups maps a canonical combo string (e.g. "super+f12")
// to keycode groups suitable for polling xproto.QueryKeymap.
func (c *Conn) ResolveComboKeycodeGroups(combo string) ([]KeycodeGroup, error) {
	mods, mainKey, err := input.SplitCombo(combo)
	if err != nil {
		return nil, err
	}

	var groups []KeycodeGroup
	for _, m := range mods {
		var grp KeycodeGroup
		for _, ks := range modifierAltKeysyms[m] {
			if km, ok := c.LookupKeysym(ks); ok {
				grp = append(grp, km.Keycode)
			}
		}
		if len(grp) == 0 {
			return nil, fmt.Errorf("modifier %q has no mapped keycode in X11 keymap", m)
		}
		groups = append(groups, grp)
	}

	if mainKey != "" {
		ks, ok := input.KeysymForCanonical(mainKey)
		if !ok {
			return nil, fmt.Errorf("unknown hotkey %q", mainKey)
		}
		km, ok := c.LookupKeysym(xproto.Keysym(ks))
		if !ok {
			return nil, fmt.Errorf("hotkey %q has no mapped keycode in X11 keymap", mainKey)
		}
		groups = append(groups, KeycodeGroup{km.Keycode})
	}

	if len(groups) == 0 {
		return nil, fmt.Errorf("empty hotkey %q", combo)
	}
	return groups, nil
}

// IsKeymapComboPressed returns true if every group has at least one keycode set in the 32-byte X11 keymap.
func IsKeymapComboPressed(keys []byte, groups []KeycodeGroup) bool {
	if len(keys) < 32 || len(groups) == 0 {
		return false
	}
	for _, grp := range groups {
		anyPressed := false
		for _, kc := range grp {
			idx := int(kc) / 8
			bit := byte(1 << (uint(kc) % 8))
			if idx >= 0 && idx < len(keys) && (keys[idx]&bit) != 0 {
				anyPressed = true
				break
			}
		}
		if !anyPressed {
			return false
		}
	}
	return true
}

// WatchEmergencyStop starts a background monitor goroutine using X11 QueryKeymap + QueryPointer.
// QueryKeymap bypasses active X11 pointer/keyboard grabs (e.g. open context menus or fullscreen apps)
// without requiring root or input-group privileges, delivering <30ms emergency cancellation.
// The returned wait function blocks until the monitor goroutine exits cleanly (call after cancel, before Conn.Close).
func (c *Conn) WatchEmergencyStop(
	ctx context.Context,
	hotkeyCombo string,
	failSafeCornerPx int,
	pollInterval time.Duration,
	onTrigger func(reason string),
	onError ...func(error),
) (func(), error) {
	if pollInterval <= 0 {
		pollInterval = 30 * time.Millisecond
	}

	var groups []KeycodeGroup
	if hotkeyCombo != "" {
		var err error
		groups, err = c.ResolveComboKeycodeGroups(hotkeyCombo)
		if err != nil {
			return nil, fmt.Errorf("resolve emergency hotkey %q: %w", hotkeyCombo, err)
		}
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		var errHandler func(error)
		if len(onError) > 0 {
			errHandler = onError[0]
		}
		lastKeyErr, lastPtrErr := "", ""
		reportErr := func(last *string, err error) {
			if errHandler == nil || err == nil {
				return
			}
			if err.Error() == *last {
				return
			}
			*last = err.Error()
			errHandler(err)
		}

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if len(groups) > 0 {
					if reply, err := xproto.QueryKeymap(c.X).Reply(); err == nil {
						lastKeyErr = ""
						if IsKeymapComboPressed(reply.Keys, groups) {
							onTrigger(fmt.Sprintf("emergency hotkey %q pressed", hotkeyCombo))
							return
						}
					} else {
						reportErr(&lastKeyErr, fmt.Errorf("emergency hotkey monitor query keymap: %w", err))
					}
				}
				if failSafeCornerPx > 0 {
					if px, py, err := c.CursorPos(); err == nil {
						lastPtrErr = ""
						relX := px - c.Monitor.X
						relY := py - c.Monitor.Y
						if relX >= 0 && relX <= failSafeCornerPx && relY >= 0 && relY <= failSafeCornerPx {
							onTrigger(fmt.Sprintf("cursor entered fail-safe corner (%d,%d)", relX, relY))
							return
						}
					} else {
						reportErr(&lastPtrErr, fmt.Errorf("emergency fail-safe monitor query pointer: %w", err))
					}
				}
			}
		}
	}()

	return wg.Wait, nil
}
