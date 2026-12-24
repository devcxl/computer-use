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
	preCursor ...image.Point,
) (WaitResult, error) {
	pre := image.Pt(-1, -1)
	if len(preCursor) > 0 {
		pre = preCursor[0]
	}
	postCX, postCY, _ := env.CursorPos()
	return waiter.WaitAfterAction(
		ctx,
		preFrame,
		preWin,
		act,
		pre,
		image.Pt(postCX-mon.X, postCY-mon.Y),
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
