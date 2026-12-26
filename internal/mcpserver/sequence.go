package mcpserver

import (
	"context"
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"computer-use/internal/action"
	"computer-use/internal/agent"
	"computer-use/internal/x11"
)

func (s *Server) handleSequence(ctx context.Context, _ *mcp.CallToolRequest, in SequenceInput) (*mcp.CallToolResult, any, error) {
	start := time.Now()
	if err := s.acquireExec(ctx); err != nil {
		return nil, nil, err
	}
	defer s.releaseExec()

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if len(in.Steps) == 0 {
		return nil, nil, fmt.Errorf("desktop_sequence requires at least 1 step")
	}
	if len(in.Steps) > 20 {
		return nil, nil, fmt.Errorf("desktop_sequence supports at most 20 steps, got %d", len(in.Steps))
	}

	if halted, reason := s.IsHalted(); halted {
		msg := fmt.Sprintf("EMERGENCY STOP ACTIVE (%s). Desktop control is permanently locked for this session; stop all actions and report to the user.", reason)
		payload := sequencePayload{
			Status:      statusHalted,
			Reason:      msg,
			CoordScale:  string(s.cfg.CoordScale),
			TotalSteps:  len(in.Steps),
			StepResults: []sequenceStepResult{},
		}
		s.writeAudit("desktop_sequence", in, payload, start)
		return buildToolResult(payload, nil, true), nil, nil
	}

	defaultStepDelay := 60 * time.Millisecond
	if in.StepDelayMs != nil {
		if *in.StepDelayMs < 0 || *in.StepDelayMs > 2000 {
			return nil, nil, fmt.Errorf("step_delay_ms must be in [0, 2000], got %d", *in.StepDelayMs)
		}
		defaultStepDelay = time.Duration(*in.StepDelayMs) * time.Millisecond
	}
	shotOpts, err := s.resolveScreenshotOptions(in.ScreenshotOptions)
	if err != nil {
		return nil, nil, err
	}

	mon := s.deps.Env.PrimaryMonitor()
	encW, encH := x11.ScaledSize(mon.Width, mon.Height, s.cfg.MaxImageDim)

	// Pre-validate and normalize every step before executing anything.
	normalized := make([]action.Action, len(in.Steps))
	for i, st := range in.Steps {
		if st.DelayMs != nil && (*st.DelayMs < 0 || *st.DelayMs > 5000) {
			return nil, nil, fmt.Errorf("step %d delay_ms must be in [0, 5000], got %d", i, *st.DelayMs)
		}
		act, err := s.buildNormalizedAction(st.toAction(), st.MarkID, encW, encH)
		if err != nil {
			return nil, nil, fmt.Errorf("step %d invalid: %w", i, err)
		}
		normalized[i] = act
	}

	// Capture initial cursor, window, and preFrame concurrently.
	var (
		cx, cy    int
		cursorErr error
		preWin    x11.WindowInfo
		preFrame  *image.RGBA
		capErr    error
		wg        sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		cx, cy, cursorErr = s.deps.Env.CursorPos()
	}()
	go func() {
		defer wg.Done()
		preWin, _ = s.deps.Env.ActiveWindow()
	}()
	go func() {
		defer wg.Done()
		preFrame, capErr = s.deps.Env.CapturePrimary()
	}()
	wg.Wait()

	if cursorErr != nil {
		return nil, nil, fmt.Errorf("query cursor: %w", cursorErr)
	}
	if capErr != nil {
		return nil, nil, fmt.Errorf("capture pre-sequence frame: %w", capErr)
	}
	if err := s.deps.Safety.CheckFailSafe(cx, cy, mon); err != nil {
		s.TriggerEmergencyStop(err.Error())
		payload := sequencePayload{
			Status:      statusHalted,
			Reason:      fmt.Sprintf("EMERGENCY STOP ACTIVE (%v). Stop all actions and report to the user.", err),
			CoordScale:  string(s.cfg.CoordScale),
			TotalSteps:  len(in.Steps),
			Cursor:      s.formatCursor(cx, cy, mon, encW, encH),
			StepResults: []sequenceStepResult{},
		}
		s.writeAudit("desktop_sequence", in, payload, start)
		return buildToolResult(payload, nil, true), nil, nil
	}

	seqTimeout := estimateSequenceBudget(normalized, in.Steps, defaultStepDelay, s.cfg.ActionTimeout)
	if seqTimeout > maxSequenceBudget {
		return nil, nil, fmt.Errorf("desktop_sequence estimated duration %s exceeds the %s limit; split it into smaller sequences",
			seqTimeout.Round(time.Second), maxSequenceBudget)
	}
	ec, halted, reason := s.beginExecContext(ctx, seqTimeout)
	if halted {
		payload := sequencePayload{
			Status:      statusHalted,
			Reason:      fmt.Sprintf("EMERGENCY STOP ACTIVE (%s). Stop all actions and report to the user.", reason),
			CoordScale:  string(s.cfg.CoordScale),
			TotalSteps:  len(in.Steps),
			StepResults: []sequenceStepResult{},
		}
		s.writeAudit("desktop_sequence", in, payload, start)
		return buildToolResult(payload, nil, true), nil, nil
	}
	actCtx := ec.ctx
	defer s.endExecContext(ec)

	results := make([]sequenceStepResult, 0, len(normalized))
	payload := sequencePayload{
		Status:     statusOK,
		CoordScale: string(s.cfg.CoordScale),
		TotalSteps: len(normalized),
	}

	curWin := preWin
	var lastExecuted action.Action
	var lastStepFrame *image.RGBA
	var botCursor *image.Point
	lastPreCursor := image.Pt(-1, -1)
	hasExecuted := false

	for i, act := range normalized {
		if halted, reason := s.IsHalted(); halted {
			payload.Status = statusHalted
			payload.Reason = fmt.Sprintf("EMERGENCY STOP ACTIVE at step %d (%s). Stop all actions and report to the user.", i, reason)
			results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: statusHalted, Reason: reason})
			break
		}
		if curCX, curCY, err := s.deps.Env.CursorPos(); err == nil {
			lastPreCursor = image.Pt(curCX-mon.X, curCY-mon.Y)
			if err := s.deps.Safety.CheckFailSafe(curCX, curCY, mon); err != nil {
				s.TriggerEmergencyStop(err.Error())
				payload.Status = statusHalted
				payload.Reason = fmt.Sprintf("EMERGENCY STOP ACTIVE at step %d (%v). Stop all actions and report to the user.", i, err)
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: statusHalted, Reason: err.Error()})
				break
			}
			// Soft physical user takeover check: if user dragged pointer away from our last automated position.
			if botCursor != nil && s.cfg.TakeoverThresh > 0 {
				if reason := checkTakeoverDelta(curCX, curCY, *botCursor, s.cfg.TakeoverThresh); reason != "" {
					payload.Status = statusUserTakeover
					payload.Outcome = outcomeTakeover
					payload.Reason = fmt.Sprintf("step %d aborted: %s", i, reason)
					payload.Hint = "Human user took over the mouse. Pause and re-observe before continuing."
					results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: statusUserTakeover, Reason: reason})
					goto finalize
				}
			}
		}

		step := in.Steps[i]
		isWait := act.Type == action.ActWaitForChange || act.Type == action.ActWaitForText

		// Refresh frame/window only for steps that inspect the screen, matching
		// the original lazy-capture behavior for plain input actions.
		stepFrame := preFrame
		if i > 0 && (step.MarkID != nil || isWait || act.Type == action.ActClickText || act.Type == action.ActClickNear) {
			if f, ferr := s.deps.Env.CapturePrimary(); ferr == nil {
				stepFrame = f
			}
			if w, werr := s.deps.Env.ActiveWindow(); werr == nil {
				curWin = w
			}
		}

		// Capture pre-step frame if caller requested per-step expect_change verification.
		var stepBeforeFrame *image.RGBA
		stepBeforeWin := curWin
		if !isWait && step.ExpectChange {
			if i == 0 {
				stepBeforeFrame = preFrame
			} else if f, ferr := s.deps.Env.CapturePrimary(); ferr == nil {
				stepBeforeFrame = f
			}
		}

		res, err := s.runStep(actCtx, stepRequest{
			act:               act,
			markID:            step.MarkID,
			confirmDangerZone: step.ConfirmDangerZone,
			frame:             stepFrame,
			win:               curWin,
			mon:               mon,
			encW:              encW,
			encH:              encH,
			cursor:            botCursor,
			waitAfter:         false,
		})
		if err != nil {
			if halted, reason := s.stepHalted(actCtx); halted {
				payload.Status = statusHalted
				payload.Reason = fmt.Sprintf("EMERGENCY STOP TRIGGERED at step %d (%s). Stop all actions and report to the user.", i, reason)
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: statusHalted, Reason: reason})
				goto finalize
			}
			payload.Status = statusError
			payload.Reason = fmt.Sprintf("step %d error: %v", i, err)
			results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: statusError, Reason: err.Error()})
			goto finalize
		}

		if res.Halted {
			payload.Status = statusHalted
			payload.Reason = fmt.Sprintf("EMERGENCY STOP TRIGGERED at step %d (%s). Stop all actions and report to the user.", i, res.Reason)
			results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: statusHalted, Reason: res.Reason})
			break
		}

		if res.Status == statusUserTakeover {
			payload.Status = statusUserTakeover
			payload.Outcome = outcomeTakeover
			payload.Reason = fmt.Sprintf("step %d aborted: %s", i, res.Reason)
			payload.Hint = "Human user took over the mouse. Pause and re-observe before continuing."
			results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: statusUserTakeover, Reason: res.Reason})
			goto finalize
		}

		if res.failed() {
			if res.Status == statusNotFound && act.Type == action.ActWaitForText {
				payload.Status = statusNotFound
				payload.Outcome = outcomeTimeout
				payload.Reason = fmt.Sprintf("step %d timed out waiting for text %q after %d ms", i, *act.Text, res.WaitMs)
				payload.Hint = "Target text did not appear before timeout. Inspect the returned screenshot to decide next steps."
				lastStepFrame = res.PostFrame
				curWin = res.PostWin
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: statusNotFound, Reason: payload.Reason, OCR: res.OCR})
				goto finalize
			}
			payload.Status = res.Status
			payload.Reason = fmt.Sprintf("step %d %s: %s", i, res.Status, res.Reason)
			payload.Hint = res.Hint
			payload.NearbyTargets = res.Nearby
			lastStepFrame = res.PostFrame
			results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: res.Status, Reason: res.Reason, OCR: res.OCR})
			goto finalize
		}

		if isWait {
			if act.Type == action.ActWaitForChange && res.Outcome == outcomeTimeout {
				payload.Status = statusUnchanged
				payload.Outcome = outcomeTimeout
				payload.Reason = fmt.Sprintf("step %d timed out waiting for UI change after %d ms", i, res.WaitMs)
				payload.Hint = "Screen did not change before timeout. Inspect the screenshot."
				lastStepFrame = res.PostFrame
				curWin = res.PostWin
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: statusUnchanged, Reason: payload.Reason})
				goto finalize
			}
			curWin = res.PostWin
			lastStepFrame = res.PostFrame
			hasExecuted = true
			lastExecuted = act
			payload.CompletedSteps++
			results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: statusOK, OCR: res.OCR})
			continue
		}

		execAct := res.ExecAction
		stepOCR := res.OCR
		if act.Type == action.ActClickText || act.Type == action.ActClickNear {
			lastStepFrame = stepFrame
		}
		if postX, postY, cerr := s.deps.Env.CursorPos(); cerr == nil {
			pt := image.Pt(postX, postY)
			botCursor = &pt
		}

		hasExecuted = true
		lastExecuted = execAct
		payload.CompletedSteps++
		results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: statusOK, OCR: stepOCR})
		if execAct.Type == action.ActActivate {
			if w, err := s.deps.Env.ActiveWindow(); err == nil {
				curWin = w
			}
		}

		if step.ExpectChange && stepBeforeFrame != nil {
			checkTimeout := 600
			checkAct := action.Action{Type: action.ActWaitForChange, TimeoutMs: &checkTimeout}
			changed, takeoverReason, afterFrame, afterWin, _, werr := s.executeWaitForChange(actCtx, stepBeforeFrame, checkAct, mon, stepBeforeWin, botCursor)
			if werr != nil {
				if halted, reason := s.stepHalted(actCtx); halted {
					payload.Status = statusHalted
					payload.Reason = fmt.Sprintf("EMERGENCY STOP TRIGGERED during step %d verification (%s). Stop all actions and report to the user.", i, reason)
					results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: statusHalted, Reason: reason})
					goto finalize
				}
				payload.Status = statusError
				payload.Reason = fmt.Sprintf("step %d verification failed: %v", i, werr)
				results = append(results, sequenceStepResult{Index: i, Action: act.Signature(), Status: statusError, Reason: payload.Reason})
				goto finalize
			}
			curWin = afterWin
			lastStepFrame = afterFrame
			if takeoverReason != "" {
				payload.Status = statusUserTakeover
				payload.Outcome = outcomeTakeover
				payload.Reason = fmt.Sprintf("step %d aborted: %s", i, takeoverReason)
				payload.Hint = "Human user took over the mouse. Pause and re-observe before continuing."
				goto finalize
			}
			if !changed {
				payload.Status = statusUnchanged
				payload.Outcome = outcomeUnchanged
				payload.Reason = fmt.Sprintf("step %d (%s) had expect_change=true but produced no visible UI change", i, act.Signature())
				payload.Hint = "Sequence aborted before running remaining steps. Inspect nearby_targets and retry with mark_id."
				if execAct.X != nil && execAct.Y != nil && afterFrame != nil {
					px, py := action.NormToScreen(*execAct.X, *execAct.Y, mon.X, mon.Y, mon.Width, mon.Height)
					payload.NearbyTargets = s.detectNearbyTargets(actCtx, afterFrame, px-mon.X, py-mon.Y, mon, afterWin, encW, encH)
				}
				goto finalize
			}
		}

		if i < len(normalized)-1 && execAct.Type != action.ActWait {
			delay := defaultStepDelay
			if step.DelayMs != nil {
				delay = time.Duration(*step.DelayMs) * time.Millisecond
			}
			if delay > 0 {
				t := time.NewTimer(delay)
				select {
				case <-actCtx.Done():
					t.Stop()
					if halted, reason := s.stepHalted(actCtx); halted {
						payload.Status = statusHalted
						payload.Reason = fmt.Sprintf("EMERGENCY STOP TRIGGERED after step %d (%s). Stop all actions and report to the user.", i, reason)
						goto finalize
					}
					payload.Status = statusError
					payload.Reason = fmt.Sprintf("step %d delay cancelled: %v", i, context.Cause(actCtx))
					goto finalize
				case <-t.C:
				}
			}
		}
	}

finalize:
	payload.StepResults = results
	if payload.Status == statusHalted {
		s.writeAudit("desktop_sequence", in, payload, start)
		return buildToolResult(payload, nil, true), nil, nil
	}

	var postFrame *image.RGBA
	postWin := curWin
	if payload.Status == statusOK && hasExecuted && (lastExecuted.Type == action.ActWaitForText || lastExecuted.Type == action.ActWaitForChange) {
		// Last step was a satisfied wait_for_text / wait_for_change; skip redundant Waiter polling.
		if lastExecuted.Type == action.ActWaitForChange {
			payload.Outcome = outcomeChanged
		} else {
			payload.Outcome = outcomeMatched
		}
		postFrame = lastStepFrame
		if postFrame == nil {
			postFrame, _ = s.deps.Env.CapturePrimary()
		}
		postWin = curWin
		s.guard.Reset()
	} else if payload.Status != statusOK {
		// Sequence aborted early (e.g. stale_target, unchanged expect_change, user_takeover, not_found, blocked).
		// Always try to return the current screen instead of the frame captured before the sequence.
		postFrame, _ = s.deps.Env.CapturePrimary()
		if postFrame == nil {
			postFrame = lastStepFrame
		}
		if postFrame == nil {
			postFrame = preFrame
		}
		if w, werr := s.deps.Env.ActiveWindow(); werr == nil {
			postWin = w
		}
	} else if hasExecuted {
		if lastExecuted.Type == action.ActWait {
			payload.Outcome = outcomeWaited
			postFrame, _ = s.deps.Env.CapturePrimary()
			postWin, _ = s.deps.Env.ActiveWindow()
		} else {
			waitRes, err := agent.VerifyAfterAction(actCtx, s.deps.Env, s.deps.Waiter, preFrame, preWin, lastExecuted, mon, lastPreCursor)
			if err != nil {
				if halted, reason := s.stepHalted(actCtx); halted {
					payload.Status = statusHalted
					payload.Reason = fmt.Sprintf("EMERGENCY STOP TRIGGERED during verification (%s). Stop all actions and report to the user.", reason)
				} else {
					payload.Status = statusError
					payload.Reason = fmt.Sprintf("wait after sequence: %v", err)
				}
				postFrame, _ = s.deps.Env.CapturePrimary()
				if postFrame == nil {
					postFrame = preFrame
				}
				if w, werr := s.deps.Env.ActiveWindow(); werr == nil {
					postWin = w
				}
			} else {
				postFrame = waitRes.PostFrame
				postWin = waitRes.PostWindow
				payload.Outcome = string(waitRes.Outcome)
				payload.PrePostRatio = waitRes.PrePostRatio
				payload.WindowChanged = waitRes.WindowChanged
				payload.WaitMs = waitRes.ElapsedMs

				if waitRes.Outcome != agent.OutcomeUnchanged {
					s.guard.Reset()
				} else {
					s.guard.RecordUnchanged(lastExecuted.Signature())
				}
			}
		}
	} else {
		postFrame = lastStepFrame
		if postFrame == nil {
			postFrame = preFrame
		}
		postWin = curWin
	}

	endCX, endCY, _ := s.deps.Env.CursorPos()
	payload.Cursor = s.formatCursor(endCX, endCY, mon, encW, encH)
	payload.ActiveWindow = postWin
	payload.ActiveWindowBounds = s.formatWindowBounds(postWin.Bounds, mon, encW, encH)

	includeImg := true
	if in.IncludeScreenshot != nil {
		includeImg = *in.IncludeScreenshot
	}
	useGrid := s.cfg.GridOverlay
	if in.Grid != nil {
		useGrid = *in.Grid
	}

	var imgContent *mcp.ImageContent
	if postFrame != nil && (includeImg || shotOpts.includeOCR) {
		shot, err := s.buildPostShot(actCtx, postFrame, postWin, mon, encW, encH, useGrid, includeImg, shotOpts, "sequence")
		if err != nil {
			return nil, nil, err
		}
		payload.Screenshot = shot.meta
		payload.PostOCR = shot.ocr
		payload.PostOCRScope = shot.ocrScope
		payload.PostOCRTotal = shot.ocrTotal
		payload.PostOCRTruncated = shot.ocrTruncated
		imgContent = shot.img
	}

	s.writeAudit("desktop_sequence", in, payload, start)
	isErr := payload.Status == statusHalted || payload.Status == statusError
	return buildToolResult(payload, imgContent, isErr), nil, nil
}

const maxSequenceBudget = 15 * time.Minute

// estimateSequenceBudget returns a generous upper bound for the whole sequence so the
// per-call context deadline never cancels valid waits/delays before their own timeouts.
func estimateSequenceBudget(normalized []action.Action, steps []SequenceStep, defaultDelay, base time.Duration) time.Duration {
	budget := base
	const perStepOverhead = 2 * time.Second
	for i, act := range normalized {
		budget += perStepOverhead
		switch act.Type {
		case action.ActWait, action.ActMove, action.ActDrag, action.ActStroke:
			if act.DurationMs != nil {
				budget += time.Duration(*act.DurationMs) * time.Millisecond
			}
		case action.ActWaitForText, action.ActWaitForChange, action.ActLaunch:
			if act.TimeoutMs != nil {
				budget += time.Duration(*act.TimeoutMs) * time.Millisecond
			}
		}
		if i < len(normalized)-1 && act.Type != action.ActWait {
			delay := defaultDelay
			if steps[i].DelayMs != nil {
				delay = time.Duration(*steps[i].DelayMs) * time.Millisecond
			}
			budget += delay
		}
		if steps[i].ExpectChange && act.Type != action.ActWaitForText && act.Type != action.ActWaitForChange {
			budget += 600*time.Millisecond + time.Second
		}
	}
	return budget
}
