package x11

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// WindowInfo describes the currently focused X11 window.
type WindowInfo struct {
	ID       uint32 `json:"window_id"`
	Title    string `json:"title"`
	WMClass  string `json:"wm_class"`
	Instance string `json:"wm_instance,omitempty"`
}

// CursorPos returns the pointer position in X11 root coordinates.
func (c *Conn) CursorPos() (int, int, error) {
	reply, err := xproto.QueryPointer(c.X, c.Root).Reply()
	if err != nil {
		return 0, 0, fmt.Errorf("query pointer: %w", err)
	}
	return int(reply.RootX), int(reply.RootY), nil
}

// ActiveWindow queries EWMH _NET_ACTIVE_WINDOW and resolves its title and WM_CLASS.
func (c *Conn) ActiveWindow() (WindowInfo, error) {
	prop, err := xproto.GetProperty(
		c.X, false, c.Root,
		c.atomNetActiveWindow, xproto.AtomWindow,
		0, 1,
	).Reply()
	if err != nil {
		return WindowInfo{}, fmt.Errorf("query _NET_ACTIVE_WINDOW: %w", err)
	}
	if prop.ValueLen == 0 || len(prop.Value) < 4 {
		return WindowInfo{}, nil
	}
	win := xproto.Window(xgb.Get32(prop.Value))
	if win == 0 {
		return WindowInfo{}, nil
	}

	info := WindowInfo{ID: uint32(win)}
	info.Title = c.windowTitle(win)
	info.Instance, info.WMClass = c.windowClass(win)
	return info, nil
}

func (c *Conn) windowTitle(win xproto.Window) string {
	// Prefer UTF-8 _NET_WM_NAME.
	if prop, err := xproto.GetProperty(
		c.X, false, win,
		c.atomNetWMName, c.atomUTF8String,
		0, 256,
	).Reply(); err == nil && len(prop.Value) > 0 {
		return strings.TrimRight(string(prop.Value), "\x00")
	}

	// Fallback to legacy WM_NAME.
	if prop, err := xproto.GetProperty(
		c.X, false, win,
		xproto.AtomWmName, xproto.GetPropertyTypeAny,
		0, 256,
	).Reply(); err == nil && len(prop.Value) > 0 {
		return strings.TrimRight(string(prop.Value), "\x00")
	}
	return ""
}

func (c *Conn) windowClass(win xproto.Window) (instance, class string) {
	prop, err := xproto.GetProperty(
		c.X, false, win,
		xproto.AtomWmClass, xproto.AtomString,
		0, 256,
	).Reply()
	if err != nil || len(prop.Value) == 0 {
		return "", ""
	}
	parts := bytes.Split(bytes.TrimRight(prop.Value, "\x00"), []byte{0})
	if len(parts) >= 1 {
		instance = string(parts[0])
	}
	if len(parts) >= 2 {
		class = string(parts[1])
	} else {
		class = instance
	}
	return instance, class
}
