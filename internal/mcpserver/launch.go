package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/apps"
	"computer-use/internal/ctxutil"
)

func (s *Server) launchApp(ctx context.Context, act action.Action) error {
	wm, err := s.windowManager()
	if err != nil {
		return err
	}
	if act.App == nil || strings.TrimSpace(*act.App) == "" {
		return fmt.Errorf("launch action requires non-empty app")
	}
	entries, err := apps.List(true)
	if err != nil {
		return fmt.Errorf("list applications: %w", err)
	}
	entry, err := apps.Resolve(entries, *act.App)
	if err != nil {
		return err
	}

	windows, err := wm.ListWindows()
	if err != nil {
		return fmt.Errorf("list windows: %w", err)
	}
	if w := matchEntryWindow(entry, windows); w != nil {
		if err := wm.ActivateWindow(w.ID); err != nil {
			return fmt.Errorf("activate existing %q window: %w", entry.Name, err)
		}
		return nil
	}

	pid, err := apps.Start(entry, act.Args)
	if err != nil {
		return err
	}

	timeoutMs := action.DefaultLaunchTimeoutMs
	if act.TimeoutMs != nil {
		timeoutMs = *act.TimeoutMs
	}
	timeout := time.Duration(timeoutMs) * time.Millisecond
	deadline := time.Now().Add(timeout)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		windows, lerr := wm.ListWindows()
		if lerr == nil {
			if w := matchEntryWindow(entry, windows); w != nil {
				if err := wm.ActivateWindow(w.ID); err != nil {
					return fmt.Errorf("activate launched %q window: %w", entry.Name, err)
				}
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("launched %q (pid %d) but no matching window appeared within %s; call desktop_windows to inspect", entry.Name, pid, timeout)
		}
		if err := ctxutil.Sleep(ctx, 120*time.Millisecond); err != nil {
			return err
		}
	}
}
