package a11y

import (
	"context"
	"fmt"
	"image"
	"strings"
	"sync"
	"time"

	"computer-use/internal/locate"
	"computer-use/internal/x11"
	"github.com/godbus/dbus/v5"
)

// AT-SPI2 state bit positions from atspi-constants.h.
const (
	stateActive    = 1
	stateChecked   = 4
	stateDefunct   = 6
	stateEditable  = 7
	stateEnabled   = 8
	stateExpanded  = 10
	stateFocusable = 11
	stateFocused   = 12
	stateIconified = 15
	stateSelected  = 23
	stateSensitive = 24
	stateShowing   = 25
	stateVisible   = 30
	stateCheckable = 41
)

// Element represents one visible interactive UI control discovered via Linux AT-SPI2.
type Element struct {
	Role        string          `json:"role"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Value       string          `json:"value,omitempty"`
	Box         image.Rectangle `json:"box"` // Screen coordinates (X11 root)
	Checked     *bool           `json:"checked,omitempty"`
	Focused     bool            `json:"focused,omitempty"`
	Expanded    bool            `json:"expanded,omitempty"`
	Selected    bool            `json:"selected,omitempty"`
	Disabled    bool            `json:"disabled,omitempty"`
	Interactive bool            `json:"interactive"`
}

// Label returns the best human-readable label for matching (Name, falling back to Description).
func (e Element) Label() string {
	if s := strings.TrimSpace(e.Name); s != "" {
		return s
	}
	return strings.TrimSpace(e.Description)
}

// Center returns the pixel center of e.Box.
func (e Element) Center() (int, int) {
	return (e.Box.Min.X + e.Box.Max.X) / 2, (e.Box.Min.Y + e.Box.Max.Y) / 2
}

// Provider abstracts AT-SPI2 queries for testability and optional disabling.
type Provider interface {
	QueryWindow(ctx context.Context, win x11.WindowInfo, clip image.Rectangle) ([]Element, error)
}

// Config tunes AT-SPI2 traversal limits so queries never block on deep web DOMs.
type Config struct {
	Timeout     time.Duration // Default 250ms per QueryWindow call
	MaxNodes    int           // Max D-Bus tree nodes visited (default 500)
	MaxDepth    int           // Max traversal depth (default 20)
	MaxElements int           // Max interactive elements returned (default 120)
}

// DefaultConfig returns balanced limits for responsive MCP tool calls.
func DefaultConfig() Config {
	return Config{
		Timeout:     250 * time.Millisecond,
		MaxNodes:    500,
		MaxDepth:    20,
		MaxElements: 120,
	}
}

// ATSPIProvider queries Linux AT-SPI2 over D-Bus without external binaries.
type ATSPIProvider struct {
	cfg Config

	mu      sync.Mutex
	sessBus *dbus.Conn
	a11yBus *dbus.Conn
	closed  bool
}

var _ Provider = (*ATSPIProvider)(nil)

// NewATSPIProvider creates a lazy-connecting AT-SPI2 provider.
func NewATSPIProvider(cfg Config) *ATSPIProvider {
	def := DefaultConfig()
	if cfg.Timeout <= 0 {
		cfg.Timeout = def.Timeout
	}
	if cfg.MaxNodes <= 0 {
		cfg.MaxNodes = def.MaxNodes
	}
	if cfg.MaxDepth <= 0 {
		cfg.MaxDepth = def.MaxDepth
	}
	if cfg.MaxElements <= 0 {
		cfg.MaxElements = def.MaxElements
	}
	return &ATSPIProvider{cfg: cfg}
}

// Close closes underlying D-Bus connections.
func (p *ATSPIProvider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	var err1, err2 error
	if p.a11yBus != nil {
		err1 = p.a11yBus.Close()
		p.a11yBus = nil
	}
	if p.sessBus != nil {
		err2 = p.sessBus.Close()
		p.sessBus = nil
	}
	if err1 != nil {
		return err1
	}
	return err2
}

func (p *ATSPIProvider) ensureConnected(ctx context.Context) (*dbus.Conn, *dbus.Conn, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, nil, fmt.Errorf("atspi provider is closed")
	}
	if p.sessBus != nil && p.a11yBus != nil {
		sess, a11y := p.sessBus, p.a11yBus
		p.mu.Unlock()
		return sess, a11y, nil
	}
	sess, a11y := p.sessBus, p.a11yBus
	p.mu.Unlock()

	timeout := p.cfg.Timeout
	if timeout <= 0 {
		timeout = 250 * time.Millisecond
	}
	connectCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if sess == nil {
		conn, err := connectWithContext(connectCtx, func() (*dbus.Conn, error) { return dbus.ConnectSessionBus() })
		if err != nil {
			return nil, nil, fmt.Errorf("connect session dbus: %w", err)
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			_ = conn.Close()
			return nil, nil, fmt.Errorf("atspi provider is closed")
		}
		if p.sessBus == nil {
			p.sessBus = conn
			sess = conn
			p.mu.Unlock()
		} else {
			sess = p.sessBus
			p.mu.Unlock()
			_ = conn.Close()
		}
	}

	if a11y == nil {
		var addr string
		call := sess.Object("org.a11y.Bus", "/org/a11y/bus").
			CallWithContext(ctx, "org.a11y.Bus.GetAddress", 0)
		if err := call.Store(&addr); err != nil {
			return nil, nil, fmt.Errorf("query org.a11y.Bus.GetAddress: %w", err)
		}
		if strings.TrimSpace(addr) == "" {
			return nil, nil, fmt.Errorf("empty AT-SPI2 bus address")
		}
		aConn, err := connectWithContext(connectCtx, func() (*dbus.Conn, error) { return dbus.Connect(addr) })
		if err != nil {
			return nil, nil, fmt.Errorf("connect AT-SPI2 bus %q: %w", addr, err)
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			_ = aConn.Close()
			return nil, nil, fmt.Errorf("atspi provider is closed")
		}
		if p.a11yBus == nil {
			p.a11yBus = aConn
			a11y = aConn
			p.mu.Unlock()
		} else {
			a11y = p.a11yBus
			p.mu.Unlock()
			_ = aConn.Close()
		}
	}

	return sess, a11y, nil
}

// connectWithContext runs a potentially blocking D-Bus connect in a goroutine
// so callers can bound it with ctx. If ctx wins the race, the late connection
// is closed when it eventually arrives.
func connectWithContext(ctx context.Context, connect func() (*dbus.Conn, error)) (*dbus.Conn, error) {
	type result struct {
		conn *dbus.Conn
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := connect()
		ch <- result{conn: c, err: err}
	}()
	select {
	case <-ctx.Done():
		go func() {
			r := <-ch
			if r.conn != nil {
				_ = r.conn.Close()
			}
		}()
		return nil, ctx.Err()
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		if ctx.Err() != nil {
			_ = r.conn.Close()
			return nil, ctx.Err()
		}
		return r.conn, nil
	}
}

// IsEnabled queries org.a11y.Status.IsEnabled on the session D-Bus.
func (p *ATSPIProvider) IsEnabled(ctx context.Context) (bool, error) {
	sess, _, err := p.ensureConnected(ctx)
	if err != nil {
		return false, err
	}
	var v dbus.Variant
	err = sess.Object("org.a11y.Bus", "/org/a11y/bus").
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, "org.a11y.Status", "IsEnabled").
		Store(&v)
	if err != nil {
		return false, err
	}
	b, _ := v.Value().(bool)
	return b, nil
}

// SetEnabled toggles org.a11y.Status.IsEnabled on the session D-Bus (e.g. so Chromium/Electron expose DOM a11y trees).
func (p *ATSPIProvider) SetEnabled(ctx context.Context, enabled bool) error {
	sess, _, err := p.ensureConnected(ctx)
	if err != nil {
		return err
	}
	return sess.Object("org.a11y.Bus", "/org/a11y/bus").
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Set", 0, "org.a11y.Status", "IsEnabled", dbus.MakeVariant(enabled)).
		Err
}

type nodeRef struct {
	Dest string
	Path dbus.ObjectPath
}

type rectExtents struct {
	X int32
	Y int32
	W int32
	H int32
}

// QueryWindow inspects the active X11 window's AT-SPI2 subtree and returns visible interactive elements.
// If clip is non-empty, only elements whose bounding boxes intersect clip are returned.
func (p *ATSPIProvider) QueryWindow(ctx context.Context, win x11.WindowInfo, clip image.Rectangle) ([]Element, error) {
	qCtx, cancel := context.WithTimeout(ctx, p.cfg.Timeout)
	defer cancel()

	_, bus, err := p.ensureConnected(qCtx)
	if err != nil {
		return nil, err
	}

	var apps []nodeRef
	err = bus.Object("org.a11y.atspi.Registry", "/org/a11y/atspi/accessible/root").
		CallWithContext(qCtx, "org.a11y.atspi.Accessible.GetChildren", 0).
		Store(&apps)
	if err != nil {
		return nil, fmt.Errorf("atspi root GetChildren: %w", err)
	}

	targetApp, ok := findTargetApp(qCtx, bus, apps, win)
	if !ok {
		if err := qCtx.Err(); err != nil {
			return nil, fmt.Errorf("atspi find target app: %w", err)
		}
		return nil, nil
	}

	// Pick top-level frame children of the app matching the active window (or active state).
	frames := getChildren(qCtx, bus, targetApp)
	if len(frames) == 0 {
		if err := qCtx.Err(); err != nil {
			return nil, fmt.Errorf("atspi get frames: %w", err)
		}
		return nil, nil
	}
	startNodes := selectActiveFrames(qCtx, bus, frames, win)

	// Effective bounding filter: intersect clip and win.Bounds if provided.
	filterRect := effectiveFilterRect(clip, win)
	// An explicit clip that lies completely outside the active window means the
	// query cannot match anything; an empty filterRect would otherwise mean "no filter".
	if !clip.Empty() && win.Bounds != nil && win.Bounds.Width > 0 && win.Bounds.Height > 0 && filterRect.Empty() {
		return nil, nil
	}

	type queueItem struct {
		ref   nodeRef
		depth int
	}
	queue := make([]queueItem, 0, 64)
	for _, sn := range startNodes {
		queue = append(queue, queueItem{ref: sn, depth: 0})
	}

	visited := make(map[string]struct{}, 128)
	elements := make([]Element, 0, 32)
	nodesSeen := 0

	for len(queue) > 0 && nodesSeen < p.cfg.MaxNodes && len(elements) < p.cfg.MaxElements {
		if qCtx.Err() != nil {
			break
		}
		cur := queue[0]
		queue = queue[1:]

		key := cur.ref.Dest + "|" + string(cur.ref.Path)
		if _, dup := visited[key]; dup {
			continue
		}
		visited[key] = struct{}{}
		nodesSeen++

		states := getStates(qCtx, bus, cur.ref)
		if hasState(states, stateDefunct) || hasState(states, stateIconified) {
			continue
		}
		// Prune hidden subtrees below the top-level frame.
		if cur.depth > 0 && len(states) > 0 && !hasState(states, stateShowing) && !hasState(states, stateVisible) {
			continue
		}

		role := strings.ToLower(strings.TrimSpace(getRoleName(qCtx, bus, cur.ref)))
		interactive := isInteractiveRole(role, states)

		if interactive {
			box := getExtents(qCtx, bus, cur.ref)
			if box.Dx() >= 4 && box.Dy() >= 4 && box.Max.X > 0 && box.Max.Y > 0 {
				if filterRect.Empty() || box.Overlaps(filterRect) {
					name := strings.TrimSpace(getStringProp(qCtx, bus, cur.ref, "Name"))
					desc := strings.TrimSpace(getStringProp(qCtx, bus, cur.ref, "Description"))
					elem := Element{
						Role:        normalizeRole(role),
						Name:        name,
						Description: desc,
						Box:         box,
						Focused:     hasState(states, stateFocused),
						Expanded:    hasState(states, stateExpanded),
						Selected:    hasState(states, stateSelected),
						Disabled:    len(states) > 0 && !hasState(states, stateEnabled) && !hasState(states, stateSensitive),
						Interactive: true,
					}
					if isCheckableRole(role, states) {
						c := hasState(states, stateChecked)
						elem.Checked = &c
					}
					if isValueTextRole(role) {
						elem.Value = getTextPreview(qCtx, bus, cur.ref, 80)
					}
					elements = append(elements, elem)
				}
			}
		}

		if cur.depth < p.cfg.MaxDepth {
			children := getChildren(qCtx, bus, cur.ref)
			for _, ch := range children {
				if ch.Dest == "" || ch.Path == "" || ch.Path == "/org/a11y/atspi/null" {
					continue
				}
				queue = append(queue, queueItem{ref: ch, depth: cur.depth + 1})
			}
		}
	}

	if err := qCtx.Err(); err != nil {
		return elements, fmt.Errorf("atspi query incomplete: %w", err)
	}
	return elements, nil
}

// effectiveFilterRect intersects an optional clip rectangle with the active
// window bounds so elements from other frames of the same app are never returned.
func effectiveFilterRect(clip image.Rectangle, win x11.WindowInfo) image.Rectangle {
	var winRect image.Rectangle
	if win.Bounds != nil && win.Bounds.Width > 0 && win.Bounds.Height > 0 {
		winRect = image.Rect(win.Bounds.X, win.Bounds.Y, win.Bounds.X+win.Bounds.Width, win.Bounds.Y+win.Bounds.Height)
	}
	switch {
	case clip.Empty():
		return winRect
	case winRect.Empty():
		return clip
	default:
		return clip.Intersect(winRect)
	}
}

func findTargetApp(ctx context.Context, bus *dbus.Conn, apps []nodeRef, win x11.WindowInfo) (nodeRef, bool) {
	clsLower := strings.ToLower(strings.TrimSpace(win.WMClass))
	instLower := strings.ToLower(strings.TrimSpace(win.Instance))

	var fallback nodeRef
	hasFallback := false

	for _, app := range apps {
		if ctx.Err() != nil {
			break
		}
		if win.PID > 0 {
			var pid uint32
			err := bus.Object("org.freedesktop.DBus", "/org/freedesktop/DBus").
				CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixProcessID", 0, app.Dest).
				Store(&pid)
			if err == nil && int(pid) == win.PID {
				return app, true
			}
		}
		if !hasFallback && (clsLower != "" || instLower != "") {
			name := strings.ToLower(strings.TrimSpace(getStringProp(ctx, bus, app, "Name")))
			if name != "" && (name == clsLower || name == instLower ||
				(clsLower != "" && (strings.Contains(name, clsLower) || strings.Contains(clsLower, name))) ||
				(instLower != "" && (strings.Contains(name, instLower) || strings.Contains(instLower, name)))) {
				fallback = app
				hasFallback = true
			}
		}
	}
	return fallback, hasFallback
}

func selectActiveFrames(ctx context.Context, bus *dbus.Conn, frames []nodeRef, win x11.WindowInfo) []nodeRef {
	if len(frames) == 1 {
		return frames
	}
	titleLower := strings.ToLower(strings.TrimSpace(win.Title))
	var activeMatches []nodeRef
	var titleMatches []nodeRef

	for _, fr := range frames {
		if ctx.Err() != nil {
			break
		}
		st := getStates(ctx, bus, fr)
		if hasState(st, stateDefunct) || hasState(st, stateIconified) {
			continue
		}
		if hasState(st, stateActive) {
			activeMatches = append(activeMatches, fr)
		}
		if titleLower != "" {
			name := strings.ToLower(strings.TrimSpace(getStringProp(ctx, bus, fr, "Name")))
			if name != "" && (name == titleLower || strings.Contains(name, titleLower) || strings.Contains(titleLower, name)) {
				titleMatches = append(titleMatches, fr)
			}
		}
	}
	if len(activeMatches) > 0 {
		return activeMatches
	}
	if len(titleMatches) > 0 {
		return titleMatches
	}
	return frames[:min(2, len(frames))]
}

func getChildren(ctx context.Context, bus *dbus.Conn, ref nodeRef) []nodeRef {
	var children []nodeRef
	_ = bus.Object(ref.Dest, ref.Path).
		CallWithContext(ctx, "org.a11y.atspi.Accessible.GetChildren", 0).
		Store(&children)
	return children
}

func getRoleName(ctx context.Context, bus *dbus.Conn, ref nodeRef) string {
	var role string
	_ = bus.Object(ref.Dest, ref.Path).
		CallWithContext(ctx, "org.a11y.atspi.Accessible.GetRoleName", 0).
		Store(&role)
	return role
}

func getStates(ctx context.Context, bus *dbus.Conn, ref nodeRef) []uint32 {
	var states []uint32
	_ = bus.Object(ref.Dest, ref.Path).
		CallWithContext(ctx, "org.a11y.atspi.Accessible.GetState", 0).
		Store(&states)
	return states
}

func getStringProp(ctx context.Context, bus *dbus.Conn, ref nodeRef, prop string) string {
	var v dbus.Variant
	err := bus.Object(ref.Dest, ref.Path).
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, "org.a11y.atspi.Accessible", prop).
		Store(&v)
	if err != nil {
		return ""
	}
	s, _ := v.Value().(string)
	return s
}

func getExtents(ctx context.Context, bus *dbus.Conn, ref nodeRef) image.Rectangle {
	var ext rectExtents
	// coord_type 0 = ATSPI_COORD_TYPE_SCREEN
	err := bus.Object(ref.Dest, ref.Path).
		CallWithContext(ctx, "org.a11y.atspi.Component.GetExtents", 0, uint32(0)).
		Store(&ext)
	if err != nil || ext.W <= 0 || ext.H <= 0 {
		return image.Rectangle{}
	}
	return image.Rect(int(ext.X), int(ext.Y), int(ext.X+ext.W), int(ext.Y+ext.H))
}

func getTextPreview(ctx context.Context, bus *dbus.Conn, ref nodeRef, maxRunes int) string {
	var s string
	err := bus.Object(ref.Dest, ref.Path).
		CallWithContext(ctx, "org.a11y.atspi.Text.GetText", 0, int32(0), int32(maxRunes)).
		Store(&s)
	if err != nil {
		return ""
	}
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	runes := []rune(s)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes])
	}
	return s
}

func hasState(states []uint32, bit int) bool {
	idx := bit / 32
	if idx < 0 || idx >= len(states) {
		return false
	}
	return (states[idx] & (1 << uint(bit%32))) != 0
}

func isInteractiveRole(role string, states []uint32) bool {
	switch role {
	case "push button", "toggle button", "check box", "radio button", "switch",
		"menu item", "check menu item", "radio menu item", "menu button",
		"combo box", "entry", "text", "password text", "spin button",
		"link", "page tab", "slider", "list item", "tree item", "option":
		return true
	}
	return hasState(states, stateEditable) || hasState(states, stateCheckable)
}

func isCheckableRole(role string, states []uint32) bool {
	switch role {
	case "check box", "radio button", "switch", "toggle button", "check menu item", "radio menu item":
		return true
	}
	return hasState(states, stateCheckable)
}

func isValueTextRole(role string) bool {
	switch role {
	case "entry", "text", "spin button":
		return true
	}
	return false
}

func normalizeRole(role string) string {
	switch role {
	case "push button", "menu button":
		return "button"
	case "toggle button", "switch":
		return "switch"
	case "check box", "check menu item":
		return "checkbox"
	case "radio button", "radio menu item":
		return "radio"
	case "entry", "text":
		return "textbox"
	case "password text":
		return "password"
	case "combo box":
		return "combobox"
	case "menu item":
		return "menuitem"
	case "page tab":
		return "tab"
	case "spin button":
		return "spinbox"
	case "list item", "tree item":
		return "listitem"
	default:
		return role
	}
}

// Match converts AT-SPI2 elements with non-empty labels into locate.Item entries relative to baseRect
// and reuses the exact same normalization/region/occurrence matching semantics as OCR.
func Match(elems []Element, baseRect image.Rectangle, q locate.Query) (locate.Candidate, []locate.Candidate, error) {
	items := make([]locate.Item, 0, len(elems))
	for _, e := range elems {
		label := e.Label()
		if label == "" || e.Disabled {
			continue
		}
		box := e.Box.Sub(baseRect.Min)
		if box.Dx() <= 0 || box.Dy() <= 0 {
			continue
		}
		items = append(items, locate.Item{
			Text:  label,
			Score: 1.0,
			Box: locate.Box{
				X:      box.Min.X,
				Y:      box.Min.Y,
				Width:  box.Dx(),
				Height: box.Dy(),
			},
		})
	}
	return locate.Match(items, baseRect.Dx(), baseRect.Dy(), q)
}
