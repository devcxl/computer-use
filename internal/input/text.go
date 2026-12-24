package input

import (
	"bytes"
	"computer-use/internal/ctxutil"
	"context"
	"errors"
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
		if tctx.Err() != nil {
			return "", false, tctx.Err()
		}
		// xsel exits non-zero when there is no selection owner or no text; treat
		// that as "no prior text", but surface real failures (e.g. xsel missing).
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("xsel read clipboard: %w", err)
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

// Clear removes the clipboard selection text (xsel -b -c).
func (c *XselClipboard) Clear(ctx context.Context) error {
	tctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	cmd := exec.CommandContext(tctx, c.Binary, "-b", "-c")
	c.applyDisplayEnv(cmd)
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("xsel clear clipboard: %w", err)
	}
	return nil
}

// clipboardClearer is implemented by clipboards that can clear their text
// without writing an empty string (used when restoring an empty clipboard).
type clipboardClearer interface {
	Clear(ctx context.Context) error
}

var defaultTerminalClasses = map[string]bool{
	"xfce4-terminal":         true,
	"alacritty":              true,
	"kitty":                  true,
	"xterm":                  true,
	"uxterm":                 true,
	"gnome-terminal":         true,
	"konsole":                true,
	"wezterm":                true,
	"foot":                   true,
	"st":                     true,
	"tilix":                  true,
	"terminator":             true,
	"urxvt":                  true,
	"rxvt":                   true,
	"org.wezfurlong.wezterm": true,
	"com.mitchellh.ghostty":  true,
	"ghostty":                true,
	"org.gnome.console":      true,
	"org.gnome.terminal":     true,
	"kgx":                    true,
	"qterminal":              true,
	"lxterminal":             true,
	"yakuake":                true,
	"guake":                  true,
	"tilda":                  true,
	"termite":                true,
	"contour":                true,
	"rio":                    true,
	"tabby":                  true,
	"hyper":                  true,
	"sakura":                 true,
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
	return strings.Contains(low, "terminal") ||
		strings.Contains(low, "wezterm") ||
		strings.Contains(low, "ghostty")
}

// ClipboardTextInjector implements TextInjector using clipboard paste with terminal
// shortcut special-casing and optional asynchronous clipboard restoration.
type ClipboardTextInjector struct {
	Backend           InputBackend
	Clipboard         Clipboard
	PreserveClipboard bool          // Backup & restore prior clipboard (adds 2 xsel calls + PasteSettle)
	PrePasteWait      time.Duration // Delay after writing clipboard before sending paste (default 15ms)
	PasteSettle       time.Duration // Delay after paste before restoring prior clipboard (default 120ms)
}

// NewClipboardTextInjector creates a TextInjector with sensible X11 defaults.
func NewClipboardTextInjector(backend InputBackend, cb Clipboard) *ClipboardTextInjector {
	if cb == nil {
		cb = NewXselClipboard()
	}
	return &ClipboardTextInjector{
		Backend:           backend,
		Clipboard:         cb,
		PreserveClipboard: true,
		PrePasteWait:      15 * time.Millisecond,
		PasteSettle:       120 * time.Millisecond,
	}
}

var _ TextInjector = (*ClipboardTextInjector)(nil)

// TypeText injects text into the active window by writing the clipboard and sending
// ctrl+shift+v (for terminals) or ctrl+v (for GUI apps). When PreserveClipboard is enabled,
// it backs up the prior clipboard and restores it after PasteSettle.
func (t *ClipboardTextInjector) TypeText(ctx context.Context, text string, windowClass string) error {
	if text == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	var prev string
	var hadPrev bool
	if t.PreserveClipboard {
		var err error
		prev, hadPrev, err = t.Clipboard.Read(ctx)
		if err != nil {
			return fmt.Errorf("backup clipboard: %w", err)
		}
	}

	if err := t.Clipboard.Write(ctx, text); err != nil {
		return err
	}

	// Ensure previous clipboard content is restored (or cleared) even if paste
	// fails or ctx cancels; otherwise the injected text would remain on the clipboard.
	if t.PreserveClipboard {
		defer func() {
			restoreCtx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
			defer cancel()
			if hadPrev {
				_ = t.Clipboard.Write(restoreCtx, prev)
				return
			}
			if clearer, ok := t.Clipboard.(clipboardClearer); ok {
				_ = clearer.Clear(restoreCtx)
				return
			}
			_ = t.Clipboard.Write(restoreCtx, "")
		}()
	}

	if err := ctxutil.Sleep(ctx, t.PrePasteWait); err != nil {
		return err
	}

	pasteCombo := "ctrl+v"
	if IsTerminalWindow(windowClass) {
		pasteCombo = "ctrl+shift+v"
	}
	if err := t.Backend.Key(ctx, pasteCombo); err != nil {
		return fmt.Errorf("send paste combo %q: %w", pasteCombo, err)
	}

	if !t.PreserveClipboard {
		return nil
	}
	return ctxutil.Sleep(ctx, t.PasteSettle)
}
