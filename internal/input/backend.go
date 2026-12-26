package input

import (
	"context"
	"time"
)

// MouseButton represents a physical mouse button.
type MouseButton string

const (
	ButtonLeft   MouseButton = "left"
	ButtonMiddle MouseButton = "middle"
	ButtonRight  MouseButton = "right"
)

// InputBackend defines atomic mouse and keyboard injection operations.
// Text injection and clipboard management are handled separately by TextInjector.
type InputBackend interface {
	Move(ctx context.Context, x, y int) error
	// MoveTo moves the pointer smoothly from its current position to (x, y)
	// over duration; duration <= 0 teleports directly.
	MoveTo(ctx context.Context, x, y int, duration time.Duration) error
	MouseDown(ctx context.Context, x, y int, btn MouseButton) error
	MouseUp(ctx context.Context, x, y int, btn MouseButton) error
	Click(ctx context.Context, x, y int, btn MouseButton, count int) error
	Drag(ctx context.Context, x1, y1, x2, y2 int, btn MouseButton, duration time.Duration) error
	// DragPath presses btn at points[0], follows the polyline through all
	// points over duration, and releases btn at the final point.
	DragPath(ctx context.Context, points []Point, btn MouseButton, duration time.Duration) error
	Scroll(ctx context.Context, x, y, dy, dx int) error
	Key(ctx context.Context, combo string) error
	Close() error
}

// TextInjector handles text entry (clipboard paste with terminal special-casing, or direct keystrokes).
type TextInjector interface {
	TypeText(ctx context.Context, text string, windowClass string) error
}
