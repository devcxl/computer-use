package agent

import (
	"context"
	"fmt"
	"image"

	"computer-use/internal/action"
	"computer-use/internal/input"
	"computer-use/internal/x11"
)

// StepExecutor is the shared single-step execution entry for both the VLM
// Runner and the MCP server: execute one validated action, optionally wait for
// UI stabilization, and return the verification result.
type StepExecutor struct {
	Env     DesktopEnv
	Backend input.InputBackend
	Text    input.TextInjector
	Waiter  *Waiter
	// Execute overrides the default ExecuteAction dispatch (used by the MCP
	// server to additionally handle activate via the window manager).
	Execute func(ctx context.Context, act action.Action, mon x11.Monitor, win x11.WindowInfo) error
}

// StepExecResult describes what ExecuteStep did after dispatching the action.
type StepExecResult struct {
	WaitedAction bool // action was ActWait, handled without WaitAfterAction
	Wait         WaitResult
}

// ExecuteStep dispatches act and, when waitAfter is true, runs the standard
// post-action verification. ActWait short-circuits verification.
func (e *StepExecutor) ExecuteStep(
	ctx context.Context,
	act action.Action,
	mon x11.Monitor,
	win x11.WindowInfo,
	preFrame *image.RGBA,
	waitAfter bool,
) (StepExecResult, error) {
	preCursor := image.Pt(-1, -1)
	if preX, preY, err := e.Env.CursorPos(); err == nil {
		preCursor = image.Pt(preX-mon.X, preY-mon.Y)
	}
	exec := e.Execute
	if exec == nil {
		exec = func(ctx context.Context, act action.Action, mon x11.Monitor, win x11.WindowInfo) error {
			return ExecuteAction(ctx, e.Backend, e.Text, act, mon, win)
		}
	}
	if err := exec(ctx, act, mon, win); err != nil {
		return StepExecResult{}, err
	}
	if !waitAfter {
		return StepExecResult{}, nil
	}
	if act.Type == action.ActWait {
		return StepExecResult{WaitedAction: true}, nil
	}
	waitRes, err := VerifyAfterAction(ctx, e.Env, e.Waiter, preFrame, win, act, mon, preCursor)
	if err != nil {
		return StepExecResult{}, fmt.Errorf("verify after %s: %w", act.Type, err)
	}
	return StepExecResult{Wait: waitRes}, nil
}
