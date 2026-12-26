package mcpserver

import (
	"context"
	"fmt"
	"image"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"computer-use/internal/action"
	"computer-use/internal/agent"
	"computer-use/internal/x11"
)

func (s *Server) handleAction(ctx context.Context, _ *mcp.CallToolRequest, in ActionInput) (*mcp.CallToolResult, any, error) {
	start := time.Now()
	if err := s.acquireExec(ctx); err != nil {
		return nil, nil, err
	}
	defer s.releaseExec()

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	if halted, reason := s.IsHalted(); halted {
		msg := fmt.Sprintf("EMERGENCY STOP ACTIVE (%s). Desktop control is permanently locked for this session; stop all actions and report to the user.", reason)
		payload := actionPayload{
			Status:     statusHalted,
			Reason:     msg,
			CoordScale: string(s.cfg.CoordScale),
		}
		s.writeAudit("desktop_action", in, payload, start)
		return buildToolResult(payload, nil, true), nil, nil
	}

	mon := s.deps.Env.PrimaryMonitor()
	encW, encH := x11.ScaledSize(mon.Width, mon.Height, s.cfg.MaxImageDim)
	cx, cy, err := s.deps.Env.CursorPos()
	if err != nil {
		return nil, nil, fmt.Errorf("query cursor: %w", err)
	}
	cur := s.formatCursor(cx, cy, mon, encW, encH)
	if err := s.deps.Safety.CheckFailSafe(cx, cy, mon); err != nil {
		s.TriggerEmergencyStop(err.Error())
		payload := actionPayload{
			Status:     statusHalted,
			Reason:     fmt.Sprintf("EMERGENCY STOP ACTIVE (%v). Stop all actions and report to the user.", err),
			CoordScale: string(s.cfg.CoordScale),
			Cursor:     cur,
		}
		s.writeAudit("desktop_action", in, payload, start)
		return buildToolResult(payload, nil, true), nil, nil
	}

	act, err := s.buildNormalizedAction(in.toAction(), in.MarkID, encW, encH)
	if err != nil {
		return nil, nil, err
	}

	// Safety evaluation (no stdin confirmation in MCP mode).
	win, _ := s.deps.Env.ActiveWindow()
	if fail := s.gateStepAction(act, in.ConfirmDangerZone); fail != nil {
		payload := actionPayload{
			Status:       fail.Status,
			Reason:       fail.Reason,
			Hint:         fail.Hint,
			CoordScale:   string(s.cfg.CoordScale),
			Cursor:       cur,
			ActiveWindow: win,
		}
		s.writeAudit("desktop_action", in, payload, start)
		return buildToolResult(payload, nil, false), nil, nil
	}

	// Soft loop guard: block repeating the exact same ineffective action >= 4 times in a row.
	sig := act.Signature()
	if count, blocked := s.guard.Blocking(sig); blocked && act.Type != action.ActWait {
		payload := actionPayload{
			Status:       statusLoopGuard,
			Reason:       fmt.Sprintf("blocked repeating the exact same ineffective action %q %d times in a row", sig, count),
			Hint:         "Re-inspect the screen using desktop_state (consider grid=true or crop_x/y/w/h) and try different coordinates or another approach.",
			CoordScale:   string(s.cfg.CoordScale),
			Cursor:       cur,
			ActiveWindow: win,
		}
		s.writeAudit("desktop_action", in, payload, start)
		return buildToolResult(payload, nil, false), nil, nil
	}

	preFrame, err := s.deps.Env.CapturePrimary()
	if err != nil {
		return nil, nil, fmt.Errorf("capture pre-action frame: %w", err)
	}

	// Create per-action cancellable context wired to emergency stop latch.
	actTimeout := s.cfg.ActionTimeout
	if (act.Type == action.ActWaitForText || act.Type == action.ActWaitForChange || act.Type == action.ActLaunch) && act.TimeoutMs != nil {
		if need := time.Duration(*act.TimeoutMs)*time.Millisecond + 3*time.Second; need > actTimeout {
			actTimeout = need
		}
	}
	ec, halted, reason := s.beginExecContext(ctx, actTimeout)
	if halted {
		payload := actionPayload{
			Status:     statusHalted,
			Reason:     fmt.Sprintf("EMERGENCY STOP ACTIVE (%s). Stop all actions and report to the user.", reason),
			CoordScale: string(s.cfg.CoordScale),
		}
		s.writeAudit("desktop_action", in, payload, start)
		return buildToolResult(payload, nil, true), nil, nil
	}
	actCtx := ec.ctx
	defer s.endExecContext(ec)

	includeImg := true
	if in.IncludeScreenshot != nil {
		includeImg = *in.IncludeScreenshot
	}
	useGrid := s.cfg.GridOverlay
	if in.Grid != nil {
		useGrid = *in.Grid
	}
	shotOpts, err := s.resolveScreenshotOptions(in.ScreenshotOptions)
	if err != nil {
		return nil, nil, err
	}

	initPt := image.Pt(cx, cy)
	res, err := s.runStep(actCtx, stepRequest{
		act:               act,
		markID:            in.MarkID,
		confirmDangerZone: in.ConfirmDangerZone,
		frame:             preFrame,
		win:               win,
		mon:               mon,
		encW:              encW,
		encH:              encH,
		cursor:            &initPt,
		waitAfter:         true,
	})
	if err != nil {
		return nil, nil, err
	}
	if res.Halted {
		haltPayload := actionPayload{
			Status:     statusHalted,
			Reason:     res.Reason,
			CoordScale: string(s.cfg.CoordScale),
		}
		s.writeAudit("desktop_action", in, haltPayload, start)
		return buildToolResult(haltPayload, nil, true), nil, nil
	}

	payload := actionPayload{
		Status:        res.Status,
		Outcome:       res.Outcome,
		Reason:        res.Reason,
		Hint:          res.Hint,
		CoordScale:    string(s.cfg.CoordScale),
		PrePostRatio:  res.PrePostRatio,
		WindowChanged: res.WindowChanged,
		WaitMs:        res.WaitMs,
		OCR:           res.OCR,
		NearbyTargets: res.Nearby,
	}
	postFrame := res.PostFrame
	postWin := res.PostWin

	// Loop-guard bookkeeping and unchanged-click recovery hints.
	switch act.Type {
	case action.ActWaitForChange:
		if res.Outcome == outcomeChanged {
			s.guard.Reset()
		}
	case action.ActWaitForText:
		if res.Outcome == outcomeMatched {
			s.guard.Reset()
		}
	default:
		if res.WaitSettled {
			if res.WaitOutcome == agent.OutcomeUnchanged {
				s.guard.RecordUnchanged(sig)
				execAct := res.ExecAction
				if !res.WindowChanged && postFrame != nil && execAct.X != nil && execAct.Y != nil &&
					(execAct.Type == action.ActClick || execAct.Type == action.ActDoubleClick || execAct.Type == action.ActRightClick) {
					px, py := action.NormToScreen(*execAct.X, *execAct.Y, mon.X, mon.Y, mon.Width, mon.Height)
					nearby := s.detectNearbyTargets(actCtx, postFrame, px-mon.X, py-mon.Y, mon, postWin, encW, encH)
					if len(nearby) > 0 {
						payload.NearbyTargets = nearby
						payload.Hint = "Click produced no visible UI change. Check nearby_targets around the clicked point and retry directly using mark_id (no zoom needed)."
					}
				}
				if payload.Hint == "" && s.guard.consecutiveUnchanged >= 2 {
					payload.Hint = fmt.Sprintf(
						"Last %d actions produced no visible UI change. Inspect the screenshot carefully, adjust coordinates (you can call desktop_state with zoom_x/zoom_y for auto Set-of-Mark badges), or try another strategy.",
						s.guard.consecutiveUnchanged,
					)
				}
			} else {
				s.guard.Reset()
			}
		}
	}

	endCX, endCY, _ := s.deps.Env.CursorPos()
	payload.Cursor = s.formatCursor(endCX, endCY, mon, encW, encH)
	payload.ActiveWindow = postWin
	payload.ActiveWindowBounds = s.formatWindowBounds(postWin.Bounds, mon, encW, encH)

	var imgContent *mcp.ImageContent
	if postFrame != nil && (includeImg || shotOpts.includeOCR) {
		shot, err := s.buildPostShot(actCtx, postFrame, postWin, mon, encW, encH, useGrid, includeImg, shotOpts, "action")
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

	s.writeAudit("desktop_action", in, payload, start)
	return buildToolResult(payload, imgContent, false), nil, nil
}
