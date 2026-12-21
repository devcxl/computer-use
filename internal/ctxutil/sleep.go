// Package ctxutil holds tiny context helpers shared across packages.
package ctxutil

import (
	"context"
	"time"
)

// Sleep waits for d or until ctx is done. A non-positive duration returns
// ctx.Err() immediately (nil when ctx is still active).
func Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
