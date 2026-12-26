package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/ctxutil"
	"computer-use/internal/input"
	"computer-use/internal/safety"
	"computer-use/internal/vision"
	"computer-use/internal/x11"
)

// DesktopEnv abstracts X11 capture, window inspection, and pointer queries for testability.
type DesktopEnv interface {
	PrimaryMonitor() x11.Monitor
	CapturePrimary() (*image.RGBA, error)
	ActiveWindow() (x11.WindowInfo, error)
	CursorPos() (int, int, error)
}

// StopReason describes why Runner.Run terminated.
type StopReason string

const (
	StopDone          StopReason = "done"
	StopModelFail     StopReason = "model_fail"
	StopMaxSteps      StopReason = "max_steps"
	StopLoopDetected  StopReason = "loop_detected"
	StopEmergencyStop StopReason = "emergency_stop"
	StopCancelled     StopReason = "cancelled"
	StopError         StopReason = "error"
)

// RunnerConfig tunes the agent loop, image encoding, history window, and audit logging.
type RunnerConfig struct {
	MaxSteps      int    // Default 30
	HistoryWindow int    // Default 10
	MaxImageDim   int    // Default 1280
	ImageFormat   string // Default "jpeg"
	JPEGQuality   int    // Default 85
	LogDir        string // Optional session directory for session.jsonl and frames
	SaveFrames    bool   // Save encoded JPEG frames per step when LogDir is set
}

// DefaultRunnerConfig returns production defaults aligned with DESIGN.md.
func DefaultRunnerConfig() RunnerConfig {
	return RunnerConfig{
		MaxSteps:      30,
		HistoryWindow: 10,
		MaxImageDim:   1280,
		ImageFormat:   "jpeg",
		JPEGQuality:   85,
		SaveFrames:    true,
	}
}

// RunReport summarizes a completed Runner.Run session.
type RunReport struct {
	Task        string       `json:"task"`
	StopReason  StopReason   `json:"stop_reason"`
	Message     string       `json:"message,omitempty"`
	Steps       int          `json:"steps"`
	TotalUsage  vision.Usage `json:"total_usage"`
	ElapsedMs   int64        `json:"elapsed_ms"`
	SessionPath string       `json:"session_path,omitempty"`
}

// StepLog is written as one JSON line per step to session.jsonl.
type StepLog struct {
	Timestamp     string             `json:"timestamp"`
	Step          int                `json:"step"`
	Window        x11.WindowInfo     `json:"window"`
	Action        action.Action      `json:"action"`
	Verdict       safety.GateVerdict `json:"verdict"`
	Outcome       string             `json:"outcome"`
	PrePostRatio  float64            `json:"pre_post_ratio,omitempty"`
	WindowChanged bool               `json:"window_changed,omitempty"`
	VLMUsage      vision.Usage       `json:"vlm_usage,omitempty"`
	VLMLatencyMs  int64              `json:"vlm_latency_ms,omitempty"`
	WaitElapsedMs int64              `json:"wait_elapsed_ms,omitempty"`
	Note          string             `json:"note,omitempty"`
	FrameFile     string             `json:"frame_file,omitempty"`
}

// Runner orchestrates the capture -> VLM -> safety -> execute -> verify loop.
type Runner struct {
	Cfg     RunnerConfig
	Env     DesktopEnv
	Backend input.InputBackend
	Text    input.TextInjector
	Vision  vision.Client
	Safety  *safety.SafetyGate
	Waiter  *Waiter
	Logger  *slog.Logger
}

// Run executes task until done, failed, loop-detected, max-steps, or cancelled/emergency-stopped.
func (r *Runner) Run(ctx context.Context, task string) (RunReport, error) {
	start := time.Now()
	cfg := r.normalizedConfig()
	log := r.Logger
	if log == nil {
		log = slog.Default()
	}

	report := RunReport{Task: task}

	var logFile *os.File
	if cfg.LogDir != "" {
		if err := os.MkdirAll(cfg.LogDir, 0o700); err != nil {
			return report, fmt.Errorf("create log dir %q: %w", cfg.LogDir, err)
		}
		jsonlPath := filepath.Join(cfg.LogDir, "session.jsonl")
		f, err := os.OpenFile(jsonlPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return report, fmt.Errorf("open session log: %w", err)
		}
		defer f.Close()
		logFile = f
		report.SessionPath = jsonlPath
	}

	writeStepLog := func(entry StepLog) {
		if logFile == nil {
			return
		}
		b, err := json.Marshal(entry)
		if err != nil {
			log.Warn("marshal step log failed", "err", err)
			return
		}
		if _, err := logFile.Write(append(b, '\n')); err != nil {
			log.Warn("write step log failed", "err", err)
		}
	}

	mon := r.Env.PrimaryMonitor()
	var history []vision.StepHistory
	consecutiveUnchanged := 0
	consecutiveBlocked := 0
	lastUnchangedSig := ""
	sameUnchangedCount := 0
	nextHint := ""
	stepExec := &StepExecutor{Env: r.Env, Backend: r.Backend, Text: r.Text, Waiter: r.Waiter}

	for step := 1; step <= cfg.MaxSteps; step++ {
		if err := ctx.Err(); err != nil {
			cause := ctxCauseOrErr(ctx, err)
			report.StopReason = classifyCancel(ctx, cause)
			report.Message = cause.Error()
			report.ElapsedMs = time.Since(start).Milliseconds()
			return report, cause
		}

		// Pre-step fail-safe corner check.
		cx, cy, err := r.Env.CursorPos()
		if err != nil {
			report.StopReason = StopError
			report.Message = err.Error()
			report.ElapsedMs = time.Since(start).Milliseconds()
			return report, err
		}
		if err := r.Safety.CheckFailSafe(cx, cy, mon); err != nil {
			report.StopReason = StopEmergencyStop
			report.Message = err.Error()
			report.ElapsedMs = time.Since(start).Milliseconds()
			return report, err
		}

		// Capture pre-action state.
		preFrame, err := r.Env.CapturePrimary()
		if err != nil {
			report.StopReason = StopError
			report.Message = fmt.Sprintf("capture failed: %v", err)
			report.ElapsedMs = time.Since(start).Milliseconds()
			return report, err
		}
		preWin, err := r.Env.ActiveWindow()
		if err != nil {
			log.Warn("active window query failed", "step", step, "err", err)
		}

		imgBytes, imgW, imgH, err := x11.EncodeImage(preFrame, cfg.ImageFormat, cfg.MaxImageDim, cfg.JPEGQuality)
		if err != nil {
			report.StopReason = StopError
			report.Message = fmt.Sprintf("encode frame: %v", err)
			report.ElapsedMs = time.Since(start).Milliseconds()
			return report, err
		}

		var frameFile string
		if cfg.LogDir != "" && cfg.SaveFrames {
			ext := "jpg"
			if cfg.ImageFormat == "png" {
				ext = "png"
			}
			frameFile = fmt.Sprintf("step_%03d_pre.%s", step, ext)
			if werr := os.WriteFile(filepath.Join(cfg.LogDir, frameFile), imgBytes, 0o600); werr != nil {
				log.Warn("write frame file failed", "path", frameFile, "err", werr)
				frameFile = ""
			}
		}

		windowHistory := history
		if len(windowHistory) > cfg.HistoryWindow {
			windowHistory = windowHistory[len(windowHistory)-cfg.HistoryWindow:]
		}

		decResp, err := r.Vision.NextAction(ctx, vision.DecisionRequest{
			Task:        task,
			Step:        step,
			MaxSteps:    cfg.MaxSteps,
			History:     windowHistory,
			Hint:        nextHint,
			Window:      preWin,
			Monitor:     mon,
			ImageBytes:  imgBytes,
			ImageFormat: cfg.ImageFormat,
			ImageWidth:  imgW,
			ImageHeight: imgH,
		})
		// Accumulate usage before the error check: a JSON-repair call that fails still
		// consumed the first model request.
		report.TotalUsage.PromptTokens += decResp.Usage.PromptTokens
		report.TotalUsage.CompletionTokens += decResp.Usage.CompletionTokens
		report.TotalUsage.TotalTokens += decResp.Usage.TotalTokens
		if err != nil {
			cause := ctxCauseOrErr(ctx, err)
			report.StopReason = classifyCancel(ctx, cause)
			if report.StopReason == StopError {
				report.Message = fmt.Sprintf("vlm error: %v", cause)
			} else {
				report.Message = cause.Error()
			}
			report.ElapsedMs = time.Since(start).Milliseconds()
			return report, cause
		}
		nextHint = ""

		report.Steps = step

		act := decResp.Action
		entry := StepLog{
			Timestamp:    time.Now().UTC().Format(time.RFC3339Nano),
			Step:         step,
			Window:       preWin,
			Action:       act.Redacted(),
			VLMUsage:     decResp.Usage,
			VLMLatencyMs: decResp.LatencyMs,
			FrameFile:    frameFile,
		}

		log.Info("step decision",
			"step", step,
			"action", act.Redacted().Signature(),
			"thought", act.Thought,
			"window", preWin.WMClass,
		)

		// Terminal actions.
		if act.Type == action.ActDone {
			entry.Verdict = safety.VerdictAllow
			entry.Outcome = "done"
			writeStepLog(entry)
			report.StopReason = StopDone
			report.Message = act.Reason
			report.ElapsedMs = time.Since(start).Milliseconds()
			return report, nil
		}
		if act.Type == action.ActFail {
			entry.Verdict = safety.VerdictAllow
			entry.Outcome = "fail"
			writeStepLog(entry)
			report.StopReason = StopModelFail
			report.Message = act.Reason
			report.ElapsedMs = time.Since(start).Milliseconds()
			return report, nil
		}

		// Safety gate evaluation.
		gate := r.Safety.Evaluate(act)
		entry.Verdict = gate.Verdict
		if gate.Verdict == safety.VerdictConfirm {
			approved, cerr := r.Safety.ConfirmInTerminal(ctx, act, gate.Reason)
			if cerr != nil {
				cause := ctxCauseOrErr(ctx, cerr)
				report.StopReason = classifyCancel(ctx, cause)
				report.Message = cause.Error()
				report.ElapsedMs = time.Since(start).Milliseconds()
				return report, cause
			}
			if !approved {
				gate.Verdict = safety.VerdictBlock
				gate.Reason = "denied by operator: " + gate.Reason
				entry.Verdict = safety.VerdictBlock
			}
		}

		if gate.Verdict == safety.VerdictBlock {
			consecutiveBlocked++
			entry.Outcome = "blocked"
			entry.Note = gate.Reason
			writeStepLog(entry)
			history = append(history, vision.StepHistory{
				Step:    step,
				Thought: act.Thought,
				Action:  act,
				Outcome: "blocked",
				Note:    gate.Reason,
			})
			if consecutiveBlocked >= 3 {
				report.StopReason = StopLoopDetected
				report.Message = fmt.Sprintf("aborted after %d consecutive blocked actions (last: %s)", consecutiveBlocked, gate.Reason)
				report.ElapsedMs = time.Since(start).Milliseconds()
				return report, nil
			}
			nextHint = fmt.Sprintf("Previous action was blocked by safety policy (%s). Choose a safe alternative.", gate.Reason)
			continue
		}
		consecutiveBlocked = 0

		// Execute the approved action and run the shared post-action verification.
		stepRes, err := stepExec.ExecuteStep(ctx, act, mon, preWin, preFrame, true)
		if err != nil {
			cause := ctxCauseOrErr(ctx, err)
			entry.Outcome = "error"
			entry.Note = cause.Error()
			writeStepLog(entry)
			report.StopReason = classifyCancel(ctx, cause)
			report.Message = cause.Error()
			report.ElapsedMs = time.Since(start).Milliseconds()
			return report, cause
		}

		if stepRes.WaitedAction {
			entry.Outcome = "waited"
			writeStepLog(entry)
			history = append(history, vision.StepHistory{
				Step:    step,
				Thought: act.Thought,
				Action:  act,
				Outcome: "waited",
			})
			continue
		}

		waitRes := stepRes.Wait
		entry.Outcome = string(waitRes.Outcome)
		entry.PrePostRatio = waitRes.PrePostRatio
		entry.WindowChanged = waitRes.WindowChanged
		entry.WaitElapsedMs = waitRes.ElapsedMs
		writeStepLog(entry)

		history = append(history, vision.StepHistory{
			Step:    step,
			Thought: act.Thought,
			Action:  act,
			Outcome: string(waitRes.Outcome),
		})

		log.Info("step verified",
			"step", step,
			"outcome", waitRes.Outcome,
			"diff_ratio", fmt.Sprintf("%.4f", waitRes.PrePostRatio),
			"window_changed", waitRes.WindowChanged,
			"wait_ms", waitRes.ElapsedMs,
		)

		// Loop detection state machine:
		// Repeated scrolls that produce "changed" reset counters and are NOT treated as loops.
		if waitRes.Outcome == OutcomeUnchanged {
			consecutiveUnchanged++
			sig := act.Signature()
			if sig == lastUnchangedSig {
				sameUnchangedCount++
			} else {
				lastUnchangedSig = sig
				sameUnchangedCount = 1
			}

			if consecutiveUnchanged >= 3 || sameUnchangedCount >= 3 {
				report.StopReason = StopLoopDetected
				report.Message = fmt.Sprintf("aborted after %d consecutive unchanged steps (last action: %s)", consecutiveUnchanged, sig)
				report.ElapsedMs = time.Since(start).Milliseconds()
				return report, nil
			}
			if consecutiveUnchanged == 2 {
				nextHint = "Your last 2 actions produced no visible UI change. Re-examine the screenshot and adjust target coordinates or try a different strategy."
			}
		} else {
			consecutiveUnchanged = 0
			lastUnchangedSig = ""
			sameUnchangedCount = 0
		}
	}

	report.StopReason = StopMaxSteps
	report.Message = fmt.Sprintf("reached max_steps limit (%d)", cfg.MaxSteps)
	report.ElapsedMs = time.Since(start).Milliseconds()
	return report, nil
}

// ExecuteAction dispatches a validated Action to the input backend or text injector.
func ExecuteAction(
	ctx context.Context,
	backend input.InputBackend,
	textInj input.TextInjector,
	act action.Action,
	mon x11.Monitor,
	win x11.WindowInfo,
) error {
	switch act.Type {
	case action.ActClick:
		px, py := action.NormToScreen(*act.X, *act.Y, mon.X, mon.Y, mon.Width, mon.Height)
		return backend.Click(ctx, px, py, input.ButtonLeft, 1)

	case action.ActDoubleClick:
		px, py := action.NormToScreen(*act.X, *act.Y, mon.X, mon.Y, mon.Width, mon.Height)
		return backend.Click(ctx, px, py, input.ButtonLeft, 2)

	case action.ActRightClick:
		px, py := action.NormToScreen(*act.X, *act.Y, mon.X, mon.Y, mon.Width, mon.Height)
		return backend.Click(ctx, px, py, input.ButtonRight, 1)

	case action.ActMove:
		px, py := action.NormToScreen(*act.X, *act.Y, mon.X, mon.Y, mon.Width, mon.Height)
		return backend.MoveTo(ctx, px, py, motionDuration(act.DurationMs, action.DefaultMoveMs))

	case action.ActDrag:
		path := make([]input.Point, 0, len(act.Points)+2)
		x1, y1 := action.NormToScreen(*act.X, *act.Y, mon.X, mon.Y, mon.Width, mon.Height)
		path = append(path, input.Point{X: x1, Y: y1})
		for _, p := range act.Points {
			px, py := action.NormToScreen(p.X, p.Y, mon.X, mon.Y, mon.Width, mon.Height)
			path = append(path, input.Point{X: px, Y: py})
		}
		x2, y2 := action.NormToScreen(*act.EndX, *act.EndY, mon.X, mon.Y, mon.Width, mon.Height)
		path = append(path, input.Point{X: x2, Y: y2})
		path = buildMotionPath(path, act.Curve, mon)
		return backend.DragPath(ctx, path, mouseButton(act.Button), motionDuration(act.DurationMs, action.DefaultDragMs))

	case action.ActStroke:
		path := make([]input.Point, 0, len(act.Points))
		for _, p := range act.Points {
			px, py := action.NormToScreen(p.X, p.Y, mon.X, mon.Y, mon.Width, mon.Height)
			path = append(path, input.Point{X: px, Y: py})
		}
		path = buildMotionPath(path, act.Curve, mon)
		return backend.DragPath(ctx, path, mouseButton(act.Button), motionDuration(act.DurationMs, action.DefaultStrokeMs))

	case action.ActScroll:
		px, py := action.NormToScreen(*act.X, *act.Y, mon.X, mon.Y, mon.Width, mon.Height)
		dx, dy := 0, 0
		if act.DX != nil {
			dx = *act.DX
		}
		if act.DY != nil {
			dy = *act.DY
		}
		return backend.Scroll(ctx, px, py, dy, dx)

	case action.ActKey:
		return backend.Key(ctx, *act.Key)

	case action.ActType:
		if act.InputMode == "keys" {
			return input.TypeTextKeys(ctx, backend, *act.Text)
		}
		return textInj.TypeText(ctx, *act.Text, win.WMClass)

	case action.ActWait:
		return ctxutil.Sleep(ctx, time.Duration(*act.DurationMs)*time.Millisecond)

	default:
		return fmt.Errorf("cannot execute action type %q", act.Type)
	}
}

func motionDuration(ms *int, def int) time.Duration {
	d := def
	if ms != nil {
		d = *ms
	}
	if d < 0 {
		d = 0
	}
	return time.Duration(d) * time.Millisecond
}

func mouseButton(name string) input.MouseButton {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "middle":
		return input.ButtonMiddle
	case "right":
		return input.ButtonRight
	default:
		return input.ButtonLeft
	}
}

func buildMotionPath(points []input.Point, curve string, mon x11.Monitor) []input.Point {
	if strings.EqualFold(strings.TrimSpace(curve), "smooth") && len(points) >= 3 {
		points = input.SmoothPath(points, 12)
	}
	if mon.Width > 0 && mon.Height > 0 {
		for i := range points {
			if points[i].X < mon.X {
				points[i].X = mon.X
			} else if maxX := mon.X + mon.Width - 1; points[i].X > maxX {
				points[i].X = maxX
			}
			if points[i].Y < mon.Y {
				points[i].Y = mon.Y
			} else if maxY := mon.Y + mon.Height - 1; points[i].Y > maxY {
				points[i].Y = maxY
			}
		}
	}
	return points
}

func (r *Runner) normalizedConfig() RunnerConfig {
	cfg := r.Cfg
	def := DefaultRunnerConfig()
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = def.MaxSteps
	}
	if cfg.HistoryWindow <= 0 {
		cfg.HistoryWindow = def.HistoryWindow
	}
	if cfg.MaxImageDim <= 0 {
		cfg.MaxImageDim = def.MaxImageDim
	}
	if cfg.ImageFormat == "" {
		cfg.ImageFormat = def.ImageFormat
	}
	if cfg.JPEGQuality <= 0 {
		cfg.JPEGQuality = def.JPEGQuality
	}
	return cfg
}

func ctxCauseOrErr(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil && errors.Is(cause, safety.ErrEmergencyStop) {
		return cause
	}
	return err
}

func classifyCancel(ctx context.Context, err error) StopReason {
	if errors.Is(err, safety.ErrEmergencyStop) || errors.Is(context.Cause(ctx), safety.ErrEmergencyStop) {
		return StopEmergencyStop
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return StopCancelled
	}
	return StopError
}
