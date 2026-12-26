package x11

import (
	"context"
	"fmt"
	"sync"
	"time"

	"computer-use/internal/ctxutil"
	"computer-use/internal/input"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

// XTestBackend implements input.InputBackend over the X11 XTEST extension.
type XTestBackend struct {
	conn *Conn
	mu   sync.Mutex
}

// NewXTestBackend wraps an existing x11.Conn as an input.InputBackend.
func NewXTestBackend(conn *Conn) *XTestBackend {
	return &XTestBackend{conn: conn}
}

var _ input.InputBackend = (*XTestBackend)(nil)

func buttonDetail(btn input.MouseButton) (byte, error) {
	switch btn {
	case "", input.ButtonLeft:
		return 1, nil
	case input.ButtonMiddle:
		return 2, nil
	case input.ButtonRight:
		return 3, nil
	default:
		return 0, fmt.Errorf("unsupported mouse button %q", btn)
	}
}

func (b *XTestBackend) fakeMotion(x, y int) {
	// Detail=0 means absolute screen coordinates in XTEST MotionNotify.
	xtest.FakeInput(
		b.conn.X,
		xproto.MotionNotify,
		0,
		xproto.TimeCurrentTime,
		b.conn.Root,
		int16(x),
		int16(y),
		0,
	)
}

func (b *XTestBackend) fakeMotionChecked(x, y int) error {
	return xtest.FakeInputChecked(
		b.conn.X,
		xproto.MotionNotify,
		0,
		xproto.TimeCurrentTime,
		b.conn.Root,
		int16(x),
		int16(y),
		0,
	).Check()
}

func (b *XTestBackend) fakeButton(press bool, detail byte) {
	evType := byte(xproto.ButtonRelease)
	if press {
		evType = xproto.ButtonPress
	}
	xtest.FakeInput(
		b.conn.X,
		evType,
		detail,
		xproto.TimeCurrentTime,
		b.conn.Root,
		0,
		0,
		0,
	)
}

func (b *XTestBackend) fakeButtonChecked(press bool, detail byte) error {
	evType := byte(xproto.ButtonRelease)
	if press {
		evType = xproto.ButtonPress
	}
	return xtest.FakeInputChecked(
		b.conn.X,
		evType,
		detail,
		xproto.TimeCurrentTime,
		b.conn.Root,
		0,
		0,
		0,
	).Check()
}

func (b *XTestBackend) fakeKey(press bool, kc xproto.Keycode) {
	evType := byte(xproto.KeyRelease)
	if press {
		evType = xproto.KeyPress
	}
	xtest.FakeInput(
		b.conn.X,
		evType,
		byte(kc),
		xproto.TimeCurrentTime,
		b.conn.Root,
		0,
		0,
		0,
	)
}

func (b *XTestBackend) fakeKeyChecked(press bool, kc xproto.Keycode) error {
	evType := byte(xproto.KeyRelease)
	if press {
		evType = xproto.KeyPress
	}
	return xtest.FakeInputChecked(
		b.conn.X,
		evType,
		byte(kc),
		xproto.TimeCurrentTime,
		b.conn.Root,
		0,
		0,
		0,
	).Check()
}

func (b *XTestBackend) sync() {
	b.conn.X.Sync()
}

func (b *XTestBackend) motionSteps(duration time.Duration) int {
	steps := int(duration / (16 * time.Millisecond))
	if steps < 4 {
		steps = 4
	}
	return steps
}

func (b *XTestBackend) Move(ctx context.Context, x, y int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.fakeMotionChecked(x, y); err != nil {
		return fmt.Errorf("xtest move: %w", err)
	}
	b.sync()
	return nil
}

func (b *XTestBackend) clampPoint(p input.Point) input.Point {
	if b.conn != nil && b.conn.Screen != nil {
		maxW := int(b.conn.Screen.WidthInPixels) - 1
		maxH := int(b.conn.Screen.HeightInPixels) - 1
		if p.X < 0 {
			p.X = 0
		} else if p.X > maxW {
			p.X = maxW
		}
		if p.Y < 0 {
			p.Y = 0
		} else if p.Y > maxH {
			p.Y = maxH
		}
	}
	return p
}

// movePointerLocked smoothly glides the pointer from its current location to
// (x, y) along a slightly curved path. Caller must hold b.mu.
func (b *XTestBackend) movePointerLocked(ctx context.Context, x, y int, duration time.Duration) error {
	if duration <= 0 {
		return nil
	}
	cx, cy, err := b.conn.CursorPos()
	if err != nil {
		return fmt.Errorf("query pointer for move: %w", err)
	}
	from := input.Point{X: cx, Y: cy}
	to := b.clampPoint(input.Point{X: x, Y: y})
	path := input.NaturalPath(from, to)
	for i := range path {
		path[i] = b.clampPoint(path[i])
	}
	samples := input.ResamplePath(path, b.motionSteps(duration))
	steps := len(samples) - 1
	if steps <= 0 {
		return nil
	}
	stepDelay := duration / time.Duration(steps)
	for i := 1; i < len(samples); i++ {
		if err := ctxutil.Sleep(ctx, stepDelay); err != nil {
			return err
		}
		if i == len(samples)-1 {
			if err := b.fakeMotionChecked(samples[i].X, samples[i].Y); err != nil {
				return fmt.Errorf("xtest move: %w", err)
			}
		} else {
			b.fakeMotion(samples[i].X, samples[i].Y)
		}
	}
	b.sync()
	return nil
}

func (b *XTestBackend) MoveTo(ctx context.Context, x, y int, duration time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if duration <= 0 {
		if err := b.fakeMotionChecked(x, y); err != nil {
			return fmt.Errorf("xtest move: %w", err)
		}
		b.sync()
		return nil
	}
	return b.movePointerLocked(ctx, x, y, duration)
}

// moveToForPointerActionLocked glides the pointer to the target and pauses
// briefly so hover state settles before the button event fires. Caller must
// hold b.mu.
func (b *XTestBackend) moveToForPointerActionLocked(ctx context.Context, x, y int) error {
	cx, cy, err := b.conn.CursorPos()
	if err != nil {
		return fmt.Errorf("query pointer: %w", err)
	}
	dur := input.AdaptiveMoveDuration(input.Point{X: cx, Y: cy}, input.Point{X: x, Y: y})
	if dur > 0 {
		if err := b.movePointerLocked(ctx, x, y, dur); err != nil {
			return err
		}
	} else {
		if err := b.fakeMotionChecked(x, y); err != nil {
			return fmt.Errorf("xtest move: %w", err)
		}
		b.sync()
	}
	return ctxutil.Sleep(ctx, 18*time.Millisecond)
}

func (b *XTestBackend) MouseDown(ctx context.Context, x, y int, btn input.MouseButton) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	detail, err := buttonDetail(btn)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.moveToForPointerActionLocked(ctx, x, y); err != nil {
		return err
	}
	if err := b.fakeButtonChecked(true, detail); err != nil {
		return fmt.Errorf("xtest button press: %w", err)
	}
	b.sync()
	return nil
}

func (b *XTestBackend) MouseUp(ctx context.Context, x, y int, btn input.MouseButton) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	detail, err := buttonDetail(btn)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.moveToForPointerActionLocked(ctx, x, y); err != nil {
		return err
	}
	if err := b.fakeButtonChecked(false, detail); err != nil {
		return fmt.Errorf("xtest button release: %w", err)
	}
	b.sync()
	return nil
}

func (b *XTestBackend) Click(ctx context.Context, x, y int, btn input.MouseButton, count int) error {
	if count <= 0 {
		count = 1
	}
	detail, err := buttonDetail(btn)
	if err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := b.moveToForPointerActionLocked(ctx, x, y); err != nil {
		return err
	}

	for i := 0; i < count; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		b.fakeButton(true, detail)
		errWait := ctxutil.Sleep(ctx, 12*time.Millisecond)
		// Always release the button even if cancelled mid-click.
		releaseErr := b.fakeButtonChecked(false, detail)
		b.sync()
		if releaseErr != nil {
			return fmt.Errorf("xtest button release: %w", releaseErr)
		}
		if errWait != nil {
			return errWait
		}
		if i < count-1 {
			if err := ctxutil.Sleep(ctx, 40*time.Millisecond); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *XTestBackend) Drag(ctx context.Context, x1, y1, x2, y2 int, btn input.MouseButton, duration time.Duration) error {
	return b.DragPath(ctx, []input.Point{{X: x1, Y: y1}, {X: x2, Y: y2}}, btn, duration)
}

func (b *XTestBackend) DragPath(ctx context.Context, points []input.Point, btn input.MouseButton, duration time.Duration) (retErr error) {
	if len(points) < 2 {
		return fmt.Errorf("xtest drag path requires at least 2 points")
	}
	if duration <= 0 {
		duration = 200 * time.Millisecond
	}
	detail, err := buttonDetail(btn)
	if err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.moveToForPointerActionLocked(ctx, points[0].X, points[0].Y); err != nil {
		return err
	}
	b.fakeButton(true, detail)
	// Always release button on exit or cancellation so pointer never gets stuck pressed.
	defer func() {
		if err := b.fakeButtonChecked(false, detail); err != nil && retErr == nil {
			retErr = fmt.Errorf("xtest button release: %w", err)
		}
		b.sync()
	}()

	samples := input.ResamplePath(points, b.motionSteps(duration))
	steps := len(samples) - 1
	if steps <= 0 {
		return ctxutil.Sleep(ctx, 10*time.Millisecond)
	}
	stepDelay := duration / time.Duration(steps)

	for i := 1; i < len(samples); i++ {
		if err := ctxutil.Sleep(ctx, stepDelay); err != nil {
			return err
		}
		if i == steps {
			if err := b.fakeMotionChecked(samples[i].X, samples[i].Y); err != nil {
				return fmt.Errorf("xtest drag motion: %w", err)
			}
		} else {
			b.fakeMotion(samples[i].X, samples[i].Y)
		}
	}

	return ctxutil.Sleep(ctx, 10*time.Millisecond)
}

func (b *XTestBackend) Scroll(ctx context.Context, x, y, dy, dx int) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.moveToForPointerActionLocked(ctx, x, y); err != nil {
		return err
	}

	emitSteps := func(count int, negBtn, posBtn byte) error {
		if count == 0 {
			return nil
		}
		btn := posBtn
		n := count
		if count < 0 {
			btn = negBtn
			n = -count
		}
		n = input.ClampScrollSteps(n)
		if n == 0 {
			return nil
		}
		for i := 0; i < n; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			b.fakeButton(true, btn)
			if i == n-1 {
				if err := b.fakeButtonChecked(false, btn); err != nil {
					return fmt.Errorf("xtest scroll: %w", err)
				}
			} else {
				b.fakeButton(false, btn)
			}
			if i < n-1 {
				if err := ctxutil.Sleep(ctx, 10*time.Millisecond); err != nil {
					return err
				}
			}
		}
		return nil
	}

	// X11 scroll buttons: 4=up (dy<0), 5=down (dy>0), 6=left (dx<0), 7=right (dx>0).
	if err := emitSteps(dy, 4, 5); err != nil {
		b.sync()
		return err
	}
	err := emitSteps(dx, 6, 7)
	b.sync()
	return err
}

func (b *XTestBackend) Key(ctx context.Context, combo string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	mods, mainKey, err := input.SplitCombo(combo)
	if err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	var modKeycodes []xproto.Keycode
	hasShift := false
	for _, m := range mods {
		if m == "shift" {
			hasShift = true
		}
		var kc xproto.Keycode
		for _, ks := range modifierAltKeysyms[m] {
			if km, ok := b.conn.LookupKeysym(ks); ok {
				kc = km.Keycode
				break
			}
		}
		if kc == 0 {
			return fmt.Errorf("modifier %q not mapped in current X11 keymap", m)
		}
		modKeycodes = append(modKeycodes, kc)
	}

	var mainKC xproto.Keycode
	if mainKey != "" {
		ks, ok := input.KeysymForCanonical(mainKey)
		if !ok {
			return fmt.Errorf("unknown key keysym %q", mainKey)
		}
		km, ok := b.conn.LookupKeysym(xproto.Keysym(ks))
		if !ok {
			return fmt.Errorf("key %q not mapped in current X11 keymap", mainKey)
		}
		mainKC = km.Keycode
		if km.NeedShift && !hasShift {
			shiftKC := b.conn.ShiftKeycode()
			if shiftKC == 0 {
				return fmt.Errorf("key %q requires shift but no shift keycode is mapped", mainKey)
			}
			modKeycodes = append(modKeycodes, shiftKC)
		}
	}

	// Track actually pressed modifiers and guarantee release in reverse order via defer.
	pressed := make([]xproto.Keycode, 0, len(modKeycodes))
	defer func() {
		for i := len(pressed) - 1; i >= 0; i-- {
			b.fakeKey(false, pressed[i])
		}
		b.sync()
	}()

	for _, kc := range modKeycodes {
		b.fakeKey(true, kc)
		pressed = append(pressed, kc)
		if err := ctxutil.Sleep(ctx, 4*time.Millisecond); err != nil {
			return err
		}
	}

	if mainKC != 0 {
		b.fakeKey(true, mainKC)
		errWait := ctxutil.Sleep(ctx, 10*time.Millisecond)
		releaseErr := b.fakeKeyChecked(false, mainKC)
		if releaseErr != nil {
			return fmt.Errorf("xtest key release: %w", releaseErr)
		}
		if errWait != nil {
			return errWait
		}
	} else {
		// Standalone modifier press (e.g., "super"): brief hold before deferred release.
		if err := ctxutil.Sleep(ctx, 20*time.Millisecond); err != nil {
			return err
		}
	}

	return ctxutil.Sleep(ctx, 5*time.Millisecond)
}

func (b *XTestBackend) Close() error {
	// Conn lifecycle is managed by its owner.
	return nil
}
