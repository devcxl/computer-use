package agent

import (
	"context"
	"image"

	"computer-use/internal/action"
	"computer-use/internal/x11"
)

// VerifyAfterAction runs the configured stabilization/effectiveness waiter for
// an executed action, reading the post-action cursor position from env. Both
// the VLM Runner and the MCP server use this to keep verification identical.
func VerifyAfterAction(
	ctx context.Context,
	env DesktopEnv,
	waiter *Waiter,
	preFrame *image.RGBA,
	preWin x11.WindowInfo,
	act action.Action,
	mon x11.Monitor,
) (WaitResult, error) {
	postCX, postCY, _ := env.CursorPos()
	return waiter.WaitAfterAction(
		ctx,
		preFrame,
		preWin,
		act,
		postCX-mon.X,
		postCY-mon.Y,
		func() (*image.RGBA, x11.WindowInfo, error) {
			f, err := env.CapturePrimary()
			if err != nil {
				return nil, x11.WindowInfo{}, err
			}
			w, _ := env.ActiveWindow()
			return f, w, nil
		},
	)
}
