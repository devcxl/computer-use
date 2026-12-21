package main

import (
	"computer-use/internal/a11y"
	"computer-use/internal/x11"
	"context"
	"flag"
	"fmt"
	"image"
	"os"
	"time"
)

func cmdA11yProbe(args []string) error {
	fs := flag.NewFlagSet("a11y-probe", flag.ExitOnError)
	display := fs.String("display", "", "X11 display (default: $DISPLAY)")
	enable := fs.Bool("enable", false, "set org.a11y.Status.IsEnabled=true before querying")
	if err := fs.Parse(args); err != nil {
		return err
	}

	conn, err := x11.Open(*display)
	if err != nil {
		return err
	}
	defer conn.Close()

	win, err := conn.ActiveWindow()
	if err != nil {
		return err
	}

	ctx := context.Background()
	ap := a11y.NewATSPIProvider(a11y.DefaultConfig())
	defer ap.Close()

	if *enable {
		if err := ap.SetEnabled(ctx, true); err != nil {
			fmt.Fprintf(os.Stderr, "warn: SetEnabled(true): %v\n", err)
		}
	}
	enabled, enErr := ap.IsEnabled(ctx)
	fmt.Printf("Window  : id=0x%x pid=%d wm_class=%q title=%q\n", win.ID, win.PID, win.WMClass, win.Title)
	if enErr != nil {
		fmt.Printf("AT-SPI2 : unavailable (%v)\n", enErr)
		return nil
	}
	fmt.Printf("AT-SPI2 : IsEnabled=%v\n", enabled)

	t0 := time.Now()
	elems, err := ap.QueryWindow(ctx, win, image.Rectangle{})
	elapsed := time.Since(t0).Milliseconds()
	if err != nil {
		return err
	}
	fmt.Printf("Controls: %d interactive elements (%dms)\n", len(elems), elapsed)
	for i, e := range elems {
		extra := ""
		if e.Checked != nil {
			extra += fmt.Sprintf(" checked=%v", *e.Checked)
		}
		if e.Value != "" {
			extra += fmt.Sprintf(" value=%q", e.Value)
		}
		fmt.Printf("[%02d] role=%-10s box=(%d,%d %dx%d) label=%q%s\n",
			i+1, e.Role, e.Box.Min.X, e.Box.Min.Y, e.Box.Dx(), e.Box.Dy(), e.Label(), extra)
	}
	return nil
}
