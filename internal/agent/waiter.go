package agent

import (
	"context"
	"image"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/ctxutil"
	"computer-use/internal/x11"
)

// WaitOutcome classifies the post-action UI state.
type WaitOutcome string

const (
	OutcomeChanged       WaitOutcome = "changed"
	OutcomeUnchanged     WaitOutcome = "unchanged"
	OutcomeStillChanging WaitOutcome = "still_changing"
)

// WaitResult holds the post-action snapshot and diff diagnostics.
type WaitResult struct {
	Outcome       WaitOutcome    `json:"outcome"`
	PostFrame     *image.RGBA    `json:"-"`
	PostWindow    x11.WindowInfo `json:"post_window"`
	PrePostRatio  float64        `json:"pre_post_ratio"`
	WindowChanged bool           `json:"window_changed"`
	ElapsedMs     int64          `json:"elapsed_ms"`
}

// WaitConfig tunes the two-stage stability and effectiveness detector.
type WaitConfig struct {
	InitialWait         time.Duration // Default 60ms
	SlowActionWait      time.Duration // Default 180ms (double_click, enter, drag)
	PollInterval        time.Duration // Default 40ms
	MaxWait             time.Duration // Default 1200ms
	FastMaxWait         time.Duration // Default 600ms (type, non-enter key, scroll)
	StableSamplesNeeded int           // Default 2 consecutive stable samples (1 for fast actions)
	PixelDeltaThreshold uint8         // Default 12 per RGB channel
	ChangedRatioThresh  float64       // Default 0.001 (0.1% pixels)
	CursorMaskRadius    int           // Default 16px (32x32 square around cursor)
}

// DefaultWaitConfig returns tuned production defaults balancing responsiveness and stability.
func DefaultWaitConfig() WaitConfig {
	return WaitConfig{
		InitialWait:         60 * time.Millisecond,
		SlowActionWait:      180 * time.Millisecond,
		PollInterval:        40 * time.Millisecond,
		MaxWait:             1200 * time.Millisecond,
		FastMaxWait:         600 * time.Millisecond,
		StableSamplesNeeded: 2,
		PixelDeltaThreshold: 12,
		ChangedRatioThresh:  0.001,
		CursorMaskRadius:    16,
	}
}

// Sampler captures the current monitor frame and active window info.
type Sampler func() (*image.RGBA, x11.WindowInfo, error)

// Waiter performs two-stage post-action waiting:
// Stage A: Wait until consecutive frames stabilize (or MaxWait expires -> still_changing).
// Stage B: Compare stabilized postFrame vs preFrame and active window change -> changed / unchanged.
type Waiter struct {
	Cfg WaitConfig
}

// NewWaiter constructs a Waiter filling zero-value fields with defaults.
func NewWaiter(cfg WaitConfig) *Waiter {
	def := DefaultWaitConfig()
	if cfg.InitialWait <= 0 {
		cfg.InitialWait = def.InitialWait
	}
	if cfg.SlowActionWait <= 0 {
		cfg.SlowActionWait = def.SlowActionWait
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = def.PollInterval
	}
	if cfg.MaxWait <= 0 {
		cfg.MaxWait = def.MaxWait
	}
	if cfg.FastMaxWait <= 0 {
		cfg.FastMaxWait = min(cfg.MaxWait, def.FastMaxWait)
	}
	if cfg.StableSamplesNeeded <= 0 {
		cfg.StableSamplesNeeded = def.StableSamplesNeeded
	}
	if cfg.PixelDeltaThreshold == 0 {
		cfg.PixelDeltaThreshold = def.PixelDeltaThreshold
	}
	if cfg.ChangedRatioThresh <= 0 {
		cfg.ChangedRatioThresh = def.ChangedRatioThresh
	}
	if cfg.CursorMaskRadius == 0 {
		cfg.CursorMaskRadius = def.CursorMaskRadius
	} else if cfg.CursorMaskRadius < 0 {
		cfg.CursorMaskRadius = 0
	}
	return &Waiter{Cfg: cfg}
}

// WaitAfterAction waits for UI stability and determines whether the action took effect.
// preCursor and postCursor are cursor coordinates relative to the captured
// monitor; negative coordinates disable that cursor's mask.
func (w *Waiter) WaitAfterAction(
	ctx context.Context,
	preFrame *image.RGBA,
	preWin x11.WindowInfo,
	act action.Action,
	preCursor, postCursor image.Point,
	sample Sampler,
) (WaitResult, error) {
	start := time.Now()

	isEnter := act.Type == action.ActKey && act.Key != nil && *act.Key == "enter"
	isSlow := act.Type == action.ActDoubleClick || act.Type == action.ActDrag || act.Type == action.ActStroke || act.Type == action.ActLaunch || isEnter
	isFast := act.Type == action.ActMove || act.Type == action.ActType || act.Type == action.ActScroll || (act.Type == action.ActKey && !isEnter)

	initial := w.Cfg.InitialWait
	maxWait := w.Cfg.MaxWait
	samplesNeeded := w.Cfg.StableSamplesNeeded
	if isSlow {
		initial = w.Cfg.SlowActionWait
	} else if isFast {
		maxWait = min(w.Cfg.MaxWait, w.Cfg.FastMaxWait)
		samplesNeeded = 1
	}

	if err := ctxutil.Sleep(ctx, initial); err != nil {
		return WaitResult{}, err
	}

	var ignoreRects []image.Rectangle
	if w.Cfg.CursorMaskRadius > 0 {
		for _, c := range []image.Point{preCursor, postCursor} {
			if c.X < 0 || c.Y < 0 {
				continue
			}
			r := w.Cfg.CursorMaskRadius
			ignoreRects = append(ignoreRects, image.Rect(c.X-r, c.Y-r, c.X+r, c.Y+r))
		}
	}

	prevFrame, lastWin, err := sample()
	if err != nil {
		return WaitResult{}, err
	}

	deadline := start.Add(maxWait)
	stableCount := 0
	stabilized := false

	// Stage A: wait until consecutive frames stop changing.
	for time.Now().Before(deadline) {
		remaining := time.Until(deadline)
		step := w.Cfg.PollInterval
		if remaining < step {
			step = remaining
		}
		if err := ctxutil.Sleep(ctx, step); err != nil {
			return WaitResult{}, err
		}

		curFrame, curWin, err := sample()
		if err != nil {
			return WaitResult{}, err
		}

		stepRatio := DiffRatioRects(prevFrame, curFrame, w.Cfg.PixelDeltaThreshold, ignoreRects...)
		prevFrame = curFrame
		lastWin = curWin

		if stepRatio < w.Cfg.ChangedRatioThresh {
			stableCount++
			if stableCount >= samplesNeeded {
				stabilized = true
				break
			}
		} else {
			stableCount = 0
		}
	}

	// Stage B: determine effectiveness against preFrame & preWin.
	prePostRatio := DiffRatioRects(preFrame, prevFrame, w.Cfg.PixelDeltaThreshold, ignoreRects...)
	winChanged := WindowChanged(preWin, lastWin)

	outcome := OutcomeUnchanged
	if !stabilized {
		// Timed out while still animating/updating: do NOT misclassify as unchanged.
		outcome = OutcomeStillChanging
	} else if winChanged || prePostRatio >= w.Cfg.ChangedRatioThresh {
		outcome = OutcomeChanged
	}

	return WaitResult{
		Outcome:       outcome,
		PostFrame:     prevFrame,
		PostWindow:    lastWin,
		PrePostRatio:  prePostRatio,
		WindowChanged: winChanged,
		ElapsedMs:     time.Since(start).Milliseconds(),
	}, nil
}

// DiffRatio returns the fraction [0, 1] of pixels differing by at least pixelDelta
// in any RGB channel, excluding pixels inside ignoreRect.
func DiffRatio(a, b *image.RGBA, ignoreRect image.Rectangle, pixelDelta uint8) float64 {
	return DiffRatioRects(a, b, pixelDelta, ignoreRect)
}

// DiffRatioRects returns the fraction [0, 1] of pixels differing by at least
// pixelDelta in any RGB channel, excluding pixels inside any ignoreRects.
func DiffRatioRects(a, b *image.RGBA, pixelDelta uint8, ignoreRects ...image.Rectangle) float64 {
	if a == nil || b == nil {
		return 1.0
	}
	ab := a.Bounds()
	bb := b.Bounds()
	w, h := ab.Dx(), ab.Dy()
	if w <= 0 || h <= 0 || w != bb.Dx() || h != bb.Dy() {
		return 1.0
	}

	var activeRects []image.Rectangle
	for _, r := range ignoreRects {
		if !r.Empty() {
			activeRects = append(activeRects, r)
		}
	}
	delta := int(pixelDelta)
	// Subsample proportionally to ~640px width (e.g. step=4 on 2560x1440, step=2 on 1280x720)
	// so diffing a 1440p/4K frame takes <2ms without allocating a thumbnail copy.
	step := max(1, w/640)

	var total, changed int
	for y := 0; y < h; y += step {
		aRow := y * a.Stride
		bRow := y * b.Stride
		for x := 0; x < w; x += step {
			ignored := false
			for _, r := range activeRects {
				if x >= r.Min.X && x < r.Max.X && y >= r.Min.Y && y < r.Max.Y {
					ignored = true
					break
				}
			}
			if ignored {
				continue
			}
			total++
			ai := aRow + x*4
			bi := bRow + x*4

			dr := absDiff(int(a.Pix[ai+0]), int(b.Pix[bi+0]))
			if dr >= delta {
				changed++
				continue
			}
			dg := absDiff(int(a.Pix[ai+1]), int(b.Pix[bi+1]))
			if dg >= delta {
				changed++
				continue
			}
			db := absDiff(int(a.Pix[ai+2]), int(b.Pix[bi+2]))
			if db >= delta {
				changed++
			}
		}
	}

	if total == 0 {
		return 0
	}
	return float64(changed) / float64(total)
}

func absDiff(a, b int) int {
	if a > b {
		return a - b
	}
	return b - a
}

// WindowChanged reports whether the active window changed between two samples.
// A zero ID means the query failed or there is no active window; such samples
// are treated as "no change" so transient lookup failures cannot produce a
// false "changed" verdict when frames are identical.
func WindowChanged(pre, post x11.WindowInfo) bool {
	if pre.ID == 0 || post.ID == 0 {
		return false
	}
	return pre.ID != post.ID || pre.Title != post.Title
}
