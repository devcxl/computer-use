package main

import (
	"computer-use/internal/a11y"
	"computer-use/internal/action"
	"computer-use/internal/agent"
	"computer-use/internal/input"
	"computer-use/internal/mcpserver"
	"computer-use/internal/ocr"
	"computer-use/internal/ort"
	"computer-use/internal/safety"
	"computer-use/internal/uidet"
	"computer-use/internal/x11"
	"context"
	"flag"
	"fmt"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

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
	hotkey := fs.String("hotkey", envHotkey("CU_HOTKEY", "super+f12"), "emergency stop hotkey (empty to disable)")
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
		Safety:    safety.NewSafetyGate(safetyCfg, nil, nil),
		Waiter:    agent.NewWaiter(agent.DefaultWaitConfig()),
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
	}, func(err error) {
		logger.Warn("emergency stop monitor error", "err", err)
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
