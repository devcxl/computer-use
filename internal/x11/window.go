package x11

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// WindowBounds describes a window rectangle in X11 root coordinates.
type WindowBounds struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// WindowInfo describes the currently focused X11 window.
type WindowInfo struct {
	ID       uint32        `json:"window_id"`
	Title    string        `json:"title"`
	WMClass  string        `json:"wm_class"`
	Instance string        `json:"wm_instance,omitempty"`
	PID      int           `json:"pid,omitempty"`
	Bounds   *WindowBounds `json:"bounds,omitempty"`
}

// AppWindow describes a top-level UI application window managed by the window manager.
type AppWindow struct {
	ID        uint32        `json:"window_id"`
	Title     string        `json:"title"`
	WMClass   string        `json:"wm_class"`
	Instance  string        `json:"wm_instance,omitempty"`
	PID       int           `json:"pid,omitempty"`
	Bounds    *WindowBounds `json:"bounds,omitempty"`
	Minimized bool          `json:"minimized"`
	Active    bool          `json:"active"`
}

// ListWindows returns all taskbar-managed application windows (including minimized ones),
// filtering out the desktop root and docks/panels.
func (c *Conn) ListWindows() ([]AppWindow, error) {
	activeID, _ := c.activeWindowID()
	ids, err := c.clientWindowIDs()
	if err != nil {
		return nil, err
	}
	out := make([]AppWindow, 0, len(ids))
	for _, win := range ids {
		if win == 0 {
			continue
		}
		if c.skipWindowType(win) {
			continue
		}
		title := c.windowTitle(win)
		instance, class := c.windowClass(win)
		if title == "" && class == "" && instance == "" {
			continue
		}
		out = append(out, AppWindow{
			ID:        uint32(win),
			Title:     title,
			WMClass:   class,
			Instance:  instance,
			PID:       c.windowPID(win),
			Bounds:    c.windowBounds(win),
			Minimized: c.windowMinimized(win),
			Active:    win == activeID,
		})
	}
	return out, nil
}

// ActivateWindow asks the EWMH window manager to focus (and restore if minimized) a window.
func (c *Conn) ActivateWindow(windowID uint32) error {
	win := xproto.Window(windowID)
	if win == 0 {
		return fmt.Errorf("invalid window_id 0")
	}
	if _, err := xproto.GetGeometry(c.X, xproto.Drawable(win)).Reply(); err != nil {
		return fmt.Errorf("window 0x%x is not accessible: %w", windowID, err)
	}

	ev := xproto.ClientMessageEvent{
		Format: 32,
		Window: win,
		Type:   c.atomNetActiveWindow,
		Data:   xproto.ClientMessageDataUnionData32New([]uint32{2, xproto.TimeCurrentTime, 0, 0, 0}),
	}
	mask := uint32(xproto.EventMaskSubstructureRedirect | xproto.EventMaskSubstructureNotify)
	if err := xproto.SendEventChecked(c.X, false, c.Root, mask, string(ev.Bytes())).Check(); err != nil {
		return fmt.Errorf("send _NET_ACTIVE_WINDOW for 0x%x: %w", windowID, err)
	}

	deadline := time.Now().Add(1200 * time.Millisecond)
	for {
		if id, err := c.activeWindowID(); err == nil && id == win {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for window 0x%x to become active", windowID)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (c *Conn) activeWindowID() (xproto.Window, error) {
	prop, err := xproto.GetProperty(
		c.X, false, c.Root,
		c.atomNetActiveWindow, xproto.AtomWindow,
		0, 1,
	).Reply()
	if err != nil {
		return 0, err
	}
	if prop.ValueLen == 0 || len(prop.Value) < 4 {
		return 0, nil
	}
	return xproto.Window(xgb.Get32(prop.Value)), nil
}

func (c *Conn) clientWindowIDs() ([]xproto.Window, error) {
	for _, atom := range []xproto.Atom{c.atomNetClientList, c.atomNetStackingList} {
		prop, err := xproto.GetProperty(
			c.X, false, c.Root,
			atom, xproto.AtomWindow,
			0, 1024,
		).Reply()
		if err != nil {
			return nil, fmt.Errorf("query window list: %w", err)
		}
		if prop.Format != 32 || len(prop.Value) < 4 {
			continue
		}
		ids := make([]xproto.Window, 0, len(prop.Value)/4)
		for i := 0; i+4 <= len(prop.Value); i += 4 {
			ids = append(ids, xproto.Window(xgb.Get32(prop.Value[i:])))
		}
		if len(ids) > 0 {
			return ids, nil
		}
	}
	return nil, nil
}

func (c *Conn) skipWindowType(win xproto.Window) bool {
	prop, err := xproto.GetProperty(
		c.X, false, win,
		c.atomNetWMWindowType, xproto.AtomAtom,
		0, 32,
	).Reply()
	if err != nil || prop.Format != 32 {
		return false
	}
	for i := 0; i+4 <= len(prop.Value); i += 4 {
		atom := xproto.Atom(xgb.Get32(prop.Value[i:]))
		if atom == c.atomWindowTypeDock || atom == c.atomWindowTypeDesk {
			return true
		}
	}
	return false
}

func (c *Conn) windowPID(win xproto.Window) int {
	prop, err := xproto.GetProperty(
		c.X, false, win,
		c.atomNetWMPID, xproto.AtomCardinal,
		0, 1,
	).Reply()
	if err != nil || prop.Format != 32 || len(prop.Value) < 4 {
		return 0
	}
	return int(xgb.Get32(prop.Value))
}

func (c *Conn) windowMinimized(win xproto.Window) bool {
	if prop, err := xproto.GetProperty(
		c.X, false, win,
		c.atomWmState, xproto.GetPropertyTypeAny,
		0, 2,
	).Reply(); err == nil && prop.Format == 32 && len(prop.Value) >= 4 {
		if xgb.Get32(prop.Value) == 3 { // IconicState
			return true
		}
	}
	if prop, err := xproto.GetProperty(
		c.X, false, win,
		c.atomNetWMState, xproto.AtomAtom,
		0, 32,
	).Reply(); err == nil && prop.Format == 32 {
		for i := 0; i+4 <= len(prop.Value); i += 4 {
			if xproto.Atom(xgb.Get32(prop.Value[i:])) == c.atomNetWMStateHidden {
				return true
			}
		}
	}
	return false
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
	info.PID = c.windowPID(win)
	info.Bounds = c.windowBounds(win)
	return info, nil
}

func (c *Conn) windowBounds(win xproto.Window) *WindowBounds {
	geom, err := xproto.GetGeometry(c.X, xproto.Drawable(win)).Reply()
	if err != nil || geom.Width == 0 || geom.Height == 0 {
		return nil
	}
	pos, err := xproto.TranslateCoordinates(c.X, win, c.Root, 0, 0).Reply()
	if err != nil {
		return nil
	}
	return &WindowBounds{
		X:      int(pos.DstX),
		Y:      int(pos.DstY),
		Width:  int(geom.Width),
		Height: int(geom.Height),
	}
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
