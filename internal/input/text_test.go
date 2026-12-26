package input

import (
	"context"
	"testing"
	"time"
)

type fakeClipboard struct {
	content string
	has     bool
	writes  []string
}

func (f *fakeClipboard) Read(ctx context.Context) (string, bool, error) {
	return f.content, f.has, nil
}

func (f *fakeClipboard) Write(ctx context.Context, text string) error {
	f.content = text
	f.has = true
	f.writes = append(f.writes, text)
	return nil
}

type fakeBackend struct {
	keys []string
}

func (f *fakeBackend) Move(ctx context.Context, x, y int) error                       { return nil }
func (f *fakeBackend) MoveTo(ctx context.Context, x, y int, d time.Duration) error    { return nil }
func (f *fakeBackend) MouseDown(ctx context.Context, x, y int, btn MouseButton) error { return nil }
func (f *fakeBackend) MouseUp(ctx context.Context, x, y int, btn MouseButton) error   { return nil }
func (f *fakeBackend) Click(ctx context.Context, x, y int, btn MouseButton, count int) error {
	return nil
}
func (f *fakeBackend) Drag(ctx context.Context, x1, y1, x2, y2 int, btn MouseButton, d time.Duration) error {
	return nil
}
func (f *fakeBackend) DragPath(ctx context.Context, points []Point, btn MouseButton, d time.Duration) error {
	return nil
}
func (f *fakeBackend) Scroll(ctx context.Context, x, y, dy, dx int) error { return nil }
func (f *fakeBackend) Key(ctx context.Context, combo string) error {
	f.keys = append(f.keys, combo)
	return nil
}
func (f *fakeBackend) Close() error { return nil }

func TestClipboardTextInjectorTerminalAndRestore(t *testing.T) {
	cb := &fakeClipboard{content: "user-original-clip", has: true}
	be := &fakeBackend{}
	inj := &ClipboardTextInjector{
		Backend:           be,
		Clipboard:         cb,
		PreserveClipboard: true,
		PrePasteWait:      time.Millisecond,
		PasteSettle:       time.Millisecond,
	}

	// Terminal should receive ctrl+shift+v and restore original clipboard.
	if err := inj.TypeText(context.Background(), "echo 你好", "Xfce4-terminal"); err != nil {
		t.Fatalf("TypeText terminal failed: %v", err)
	}
	if len(be.keys) != 1 || be.keys[0] != "ctrl+shift+v" {
		t.Fatalf("expected ctrl+shift+v, got %v", be.keys)
	}
	if cb.content != "user-original-clip" {
		t.Fatalf("clipboard not restored: got %q", cb.content)
	}
	if len(cb.writes) != 2 || cb.writes[0] != "echo 你好" || cb.writes[1] != "user-original-clip" {
		t.Fatalf("unexpected clipboard write history: %v", cb.writes)
	}

	// Normal GUI app should receive ctrl+v.
	if err := inj.TypeText(context.Background(), "hello", "Firefox"); err != nil {
		t.Fatalf("TypeText gui failed: %v", err)
	}
	if len(be.keys) != 2 || be.keys[1] != "ctrl+v" {
		t.Fatalf("expected ctrl+v for GUI app, got %v", be.keys)
	}
}

func TestClipboardTextInjectorFastModeNoRestore(t *testing.T) {
	cb := &fakeClipboard{content: "old", has: true}
	be := &fakeBackend{}
	inj := &ClipboardTextInjector{
		Backend:           be,
		Clipboard:         cb,
		PreserveClipboard: false,
		PrePasteWait:      time.Millisecond,
		PasteSettle:       500 * time.Millisecond, // must be skipped in fast mode
	}

	start := time.Now()
	if err := inj.TypeText(context.Background(), "你好", "wechat"); err != nil {
		t.Fatalf("TypeText fast mode failed: %v", err)
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("fast mode should skip PasteSettle sleep")
	}
	if len(cb.writes) != 1 || cb.writes[0] != "你好" {
		t.Fatalf("fast mode should only write clipboard once, got %v", cb.writes)
	}
	if len(be.keys) != 1 || be.keys[0] != "ctrl+v" {
		t.Fatalf("expected ctrl+v, got %v", be.keys)
	}
}

type clearingClipboard struct {
	fakeClipboard
	cleared int
}

func (c *clearingClipboard) Clear(ctx context.Context) error {
	c.cleared++
	c.content = ""
	c.has = false
	return nil
}

func TestClipboardTextInjectorRestoresEmptyClipboard(t *testing.T) {
	cb := &fakeClipboard{has: false}
	be := &fakeBackend{}
	inj := &ClipboardTextInjector{
		Backend:           be,
		Clipboard:         cb,
		PreserveClipboard: true,
		PrePasteWait:      time.Millisecond,
		PasteSettle:       time.Millisecond,
	}
	if err := inj.TypeText(context.Background(), "secret", "Firefox"); err != nil {
		t.Fatalf("TypeText: %v", err)
	}
	if len(cb.writes) != 2 || cb.writes[0] != "secret" || cb.writes[1] != "" {
		t.Fatalf("expected injected text then clear, got %v", cb.writes)
	}
	if cb.content != "" {
		t.Fatalf("clipboard should be cleared, got %q", cb.content)
	}

	cc := &clearingClipboard{}
	inj2 := &ClipboardTextInjector{
		Backend:           &fakeBackend{},
		Clipboard:         cc,
		PreserveClipboard: true,
		PrePasteWait:      time.Millisecond,
		PasteSettle:       time.Millisecond,
	}
	if err := inj2.TypeText(context.Background(), "secret", "Firefox"); err != nil {
		t.Fatalf("TypeText: %v", err)
	}
	if cc.cleared != 1 {
		t.Fatalf("expected Clear to be used for empty prior clipboard, got %d calls", cc.cleared)
	}
}

func TestIsTerminalWindowClasses(t *testing.T) {
	for _, class := range []string{
		"Xfce4-terminal", "xfce4-terminal", "Alacritty", "kitty", "org.wezfurlong.wezterm",
		"com.mitchellh.ghostty", "ghostty", "org.gnome.Console", "qterminal", "foot",
	} {
		if !IsTerminalWindow(class) {
			t.Errorf("IsTerminalWindow(%q) = false, want true", class)
		}
	}
	for _, class := range []string{"Firefox", "code", "Chromium", ""} {
		if IsTerminalWindow(class) {
			t.Errorf("IsTerminalWindow(%q) = true, want false", class)
		}
	}
}
