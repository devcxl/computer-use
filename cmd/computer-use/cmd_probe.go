package main

import (
	"computer-use/internal/input"
	"computer-use/internal/x11"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func cmdProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	display := fs.String("display", "", "X11 display (default: $DISPLAY)")
	outPath := fs.String("out", "probe.jpg", "output screenshot path")
	maxDim := fs.Int("max-dim", 1280, "max dimension for scaled screenshot")
	format := fs.String("format", "jpeg", "screenshot format: jpeg or png")
	skipClip := fs.Bool("skip-clipboard", false, "skip xsel clipboard round-trip check")
	if err := fs.Parse(args); err != nil {
		return err
	}

	conn, err := x11.Open(*display)
	if err != nil {
		return err
	}
	defer conn.Close()

	cx, cy, err := conn.CursorPos()
	if err != nil {
		return err
	}
	win, err := conn.ActiveWindow()
	if err != nil {
		return err
	}

	t0 := time.Now()
	frame, err := conn.CapturePrimary()
	if err != nil {
		return err
	}
	capMs := time.Since(t0).Milliseconds()

	t1 := time.Now()
	encoded, ew, eh, err := x11.EncodeImage(frame, *format, *maxDim, 85)
	if err != nil {
		return err
	}
	encMs := time.Since(t1).Milliseconds()

	if dir := filepath.Dir(*outPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create output directory: %w", err)
		}
	}
	if err := os.WriteFile(*outPath, encoded, 0o600); err != nil {
		return fmt.Errorf("write screenshot: %w", err)
	}

	fmt.Printf("Monitor : %s %dx%d+%d+%d (primary=%v)\n",
		conn.Monitor.Name, conn.Monitor.Width, conn.Monitor.Height, conn.Monitor.X, conn.Monitor.Y, conn.Monitor.Primary)
	fmt.Printf("Cursor  : (%d, %d)\n", cx, cy)
	fmt.Printf("Window  : id=0x%x wm_class=%q title=%q\n", win.ID, win.WMClass, win.Title)
	fmt.Printf("Capture : %s (%dx%d, %d bytes, capture=%dms encode=%dms)\n",
		*outPath, ew, eh, len(encoded), capMs, encMs)

	if !*skipClip {
		ctx := context.Background()
		cb := input.NewXselClipboardForDisplay(*display)
		orig, hadOrig, err := cb.Read(ctx)
		if err != nil {
			return fmt.Errorf("clipboard read: %w", err)
		}
		probeText := "computer-use-probe-你好"
		if err := cb.Write(ctx, probeText); err != nil {
			return fmt.Errorf("clipboard write: %w", err)
		}
		defer func() {
			if hadOrig {
				_ = cb.Write(ctx, orig)
			} else {
				_ = cb.Clear(ctx)
			}
		}()
		got, _, err := cb.Read(ctx)
		if err != nil {
			return fmt.Errorf("clipboard verify: %w", err)
		}
		if got != probeText {
			return fmt.Errorf("clipboard mismatch: got %q, want %q", got, probeText)
		}
		fmt.Printf("Clipboard: xsel round-trip OK (prior text restored=%v)\n", hadOrig)
	}

	return nil
}
