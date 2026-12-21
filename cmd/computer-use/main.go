package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"computer-use/internal/a11y"
	"computer-use/internal/action"
	"computer-use/internal/input"
	"computer-use/internal/mcpserver"
	"computer-use/internal/ocr"
	"computer-use/internal/ort"
	"computer-use/internal/runtime"
	"computer-use/internal/uidet"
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
	case "ocr-init":
		err = cmdOCRInit(os.Args[2:])
	case "ocr-probe":
		err = cmdOCRProbe(os.Args[2:])
	case "ui-probe":
		err = cmdUIProbe(os.Args[2:])
	case "a11y-probe":
		err = cmdA11yProbe(os.Args[2:])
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
  computer-use mcp [flags]           Run stdio MCP server for external agents (auto-loads embedded OCR if initialized)
  computer-use ocr-init [flags]      Download embedded PP-OCRv4 + OmniParser icon_detect ONNX models
  computer-use ocr-probe [flags] <img> Test embedded OCR on an image file (CUDA/CPU mode, latency, text)
  computer-use ui-probe [flags] <img>  Test embedded OmniParser icon/control ONNX detector on an image
  computer-use a11y-probe [flags]    Inspect AT-SPI2 accessibility status and active window UI controls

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

	defMCP := mcpserver.DefaultConfig()
	defOCR := ocr.DefaultPPOCRConfig()
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	fs.SetOutput(os.Stderr)
	display := fs.String("display", "", "X11 display (default: $DISPLAY)")
	coordScale := fs.String("coord-scale", envOr("CU_COORD_SCALE", string(defMCP.CoordScale)), "grid_1000 | pixel | normalized_1")
	maxDim := fs.Int("max-dim", defMCP.MaxImageDim, "max screenshot dimension for MCP responses")
	imgFormat := fs.String("image-format", envOr("CU_IMAGE_FORMAT", defMCP.ImageFormat), "jpeg | png")
	jpegQuality := fs.Int("jpeg-quality", defMCP.JPEGQuality, "JPEG quality 1-100")
	imageMode := fs.String("image-mode", defMCP.ImageMode, "inline (MCP ImageContent) | file (temp file path)")
	grid := fs.Bool("grid", defMCP.GridOverlay, "overlay coordinate reference grid on screenshots by default")
	autoMarks := fs.Bool("auto-marks", defMCP.AutoMarks, "overlay Set-of-Mark badges on uncropped full-screen desktop_state by default")
	takeoverThresh := fs.Int("takeover-thresh", defMCP.TakeoverThresh, "unexpected pointer movement in pixels that pauses a running sequence as user_takeover (0 to disable)")
	preserveClipboard := fs.Bool("preserve-clipboard", false, "backup and restore clipboard on type action (adds 2 xsel calls + 120ms settle)")
	ocrModelDir := fs.String("ocr-model-dir", envOr("CU_OCR_MODEL_DIR", defOCR.ModelDir), "embedded ONNX model directory (PP-OCRv4 + icon_detect, auto-loaded when ready)")
	ocrCUDA := fs.Bool("ocr-cuda", defOCR.UseCUDA, "use CUDA GPU acceleration for embedded ONNX models (falls back to CPU automatically)")
	ocrURL := fs.String("ocr-url", envOr("CU_OCR_URL", ""), "optional external HTTP OCR endpoint override")
	noOCR := fs.Bool("no-ocr", false, "disable OCR even when embedded models are installed")
	noUIDet := fs.Bool("no-ui-det", false, "disable embedded OmniParser UI icon detector even when icon_detect.onnx is installed")
	ocrMinScore := fs.Float64("ocr-min-score", defOCR.MinScore, "minimum OCR confidence threshold [0..1]")
	noA11y := fs.Bool("no-a11y", false, "disable Linux AT-SPI2 accessibility tree queries")
	enableA11y := fs.Bool("enable-a11y", false, "set org.a11y.Status.IsEnabled=true on startup so Chromium/Electron expose DOM accessibility trees")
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

	clip := input.NewXselClipboardForDisplay(*display)
	textInj := input.NewClipboardTextInjector(backend, clip)
	textInj.PreserveClipboard = *preserveClipboard

	var a11yProv a11y.Provider
	if !*noA11y {
		ap := a11y.NewATSPIProvider(a11y.DefaultConfig())
		defer ap.Close()
		if *enableA11y {
			if err := ap.SetEnabled(baseCtx, true); err != nil {
				logger.Warn("failed to enable org.a11y.Status.IsEnabled", "err", err)
			}
		}
		a11yProv = ap
	}

	var ocrClient ocr.Recognizer
	var ocrMode string
	switch {
	case *noOCR:
		ocrMode = "disabled"
	case strings.TrimSpace(*ocrURL) != "":
		oc, err := ocr.NewHTTPClient(ocr.ClientConfig{
			Endpoint: *ocrURL,
			MinScore: *ocrMinScore,
		})
		if err != nil {
			return err
		}
		ocrClient = oc
		ocrMode = "http"
	case ocr.EmbeddedSupported() && ocr.ModelsReady(*ocrModelDir):
		cfg := ocr.DefaultPPOCRConfig()
		cfg.ModelDir = *ocrModelDir
		cfg.UseCUDA = *ocrCUDA
		cfg.MinScore = *ocrMinScore
		eng, err := ocr.NewPPOCREngine(cfg)
		if err != nil {
			logger.Warn("failed to load embedded OCR engine; continuing without OCR", "dir", *ocrModelDir, "err", err)
			ocrMode = "error"
		} else {
			defer eng.Close()
			ocrClient = eng
			if eng.UsingCUDA() {
				ocrMode = "embedded-cuda"
			} else {
				ocrMode = "embedded-cpu"
			}
		}
	default:
		ocrMode = "not-initialized"
		if ocr.EmbeddedSupported() {
			logger.Info("embedded OCR models not found; run 'computer-use ocr-init' once to enable click_text/wait_for_text", "dir", *ocrModelDir)
		}
	}

	var uiDetector uidet.Detector
	if !*noUIDet && ort.Supported() && ocr.UIDetReady(*ocrModelDir) {
		uCfg := uidet.DefaultConfig()
		uCfg.ModelPath = filepath.Join(*ocrModelDir, ocr.ModelUIDetFile)
		uCfg.UseCUDA = *ocrCUDA
		det, err := uidet.NewONNXDetector(uCfg)
		if err != nil {
			logger.Warn("failed to load embedded OmniParser UI detector; falling back to pure-Go visual detector", "err", err)
		} else {
			defer det.Close()
			uiDetector = det
		}
	}

	effTakeover := *takeoverThresh
	if effTakeover == 0 {
		effTakeover = -1 // explicit disable
	}

	srv, err := mcpserver.New(mcpserver.Config{
		CoordScale:     action.CoordScale(*coordScale),
		MaxImageDim:    *maxDim,
		ImageFormat:    *imgFormat,
		JPEGQuality:    *jpegQuality,
		ImageMode:      *imageMode,
		GridOverlay:    *grid,
		AutoMarks:      *autoMarks,
		TakeoverThresh: effTakeover,
		AutoDenyHigh:   *autoDenyHigh,
		LogDir:         *logDir,
	}, mcpserver.Dependencies{
		Env:       conn,
		Backend:   backend,
		Text:      textInj,
		Clipboard: clip,
		OCR:       ocrClient,
		UIDet:     uiDetector,
		A11y:      a11yProv,
		Safety:    runtime.NewSafetyGate(safetyCfg, nil, nil),
		Waiter:    runtime.NewWaiter(runtime.DefaultWaitConfig()),
		Logger:    logger,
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
		"ocr_mode", ocrMode,
		"ui_det_enabled", uiDetector != nil,
		"a11y_enabled", a11yProv != nil,
		"hotkey", *hotkey,
	)

	return srv.MCP().Run(baseCtx, &mcp.StdioTransport{})
}

func cmdOCRInit(args []string) error {
	fs := flag.NewFlagSet("ocr-init", flag.ExitOnError)
	dir := fs.String("dir", envOr("CU_OCR_MODEL_DIR", ocr.DefaultModelDir()), "target directory for PP-OCRv4 and OmniParser ONNX models")
	force := fs.Bool("force", false, "re-download models even if already present")
	skipUI := fs.Bool("skip-ui", false, "skip downloading OmniParser icon_detect.onnx")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()

	fmt.Printf("Model directory: %s\n", *dir)
	if err := ocr.DownloadModelsWithOptions(ctx, *dir, *force, !*skipUI, os.Stdout); err != nil {
		return err
	}
	fmt.Println("Embedded ONNX models are ready. 'computer-use mcp' will auto-enable OCR and UI icon detection on next start.")
	return nil
}

func cmdUIProbe(args []string) error {
	fs := flag.NewFlagSet("ui-probe", flag.ExitOnError)
	dir := fs.String("dir", envOr("CU_OCR_MODEL_DIR", ocr.DefaultModelDir()), "ONNX model directory")
	useCUDA := fs.Bool("cuda", true, "try CUDA GPU acceleration first")
	conf := fs.Float64("conf", 0.25, "confidence threshold [0..1]")
	outPath := fs.String("out", "", "optional path to write PNG with numbered Set-of-Mark boxes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: computer-use ui-probe [flags] <image-path>")
	}
	imgPath := fs.Arg(0)

	if !ort.Supported() {
		return fmt.Errorf("this binary was built without CGO; rebuild with CGO_ENABLED=1 to use embedded ONNX models")
	}
	if !ocr.UIDetReady(*dir) {
		return fmt.Errorf("icon_detect.onnx not found in %q; run 'computer-use ocr-init' first", *dir)
	}

	f, err := os.Open(imgPath)
	if err != nil {
		return fmt.Errorf("open image: %w", err)
	}
	defer f.Close()
	src, _, err := image.Decode(f)
	if err != nil {
		return fmt.Errorf("decode image %q: %w", imgPath, err)
	}
	rgba := imageToRGBA(src)

	tLoad := time.Now()
	cfg := uidet.DefaultConfig()
	cfg.ModelPath = filepath.Join(*dir, ocr.ModelUIDetFile)
	cfg.UseCUDA = *useCUDA
	cfg.ConfThresh = float32(*conf)
	cfg.DisableCache = true
	det, err := uidet.NewONNXDetector(cfg)
	if err != nil {
		return err
	}
	defer det.Close()
	loadMs := time.Since(tLoad).Milliseconds()

	res, err := det.Detect(context.Background(), rgba)
	if err != nil {
		return err
	}

	backend := "CPU"
	if det.UsingCUDA() {
		backend = "CUDA"
	}
	fmt.Printf("Image   : %s (%dx%d)\n", imgPath, rgba.Bounds().Dx(), rgba.Bounds().Dy())
	fmt.Printf("Backend : %s (load=%dms, infer=%dms, detections=%d)\n", backend, loadMs, res.ElapsedMs, len(res.Detections))
	marks := make([]x11.OverlayMark, 0, len(res.Detections))
	for i, d := range res.Detections {
		fmt.Printf("[%02d] kind=%-7s score=%.3f box=(%d,%d %dx%d)\n",
			i+1, d.Kind, d.Score, d.Box.Min.X, d.Box.Min.Y, d.Box.Dx(), d.Box.Dy())
		marks = append(marks, x11.OverlayMark{ID: i + 1, Kind: d.Kind, Box: d.Box})
	}
	if *outPath != "" {
		annotated := x11.DrawMarks(rgba, marks)
		of, err := os.Create(*outPath)
		if err != nil {
			return err
		}
		err = png.Encode(of, annotated)
		_ = of.Close()
		if err != nil {
			return err
		}
		fmt.Printf("Marked  : %s\n", *outPath)
	}
	return nil
}

func cmdOCRProbe(args []string) error {
	fs := flag.NewFlagSet("ocr-probe", flag.ExitOnError)
	dir := fs.String("dir", envOr("CU_OCR_MODEL_DIR", ocr.DefaultModelDir()), "PP-OCRv4 model directory")
	useCUDA := fs.Bool("cuda", true, "try CUDA GPU acceleration first")
	minScore := fs.Float64("min-score", ocr.DefaultPPOCRConfig().MinScore, "minimum OCR confidence [0..1]")
	limitSide := fs.Int("limit-side", 1280, "max side length for detection resize")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: computer-use ocr-probe [flags] <image-path>")
	}
	imgPath := fs.Arg(0)

	if !ocr.EmbeddedSupported() {
		return fmt.Errorf("this binary was built without CGO; rebuild with CGO_ENABLED=1 to use embedded OCR")
	}
	if !ocr.ModelsReady(*dir) {
		return fmt.Errorf("OCR models not found in %q; run 'computer-use ocr-init' first", *dir)
	}

	f, err := os.Open(imgPath)
	if err != nil {
		return fmt.Errorf("open image: %w", err)
	}
	defer f.Close()

	src, _, err := image.Decode(f)
	if err != nil {
		return fmt.Errorf("decode image %q: %w", imgPath, err)
	}
	rgba := imageToRGBA(src)

	tLoad := time.Now()
	cfg := ocr.DefaultPPOCRConfig()
	cfg.ModelDir = *dir
	cfg.UseCUDA = *useCUDA
	cfg.MinScore = *minScore
	cfg.DetLimitSide = *limitSide
	cfg.DisableCache = true
	eng, err := ocr.NewPPOCREngine(cfg)
	if err != nil {
		return err
	}
	defer eng.Close()
	loadMs := time.Since(tLoad).Milliseconds()

	res, err := eng.Recognize(context.Background(), rgba)
	if err != nil {
		return err
	}

	backend := "CPU"
	if eng.UsingCUDA() {
		backend = "CUDA"
	}
	fmt.Printf("Image   : %s (%dx%d)\n", imgPath, rgba.Bounds().Dx(), rgba.Bounds().Dy())
	fmt.Printf("Backend : %s (load=%dms, infer=%dms, items=%d)\n", backend, loadMs, res.ElapsedMs, len(res.Items))
	for i, it := range res.Items {
		fmt.Printf("[%02d] score=%.3f box=(%d,%d %dx%d) text=%q\n",
			i+1, it.Score, it.Box.X, it.Box.Y, it.Box.Width, it.Box.Height, it.Text)
	}
	return nil
}

func imageToRGBA(src image.Image) *image.RGBA {
	if rgba, ok := src.(*image.RGBA); ok && rgba.Bounds().Min.X == 0 && rgba.Bounds().Min.Y == 0 {
		return rgba
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}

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
