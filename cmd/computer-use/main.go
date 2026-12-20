package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/input"
	"computer-use/internal/mcpserver"
	"computer-use/internal/ocr"
	"computer-use/internal/runtime"
	"computer-use/internal/vision"
	"computer-use/internal/x11"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
	case "probe":
		err = cmdProbe(os.Args[2:])
	case "smoke":
		err = cmdSmoke(os.Args[2:])
	case "run":
		err = cmdRun(os.Args[2:])
	case "mcp":
		err = cmdMCP(os.Args[2:])
	case "-h", "--help", "help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n\n", os.Args[1])
		printUsage()
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, `computer-use - Lightweight X11 GUI automation runner (Go)

Usage:
  computer-use probe [flags]         M0 environment probe (monitor, window, cursor, screenshot, xsel)
  computer-use smoke [flags]         M1 end-to-end smoke test (terminal + ASCII/Chinese + verify + logs)
  computer-use run [flags] <task>    Run cloud VLM desktop automation loop
  computer-use mcp [flags]           Run stdio MCP server for external agents (Claude Code, Cursor, etc.)

Environment variables (for run):
  CU_BASE_URL       OpenAI-compatible API base URL (e.g. https://.../v1)
  CU_API_KEY        API key (never logged or saved)
  CU_MODEL          Model name (e.g. qwen-vl-max, gemini-2.5-pro)
  CU_COORD_SCALE    normalized_1 | grid_1000 | pixel (default: normalized_1)
  CU_IMAGE_FORMAT   jpeg | png (default: jpeg)
  CU_HOTKEY         Emergency stop hotkey (default: super+f12)`)
}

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
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create output directory: %w", err)
		}
	}
	if err := os.WriteFile(*outPath, encoded, 0o644); err != nil {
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
		got, _, err := cb.Read(ctx)
		if err != nil {
			return fmt.Errorf("clipboard verify: %w", err)
		}
		if hadOrig {
			_ = cb.Write(ctx, orig)
		}
		if got != probeText {
			return fmt.Errorf("clipboard mismatch: got %q, want %q", got, probeText)
		}
		fmt.Printf("Clipboard: xsel round-trip OK (prior text restored=%v)\n", hadOrig)
	}

	return nil
}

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
		cancel(fmt.Errorf("%w: %s", runtime.ErrEmergencyStop, reason))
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

	cfg := runtime.DefaultRunnerConfig()
	cfg.MaxSteps = 10
	cfg.LogDir = *logDir

	runner := &runtime.Runner{
		Cfg:     cfg,
		Env:     conn,
		Backend: backend,
		Text:    input.NewClipboardTextInjector(backend, input.NewXselClipboardForDisplay(*display)),
		Vision:  scripted,
		Safety:  runtime.NewSafetyGate(buildSafetyConfig(*hotkey, false), os.Stdin, os.Stderr),
		Waiter:  runtime.NewWaiter(runtime.DefaultWaitConfig()),
		Logger:  slog.Default(),
	}

	report, err := runner.Run(ctx, "M1 smoke test: terminal ASCII and Chinese input")
	printReport(report)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && errors.Is(cause, runtime.ErrEmergencyStop) {
			return cause
		}
		return err
	}
	if report.StopReason != runtime.StopDone {
		return fmt.Errorf("smoke ended with stop_reason=%s (%s)", report.StopReason, report.Message)
	}
	return nil
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	display := fs.String("display", "", "X11 display (default: $DISPLAY)")
	baseURL := fs.String("base-url", envOr("CU_BASE_URL", ""), "OpenAI-compatible base URL")
	model := fs.String("model", envOr("CU_MODEL", ""), "VLM model name")
	coordScale := fs.String("coord-scale", envOr("CU_COORD_SCALE", string(action.ScaleNormalized1)), "normalized_1 | grid_1000 | pixel")
	imgFormat := fs.String("image-format", envOr("CU_IMAGE_FORMAT", "jpeg"), "jpeg | png")
	maxSteps := fs.Int("max-steps", 30, "maximum agent steps")
	logDir := fs.String("log-dir", "", "session log directory (default: ./sessions/run-<timestamp>)")
	hotkey := fs.String("hotkey", envOr("CU_HOTKEY", "super+f12"), "emergency stop hotkey")
	autoDenyHigh := fs.Bool("auto-deny-high", false, "automatically block danger-zone actions without terminal prompt")
	if err := fs.Parse(args); err != nil {
		return err
	}

	task := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if task == "" {
		return fmt.Errorf("missing task description: computer-use run [flags] <task>")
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
		cancel(fmt.Errorf("%w: %s", runtime.ErrEmergencyStop, reason))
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

	runCfg := runtime.DefaultRunnerConfig()
	runCfg.MaxSteps = *maxSteps
	runCfg.ImageFormat = *imgFormat
	runCfg.LogDir = *logDir

	runner := &runtime.Runner{
		Cfg:     runCfg,
		Env:     conn,
		Backend: backend,
		Text:    input.NewClipboardTextInjector(backend, input.NewXselClipboardForDisplay(*display)),
		Vision:  vlmClient,
		Safety:  runtime.NewSafetyGate(safetyCfg, os.Stdin, os.Stderr),
		Waiter:  runtime.NewWaiter(runtime.DefaultWaitConfig()),
		Logger:  slog.Default(),
	}

	report, err := runner.Run(ctx, task)
	printReport(report)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && errors.Is(cause, runtime.ErrEmergencyStop) {
			return cause
		}
		return err
	}
	return nil
}

func cmdMCP(args []string) error {
	// Never write logs to stdout in stdio MCP mode.
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(logger)

	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	fs.SetOutput(os.Stderr)
	display := fs.String("display", "", "X11 display (default: $DISPLAY)")
	coordScale := fs.String("coord-scale", envOr("CU_COORD_SCALE", string(action.ScaleGrid1000)), "grid_1000 | pixel | normalized_1")
	maxDim := fs.Int("max-dim", 896, "max screenshot dimension for MCP responses")
	imgFormat := fs.String("image-format", envOr("CU_IMAGE_FORMAT", "jpeg"), "jpeg | png")
	jpegQuality := fs.Int("jpeg-quality", 68, "JPEG quality 1-100")
	imageMode := fs.String("image-mode", mcpserver.ImageModeInline, "inline (MCP ImageContent) | file (temp file path)")
	grid := fs.Bool("grid", false, "overlay coordinate reference grid on screenshots by default")
	preserveClipboard := fs.Bool("preserve-clipboard", false, "backup and restore clipboard on type action (adds ~250ms per type)")
	ocrURL := fs.String("ocr-url", envOr("CU_OCR_URL", ""), "optional local RapidOCR sidecar URL (e.g. http://127.0.0.1:18640)")
	ocrMinScore := fs.Float64("ocr-min-score", 0.65, "minimum OCR confidence threshold [0..1]")
	hotkey := fs.String("hotkey", envOr("CU_HOTKEY", "super+f12"), "emergency stop hotkey (empty to disable)")
	autoDenyHigh := fs.Bool("auto-deny-high", false, "strictly block danger-zone actions even with confirm_danger_zone=true")
	logDir := fs.String("log-dir", "", "optional directory for MCP session.jsonl audit log")
	if err := fs.Parse(args); err != nil {
		return err
	}

	conn, err := x11.Open(*display)
	if err != nil {
		return err
	}
	defer conn.Close()

	baseCtx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()

	backend := x11.NewXTestBackend(conn)
	defer backend.Close()

	safetyCfg := buildSafetyConfig(*hotkey, *autoDenyHigh)

	textInj := input.NewClipboardTextInjector(backend, input.NewXselClipboardForDisplay(*display))
	textInj.PreserveClipboard = *preserveClipboard

	var ocrClient ocr.Recognizer
	if strings.TrimSpace(*ocrURL) != "" {
		oc, err := ocr.NewHTTPClient(ocr.ClientConfig{
			Endpoint: *ocrURL,
			MinScore: *ocrMinScore,
		})
		if err != nil {
			return err
		}
		ocrClient = oc
	}

	srv, err := mcpserver.New(mcpserver.Config{
		CoordScale:   action.CoordScale(*coordScale),
		MaxImageDim:  *maxDim,
		ImageFormat:  *imgFormat,
		JPEGQuality:  *jpegQuality,
		ImageMode:    *imageMode,
		GridOverlay:  *grid,
		AutoDenyHigh: *autoDenyHigh,
		LogDir:       *logDir,
	}, mcpserver.Dependencies{
		Env:     conn,
		Backend: backend,
		Text:    textInj,
		OCR:     ocrClient,
		Safety:  runtime.NewSafetyGate(safetyCfg, nil, nil),
		Waiter:  runtime.NewWaiter(runtime.DefaultWaitConfig()),
		Logger:  logger,
	})
	if err != nil {
		return err
	}
	defer srv.Close()

	// Watch emergency stop on an independent child context: triggering emergency stop latches
	// the MCP session as halted WITHOUT killing the server process (preventing client auto-restart).
	watchCtx, watchCancel := context.WithCancel(baseCtx)
	waitWatch, err := conn.WatchEmergencyStop(watchCtx, *hotkey, 5, 30*time.Millisecond, func(reason string) {
		srv.TriggerEmergencyStop(reason)
	})
	if err != nil {
		watchCancel()
		return err
	}
	defer func() {
		watchCancel()
		waitWatch()
	}()

	logger.Info("computer-use MCP server listening on stdio",
		"monitor", fmt.Sprintf("%dx%d", conn.Monitor.Width, conn.Monitor.Height),
		"coord_scale", *coordScale,
		"max_dim", *maxDim,
		"grid", *grid,
		"image_mode", *imageMode,
		"ocr_enabled", ocrClient != nil,
		"hotkey", *hotkey,
	)

	return srv.MCP().Run(baseCtx, &mcp.StdioTransport{})
}

func buildSafetyConfig(hotkey string, autoDenyHigh bool) runtime.SafetyConfig {
	cfg := runtime.DefaultSafetyConfig()
	cfg.AutoDenyHigh = autoDenyHigh
	if strings.TrimSpace(hotkey) != "" {
		// Prevent the agent from self-triggering the emergency stop hotkey.
		cfg.BlockedCombos = append(cfg.BlockedCombos, hotkey)
	}
	return cfg
}

func withDisplayEnv(env []string, display string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "DISPLAY=") {
			out = append(out, kv)
		}
	}
	return append(out, "DISPLAY="+display)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func printReport(r runtime.RunReport) {
	b, _ := json.MarshalIndent(r, "", "  ")
	fmt.Println(string(b))
}
