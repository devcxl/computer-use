package input

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Clipboard abstracts X11 clipboard read/write operations for testability.
type Clipboard interface {
	Read(ctx context.Context) (string, bool, error)
	Write(ctx context.Context, text string) error
}

// XselClipboard interacts with the X11 CLIPBOARD selection via xsel -b.
type XselClipboard struct {
	Binary  string
	Display string // Optional X11 DISPLAY override (e.g. ":0")
	Timeout time.Duration
}

// NewXselClipboard returns a Clipboard backed by the system xsel binary.
func NewXselClipboard() *XselClipboard {
	return NewXselClipboardForDisplay("")
}

// NewXselClipboardForDisplay returns a Clipboard targeting a specific X11 DISPLAY.
func NewXselClipboardForDisplay(display string) *XselClipboard {
	return &XselClipboard{
		Binary:  "xsel",
		Display: display,
		Timeout: 1 * time.Second,
	}
}

func (c *XselClipboard) applyDisplayEnv(cmd *exec.Cmd) {
	if c.Display == "" {
		return
	}
	env := os.Environ()
	filtered := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "DISPLAY=") {
			filtered = append(filtered, kv)
		}
	}
	filtered = append(filtered, "DISPLAY="+c.Display)
	cmd.Env = filtered
}

func (c *XselClipboard) Read(ctx context.Context) (string, bool, error) {
	tctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()

	cmd := exec.CommandContext(tctx, c.Binary, "-b", "-o")
	c.applyDisplayEnv(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		// Empty clipboard or non-text owner commonly exits non-zero; treat as no prior text.
		if tctx.Err() != nil {
			return "", false, tctx.Err()
		}
		return "", false, nil
	}
	return out.String(), true, nil
}

func (c *XselClipboard) Write(ctx context.Context, text string) error {
	tctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()

	cmd := exec.CommandContext(tctx, c.Binary, "-b", "-i")
	c.applyDisplayEnv(cmd)
	cmd.Stdin = strings.NewReader(text)
	// Avoid inheriting stdout/stderr pipes that could block if xsel forks.
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("xsel write clipboard: %w", err)
	}
	return nil
}

var defaultTerminalClasses = map[string]bool{
	"xfce4-terminal": true,
	"alacritty":      true,
	"kitty":          true,
	"xterm":          true,
	"uxterm":         true,
	"gnome-terminal": true,
	"konsole":        true,
	"wezterm":        true,
	"foot":           true,
	"st":             true,
	"tilix":          true,
	"terminator":     true,
	"urxvt":          true,
	"rxvt":           true,
}

// IsTerminalWindow reports whether the X11 WM_CLASS corresponds to a terminal emulator.
func IsTerminalWindow(wmClass string) bool {
	low := strings.ToLower(strings.TrimSpace(wmClass))
	if low == "" {
		return false
	}
	if defaultTerminalClasses[low] {
		return true
	}
	return strings.Contains(low, "terminal")
}

// ClipboardTextInjector implements TextInjector using clipboard paste with terminal
// shortcut special-casing and asynchronous clipboard restoration.
type ClipboardTextInjector struct {
	Backend      InputBackend
	Clipboard    Clipboard
	PasteSettle  time.Duration // Delay after paste before restoring prior clipboard (default 180ms)
	PrePasteWait time.Duration // Delay after writing clipboard before sending paste (default 30ms)
}

// NewClipboardTextInjector creates a TextInjector with sensible X11 defaults.
func NewClipboardTextInjector(backend InputBackend, cb Clipboard) *ClipboardTextInjector {
	if cb == nil {
		cb = NewXselClipboard()
	}
	return &ClipboardTextInjector{
		Backend:      backend,
		Clipboard:    cb,
		PrePasteWait: 30 * time.Millisecond,
		PasteSettle:  180 * time.Millisecond,
	}
}

var _ TextInjector = (*ClipboardTextInjector)(nil)

// TypeText injects text into the active window by backing up the clipboard,
// pasting with ctrl+shift+v (for terminals) or ctrl+v (for GUI apps), waiting
// for X11 async SelectionRequest completion, and restoring the prior clipboard.
func (t *ClipboardTextInjector) TypeText(ctx context.Context, text string, windowClass string) error {
	if text == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	prev, hadPrev, err := t.Clipboard.Read(ctx)
	if err != nil {
		return fmt.Errorf("backup clipboard: %w", err)
	}

	if err := t.Clipboard.Write(ctx, text); err != nil {
		return err
	}

	// Ensure previous clipboard content is restored even if paste fails or ctx cancels.
	defer func() {
		if hadPrev {
			restoreCtx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
			defer cancel()
			_ = t.Clipboard.Write(restoreCtx, prev)
		}
	}()

	if err := sleepDuration(ctx, t.PrePasteWait); err != nil {
		return err
	}

	pasteCombo := "ctrl+v"
	if IsTerminalWindow(windowClass) {
		pasteCombo = "ctrl+shift+v"
	}
	if err := t.Backend.Key(ctx, pasteCombo); err != nil {
		return fmt.Errorf("send paste combo %q: %w", pasteCombo, err)
	}

	return sleepDuration(ctx, t.PasteSettle)
}

func sleepDuration(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-tm.C:
		return nil
	}
}
