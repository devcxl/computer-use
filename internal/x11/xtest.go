package x11

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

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

func (b *XTestBackend) sync() {
	b.conn.X.Sync()
}

func (b *XTestBackend) Move(ctx context.Context, x, y int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fakeMotion(x, y)
	b.sync()
	return nil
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
	b.fakeMotion(x, y)
	b.fakeButton(true, detail)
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
	b.fakeMotion(x, y)
	b.fakeButton(false, detail)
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

	b.fakeMotion(x, y)
	if err := waitCtx(ctx, 5*time.Millisecond); err != nil {
		return err
	}

	for i := 0; i < count; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		b.fakeButton(true, detail)
		errWait := waitCtx(ctx, 12*time.Millisecond)
		// Always release the button even if cancelled mid-click.
		b.fakeButton(false, detail)
		b.sync()
		if errWait != nil {
			return errWait
		}
		if i < count-1 {
			if err := waitCtx(ctx, 40*time.Millisecond); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *XTestBackend) Drag(ctx context.Context, x1, y1, x2, y2 int, btn input.MouseButton, duration time.Duration) error {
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
	b.fakeMotion(x1, y1)
	if err := waitCtx(ctx, 8*time.Millisecond); err != nil {
		return err
	}
	b.fakeButton(true, detail)
	// Always release button on exit or cancellation so pointer never gets stuck pressed.
	defer func() {
		b.fakeButton(false, detail)
		b.sync()
	}()

	steps := int(duration / (16 * time.Millisecond))
	if steps < 4 {
		steps = 4
	}
	stepDelay := duration / time.Duration(steps)

	for i := 1; i <= steps; i++ {
		if err := waitCtx(ctx, stepDelay); err != nil {
			return err
		}
		t := float64(i) / float64(steps)
		cx := int(math.Round(float64(x1) + t*float64(x2-x1)))
		cy := int(math.Round(float64(y1) + t*float64(y2-y1)))
		b.fakeMotion(cx, cy)
	}

	return waitCtx(ctx, 10*time.Millisecond)
}

func (b *XTestBackend) Scroll(ctx context.Context, x, y, dy, dx int) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	b.fakeMotion(x, y)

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
		if n > 50 {
			n = 50
		}
		for i := 0; i < n; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			b.fakeButton(true, btn)
			b.fakeButton(false, btn)
			if i < n-1 {
				if err := waitCtx(ctx, 6*time.Millisecond); err != nil {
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
			if shiftKC := b.conn.ShiftKeycode(); shiftKC != 0 {
				modKeycodes = append(modKeycodes, shiftKC)
			}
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
		if err := waitCtx(ctx, 4*time.Millisecond); err != nil {
			return err
		}
	}

	if mainKC != 0 {
		b.fakeKey(true, mainKC)
		errWait := waitCtx(ctx, 10*time.Millisecond)
		b.fakeKey(false, mainKC)
		if errWait != nil {
			return errWait
		}
	} else {
		// Standalone modifier press (e.g., "super"): brief hold before deferred release.
		if err := waitCtx(ctx, 20*time.Millisecond); err != nil {
			return err
		}
	}

	return waitCtx(ctx, 5*time.Millisecond)
}

func (b *XTestBackend) Close() error {
	// Conn lifecycle is managed by its owner.
	return nil
}

func waitCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
