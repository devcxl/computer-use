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
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	display := fs.String("display", "", "X11 display (default: $DISPLAY)")
	baseURL := fs.String("base-url", envOr("CU_BASE_URL", ""), "OpenAI-compatible base URL")
	model := fs.String("model", envOr("CU_MODEL", ""), "VLM model name")
	coordScale := fs.String("coord-scale", envOr("CU_COORD_SCALE", string(action.ScaleNormalized1)), "normalized_1 | grid_1000 | pixel")
	imgFormat := fs.String("image-format", envOr("CU_IMAGE_FORMAT", "jpeg"), "jpeg | png")
	maxSteps := fs.Int("max-steps", 30, "maximum agent steps")
	logDir := fs.String("log-dir", "", "session log directory (default: ./sessions/run-<timestamp>)")
	hotkey := fs.String("hotkey", envHotkey("CU_HOTKEY", "super+f12"), "emergency stop hotkey")
	autoDenyHigh := fs.Bool("auto-deny-high", false, "automatically block danger-zone actions without terminal prompt")
	if err := fs.Parse(args); err != nil {
		return err
	}

	task := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if task == "" {
		return fmt.Errorf("missing task description: computer-use run [flags] <task>")
	}
	if *maxSteps <= 0 {
		return fmt.Errorf("max-steps must be positive, got %d", *maxSteps)
	}
	switch strings.ToLower(strings.TrimSpace(*imgFormat)) {
	case "jpeg", "jpg", "png":
	default:
		return fmt.Errorf("unsupported image-format %q (want jpeg or png)", *imgFormat)
	}
	if *logDir == "" {
		*logDir = filepath.Join("sessions", "run-"+time.Now().Format("20060102-150405"))
	}

	vlmClient, err := vision.NewOpenAIClient(vision.OpenAIConfig{
		BaseURL:    *baseURL,
		APIKey:     os.Getenv("CU_API_KEY"),
		Model:      *model,
		CoordScale: action.CoordScale(*coordScale),
	})
	if err != nil {
		return err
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
	}, func(err error) {
		slog.Warn("emergency stop monitor error", "err", err)
	})
	if err != nil {
		cancel(nil)
		return err
	}
	defer func() {
		cancel(nil)
		waitWatch()
	}()

	backend := x11.NewXTestBackend(conn)
	defer backend.Close()

	safetyCfg := buildSafetyConfig(*hotkey, *autoDenyHigh)

	runCfg := agent.DefaultRunnerConfig()
	runCfg.MaxSteps = *maxSteps
	runCfg.ImageFormat = *imgFormat
	runCfg.LogDir = *logDir

	runner := &agent.Runner{
		Cfg:     runCfg,
		Env:     conn,
		Backend: backend,
		Text:    input.NewClipboardTextInjector(backend, input.NewXselClipboardForDisplay(*display)),
		Vision:  vlmClient,
		Safety:  safety.NewSafetyGate(safetyCfg, os.Stdin, os.Stderr),
		Waiter:  agent.NewWaiter(agent.DefaultWaitConfig()),
		Logger:  slog.Default(),
	}

	report, err := runner.Run(ctx, task)
	printReport(report)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && errors.Is(cause, safety.ErrEmergencyStop) {
			return cause
		}
		return err
	}
	return runOutcomeError(report)
}

func runOutcomeError(report agent.RunReport) error {
	if report.StopReason == agent.StopDone {
		return nil
	}
	return fmt.Errorf("run ended with stop_reason=%s: %s", report.StopReason, report.Message)
}
