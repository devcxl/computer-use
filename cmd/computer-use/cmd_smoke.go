package main

import (
	"computer-use/internal/action"
	"computer-use/internal/agent"
	"computer-use/internal/input"
	"computer-use/internal/safety"
	"computer-use/internal/vision"
	"computer-use/internal/x11"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func cmdSmoke(args []string) error {
	fs := flag.NewFlagSet("smoke", flag.ExitOnError)
	display := fs.String("display", "", "X11 display (default: $DISPLAY)")
	logDir := fs.String("log-dir", "", "session log directory (default: ./sessions/smoke-<timestamp>)")
	hotkey := fs.String("hotkey", envOr("CU_HOTKEY", "super+f12"), "emergency stop hotkey (empty to disable)")
	keepTerm := fs.Bool("keep-terminal", false, "keep the spawned terminal open after smoke test")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *logDir == "" {
		*logDir = filepath.Join("sessions", "smoke-"+time.Now().Format("20060102-150405"))
	}

	conn, err := x11.Open(*display)
	if err != nil {
		return err
	}
	defer conn.Close()

	baseCtx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()
	ctx, cancel := context.WithCancelCause(baseCtx)

	waitWatch, err := conn.WatchEmergencyStop(ctx, *hotkey, 5, 30*time.Millisecond, func(reason string) {
		slog.Warn("emergency stop triggered", "reason", reason)
		cancel(fmt.Errorf("%w: %s", safety.ErrEmergencyStop, reason))
	})
	if err != nil {
		cancel(nil)
		return err
	}
	// Cancel and wait for watcher goroutine to exit BEFORE defer conn.Close() runs.
	defer func() {
		cancel(nil)
		waitWatch()
	}()

	prevWin, _ := conn.ActiveWindow()

	// Launch an isolated terminal process for deterministic M1 smoke testing.
	termBin := "xfce4-terminal"
	var termArgs []string
	if _, err := exec.LookPath(termBin); err == nil {
		termArgs = []string{"--disable-server"}
	} else {
		termBin = "xterm"
	}
	termCmd := exec.Command(termBin, termArgs...)
	if *display != "" {
		termCmd.Env = withDisplayEnv(os.Environ(), *display)
	}
	if err := termCmd.Start(); err != nil {
		return fmt.Errorf("launch %s: %w", termBin, err)
	}
	if !*keepTerm {
		defer func() {
			if termCmd.Process != nil {
				_ = termCmd.Process.Kill()
				_, _ = termCmd.Process.Wait()
			}
		}()
	}

	// Wait up to 3s for the NEW terminal window (distinct from prevWin) to take focus.
	focused := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if win, err := conn.ActiveWindow(); err == nil && win.ID != 0 && win.ID != prevWin.ID && input.IsTerminalWindow(win.WMClass) {
			focused = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !focused {
		return fmt.Errorf("timed out waiting for new %s window to receive focus", termBin)
	}
	// Let shell prompt finish initializing.
	time.Sleep(350 * time.Millisecond)

	textCmd := `echo hi && echo "你好 computer-use"`
	enterKey := "enter"
	waitMs := 500
	scripted := vision.NewScriptedClient(
		action.Action{
			Type:    action.ActType,
			Text:    &textCmd,
			Thought: "paste ASCII and Chinese command into terminal",
			Reason:  "M1 smoke text injection check",
		},
		action.Action{
			Type:    action.ActKey,
			Key:     &enterKey,
			Thought: "execute command",
			Reason:  "submit command and verify frame diff",
		},
		action.Action{
			Type:       action.ActWait,
			DurationMs: &waitMs,
			Thought:    "let output remain visible briefly",
			Reason:     "smoke settle",
		},
		action.Action{
			Type:    action.ActDone,
			Thought: "smoke complete",
			Reason:  "terminal ASCII + Chinese smoke succeeded",
		},
	)

	backend := x11.NewXTestBackend(conn)
	defer backend.Close()

	cfg := agent.DefaultRunnerConfig()
	cfg.MaxSteps = 10
	cfg.LogDir = *logDir

	runner := &agent.Runner{
		Cfg:     cfg,
		Env:     conn,
		Backend: backend,
		Text:    input.NewClipboardTextInjector(backend, input.NewXselClipboardForDisplay(*display)),
		Vision:  scripted,
		Safety:  safety.NewSafetyGate(buildSafetyConfig(*hotkey, false), os.Stdin, os.Stderr),
		Waiter:  agent.NewWaiter(agent.DefaultWaitConfig()),
		Logger:  slog.Default(),
	}

	report, err := runner.Run(ctx, "M1 smoke test: terminal ASCII and Chinese input")
	printReport(report)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && errors.Is(cause, safety.ErrEmergencyStop) {
			return cause
		}
		return err
	}
	if report.StopReason != agent.StopDone {
		return fmt.Errorf("smoke ended with stop_reason=%s (%s)", report.StopReason, report.Message)
	}
	return nil
}
