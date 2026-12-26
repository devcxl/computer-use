package mcpserver

import (
	"computer-use/internal/safety"
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/agent"
	"computer-use/internal/x11"
)

// stepFailure is the user-facing failure detail produced by a safety gate or
// semantic locate attempt inside runStep.
type stepFailure struct {
	Status string
	Reason string
	Hint   string
}

// stepRequest is the input for one single-step execution shared by
// desktop_action and each step of desktop_sequence.
type stepRequest struct {
	act               action.Action
	markID            *int
	confirmDangerZone bool
	frame             *image.RGBA
	win               x11.WindowInfo
	mon               x11.Monitor
	encW, encH        int
	cursor            *image.Point // expected pointer for wait_for_change takeover checks
	waitAfter         bool         // run Waiter after execute; desktop_action=true, sequence=false
}

// stepResult is the outcome of one step. Status is statusOK when the step was
// accepted/executed; on success, Outcome/WaitSettled/etc describe how it settled.
type stepResult struct {
	Status        string
	Outcome       string
	Reason        string
	Hint          string
	OCR           *ocrLocateInfo
	Nearby        []uiTarget
	ExecAction    action.Action
	PostFrame     *image.RGBA
	PostWin       x11.WindowInfo
	PrePostRatio  float64
	WindowChanged bool
	WaitMs        int64
	WaitSettled   bool
	WaitOutcome   agent.WaitOutcome
	Halted        bool
}

func (r stepResult) failed() bool {
	return r.Status != statusOK && r.Status != statusHalted
}

// gateStepAction evaluates an action against the safety policy and translates a
// block/confirm verdict into a stepFailure. It is shared by the standalone gate
// check in desktop_action and the per-step gate inside runStep.
func (s *Server) gateVerdict(gate safety.GateDecision, confirmDangerZone bool) *stepFailure {
	switch gate.Verdict {
	case safety.VerdictBlock:
		return &stepFailure{
			Status: statusBlocked,
			Reason: gate.Reason,
			Hint:   "This action is permanently blocked by safety policy. Do not retry it; choose a safe alternative or inform the user.",
		}
	case safety.VerdictConfirm:
		if s.cfg.AutoDenyHigh {
			return &stepFailure{
				Status: statusBlocked,
				Reason: "danger-zone action auto-denied by server policy: " + gate.Reason,
				Hint:   "Danger-zone actions are disabled in this session. Choose an alternative outside the danger zone or inform the user.",
			}
		}
		if !confirmDangerZone {
			return &stepFailure{
				Status: statusNeedsConfirmation,
				Reason: gate.Reason,
				Hint:   "Ask the human user for explicit confirmation before retrying this action with confirm_danger_zone=true.",
			}
		}
	}
	return nil
}

func (s *Server) gateStepAction(act action.Action, confirmDangerZone bool) *stepFailure {
	return s.gateVerdict(s.deps.Safety.Evaluate(act), confirmDangerZone)
}

// gateLabel applies the destructive-keyword policy to a resolved target label.
func (s *Server) gateLabel(label string, confirmDangerZone bool) *stepFailure {
	if strings.TrimSpace(label) == "" {
		return nil
	}
	return s.gateVerdict(s.deps.Safety.EvaluateLabel(label), confirmDangerZone)
}

// stepHalted reports whether the emergency-stop latch or the stop cause fired.
func (s *Server) stepHalted(ctx context.Context) (bool, string) {
	if halted, reason := s.IsHalted(); halted {
		return true, reason
	}
	if errors.Is(context.Cause(ctx), safety.ErrEmergencyStop) {
		return true, context.Cause(ctx).Error()
	}
	return false, ""
}

func haltedStep(stage, reason string) stepResult {
	return stepResult{
		Status: statusHalted,
		Reason: fmt.Sprintf("EMERGENCY STOP TRIGGERED during %s (%s). Stop all actions and report to the user.", stage, reason),
		Halted: true,
	}
}

// runStep executes one normalized action: stale-mark check, safety gate,
// semantic locate + resolved-target gate, execution, and optional post-action
// stabilization wait. It never builds transport payloads.
func (s *Server) runStep(ctx context.Context, req stepRequest) (stepResult, error) {
	res := stepResult{
		Status:     statusOK,
		ExecAction: req.act,
		PostFrame:  req.frame,
		PostWin:    req.win,
	}

	// Local pixel fingerprint stale check for mark_id clicks.
	markLabel := ""
	if req.markID != nil {
		if cm, ok := s.targets.Get(*req.markID); ok {
			markLabel = cm.entry.Text
			if stale, staleReason := isTargetStale(req.frame, req.win, cm); stale {
				px, py := action.NormToScreen(cm.nx, cm.ny, req.mon.X, req.mon.Y, req.mon.Width, req.mon.Height)
				res.Status = statusStaleTarget
				res.Reason = staleReason
				res.Hint = "Target area changed since mark_id was captured. Inspect nearby_targets or the fresh screenshot before clicking."
				res.Nearby = s.detectNearbyTargets(ctx, req.frame, px-req.mon.X, py-req.mon.Y, req.mon, req.win, req.encW, req.encH)
				return res, nil
			}
		}
	}

	if fail := s.gateStepAction(req.act, req.confirmDangerZone); fail != nil {
		res.Status, res.Reason, res.Hint = fail.Status, fail.Reason, fail.Hint
		return res, nil
	}
	if fail := s.gateLabel(markLabel, req.confirmDangerZone); fail != nil {
		res.Status, res.Reason, res.Hint = fail.Status, fail.Reason, fail.Hint
		return res, nil
	}

	// Wait-only actions do not execute input; they poll the current state.
	switch req.act.Type {
	case action.ActWaitForChange:
		changed, takeoverReason, lastFrame, lastWin, elapsedMs, err := s.executeWaitForChange(ctx, req.frame, req.act, req.mon, req.win, req.cursor)
		if err != nil {
			if halted, reason := s.stepHalted(ctx); halted {
				return haltedStep("wait_for_change", reason), nil
			}
			return res, fmt.Errorf("wait_for_change: %w", err)
		}
		res.PostFrame, res.PostWin, res.WaitMs = lastFrame, lastWin, elapsedMs
		switch {
		case takeoverReason != "":
			res.Status = statusUserTakeover
			res.Outcome = outcomeTakeover
			res.Reason = takeoverReason
			res.Hint = "The human user moved the pointer. Pause automation and re-observe before continuing."
		case changed:
			res.Outcome = outcomeChanged
		default:
			res.Outcome = outcomeTimeout
			res.Hint = "No visible screen or window change occurred before timeout."
		}
		return res, nil

	case action.ActWaitForText:
		matched, ocrInfo, takeoverReason, lastFrame, lastWin, elapsedMs, err := s.executeWaitForText(ctx, req.frame, req.act, req.mon, req.win, req.cursor, req.encW, req.encH)
		if err != nil {
			if halted, reason := s.stepHalted(ctx); halted {
				return haltedStep("wait_for_text", reason), nil
			}
			return res, fmt.Errorf("wait_for_text: %w", err)
		}
		res.OCR = ocrInfo
		res.PostFrame, res.PostWin, res.WaitMs = lastFrame, lastWin, elapsedMs
		switch {
		case takeoverReason != "":
			res.Status = statusUserTakeover
			res.Outcome = outcomeTakeover
			res.Reason = takeoverReason
			res.Hint = "The human user moved the pointer. Pause automation and re-observe before continuing."
		case matched:
			res.Outcome = outcomeMatched
		default:
			res.Status = statusNotFound
			res.Outcome = outcomeTimeout
			res.Reason = fmt.Sprintf("timed out waiting for text %q after %d ms", *req.act.Text, elapsedMs)
			res.Hint = "Target text did not appear before timeout. Inspect the screenshot to verify current UI state."
		}
		return res, nil
	}

	// Semantic actions resolve to concrete click coordinates before execution.
	execAct := req.act
	resolvedLabel := ""
	if req.act.Type == action.ActClickText || req.act.Type == action.ActClickNear {
		loc, err := s.resolveSemanticAction(ctx, req.act, req.frame, req.mon, req.win, req.encW, req.encH)
		if err != nil {
			if halted, reason := s.stepHalted(ctx); halted {
				return haltedStep("locate", reason), nil
			}
			return res, fmt.Errorf("%s locate: %w", req.act.Type, err)
		}
		res.OCR = loc.Info
		if !loc.ok() {
			res.Status = loc.Failure.Status
			res.Reason = loc.Failure.Reason
			res.Hint = loc.Failure.Hint
			res.Nearby = loc.Nearby
			return res, nil
		}
		execAct = loc.Action
		res.ExecAction = execAct
		resolvedLabel = loc.TargetLabel
	}

	// Always gate the resolved coordinates before executing.
	if fail := s.gateStepAction(execAct, req.confirmDangerZone); fail != nil {
		res.Status, res.Reason, res.Hint = fail.Status, fail.Reason, fail.Hint
		return res, nil
	}
	// Gate the actual matched/candidate label, not just the caller's query/anchor.
	if fail := s.gateLabel(resolvedLabel, req.confirmDangerZone); fail != nil {
		res.Status, res.Reason, res.Hint = fail.Status, fail.Reason, fail.Hint
		return res, nil
	}

	// Optional keyboard focus guard: refuse to send key/type input when the
	// active window differs from the caller's required window_id.
	if (execAct.Type == action.ActKey || execAct.Type == action.ActType) && execAct.WindowID != nil && *execAct.WindowID != 0 {
		active, _ := s.deps.Env.ActiveWindow()
		if active.ID != *execAct.WindowID {
			res.Status = statusFocusMismatch
			res.Reason = fmt.Sprintf("focus mismatch: active window is 0x%x (%q, %s), expected 0x%x", active.ID, active.Title, active.WMClass, *execAct.WindowID)
			res.Hint = "Call desktop_windows and activate the intended window first, or update window_id; keyboard input was not sent."
			return res, nil
		}
	}

	stepExec := &agent.StepExecutor{
		Env:     s.deps.Env,
		Backend: s.deps.Backend,
		Text:    s.deps.Text,
		Waiter:  s.deps.Waiter,
		Execute: s.executeAction,
	}
	stepRes, err := stepExec.ExecuteStep(ctx, execAct, req.mon, req.win, req.frame, req.waitAfter)
	if err != nil {
		if halted, reason := s.stepHalted(ctx); halted {
			return haltedStep("execution", reason), nil
		}
		return res, err
	}

	if !req.waitAfter {
		return res, nil
	}

	if stepRes.WaitedAction {
		res.Outcome = outcomeWaited
		res.PostFrame, _ = s.deps.Env.CapturePrimary()
		res.PostWin, _ = s.deps.Env.ActiveWindow()
		return res, nil
	}

	waitRes := stepRes.Wait
	res.PostFrame = waitRes.PostFrame
	res.PostWin = waitRes.PostWindow
	res.Outcome = string(waitRes.Outcome)
	res.PrePostRatio = waitRes.PrePostRatio
	res.WindowChanged = waitRes.WindowChanged
	res.WaitMs = waitRes.ElapsedMs
	res.WaitSettled = true
	res.WaitOutcome = waitRes.Outcome
	return res, nil
}

// execContext bundles the per-request cancellable context, timeout timer, and
// emergency-stop latch registration shared by both MCP handlers.
type execContext struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	timer  *time.Timer
}

// beginExecContext creates a cancellable execution context and registers its
// cancel func on the server so a future emergency stop cancels it immediately.
func (s *Server) beginExecContext(parent context.Context, timeout time.Duration) (ec *execContext, halted bool, reason string) {
	actCtx, actCancel := context.WithCancelCause(parent)
	timer := time.AfterFunc(timeout, func() {
		actCancel(context.DeadlineExceeded)
	})

	if halted, reason := s.halt.Attach(actCancel); halted {
		timer.Stop()
		actCancel(nil)
		return nil, true, reason
	}
	return &execContext{ctx: actCtx, cancel: actCancel, timer: timer}, false, ""
}

// endExecContext releases the timer and emergency-stop registration.
func (s *Server) endExecContext(ec *execContext) {
	if ec == nil {
		return
	}
	ec.timer.Stop()
	s.halt.ClearCancel()
	ec.cancel(nil)
}
