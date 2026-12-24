package agent

import (
	"context"
	"image"
	"image/color"
	"testing"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/x11"
)

func solidFrame(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func fillRect(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

func TestWaiterOutcomes(t *testing.T) {
	fastCfg := WaitConfig{
		InitialWait:         5 * time.Millisecond,
		SlowActionWait:      10 * time.Millisecond,
		PollInterval:        5 * time.Millisecond,
		MaxWait:             60 * time.Millisecond,
		StableSamplesNeeded: 2,
		PixelDeltaThreshold: 12,
		ChangedRatioThresh:  0.005, // 0.5%
		CursorMaskRadius:    10,
	}
	w := NewWaiter(fastCfg)
	winA := x11.WindowInfo{ID: 1, Title: "App"}
	act := action.Action{Type: action.ActClick}

	t.Run("changed_then_stable", func(t *testing.T) {
		pre := solidFrame(100, 100, color.RGBA{0, 0, 0, 255})
		post := solidFrame(100, 100, color.RGBA{0, 0, 0, 255})
		fillRect(post, image.Rect(50, 50, 70, 70), color.RGBA{255, 255, 255, 255}) // 4% changed

		res, err := w.WaitAfterAction(context.Background(), pre, winA, act, image.Pt(10, 10), image.Pt(10, 10), func() (*image.RGBA, x11.WindowInfo, error) {
			return post, winA, nil
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Outcome != OutcomeChanged {
			t.Fatalf("got outcome %q, want %q (ratio=%.4f)", res.Outcome, OutcomeChanged, res.PrePostRatio)
		}
	})

	t.Run("cursor_area_flicker_ignored_as_unchanged", func(t *testing.T) {
		pre := solidFrame(100, 100, color.RGBA{0, 0, 0, 255})
		post := solidFrame(100, 100, color.RGBA{0, 0, 0, 255})
		// Change only inside cursor mask around (20, 20).
		fillRect(post, image.Rect(15, 15, 25, 25), color.RGBA{255, 255, 255, 255})

		res, err := w.WaitAfterAction(context.Background(), pre, winA, act, image.Pt(20, 20), image.Pt(20, 20), func() (*image.RGBA, x11.WindowInfo, error) {
			return post, winA, nil
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Outcome != OutcomeUnchanged {
			t.Fatalf("got outcome %q, want %q", res.Outcome, OutcomeUnchanged)
		}
	})

	t.Run("continuous_animation_returns_still_changing", func(t *testing.T) {
		pre := solidFrame(100, 100, color.RGBA{0, 0, 0, 255})
		tick := 0
		res, err := w.WaitAfterAction(context.Background(), pre, winA, act, image.Pt(-1, -1), image.Pt(-1, -1), func() (*image.RGBA, x11.WindowInfo, error) {
			tick++
			v := uint8((tick * 50) % 255)
			return solidFrame(100, 100, color.RGBA{v, v, v, 255}), winA, nil
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Outcome != OutcomeStillChanging {
			t.Fatalf("got outcome %q, want %q", res.Outcome, OutcomeStillChanging)
		}
	})

	t.Run("window_switch_counts_as_changed", func(t *testing.T) {
		pre := solidFrame(100, 100, color.RGBA{0, 0, 0, 255})
		winB := x11.WindowInfo{ID: 2, Title: "Terminal"}
		res, err := w.WaitAfterAction(context.Background(), pre, winA, act, image.Pt(-1, -1), image.Pt(-1, -1), func() (*image.RGBA, x11.WindowInfo, error) {
			return pre, winB, nil
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Outcome != OutcomeChanged || !res.WindowChanged {
			t.Fatalf("expected changed via window switch, got %+v", res)
		}
	})

	t.Run("fast_action_type_stabilizes_in_one_sample", func(t *testing.T) {
		pre := solidFrame(100, 100, color.RGBA{0, 0, 0, 255})
		post := solidFrame(100, 100, color.RGBA{200, 200, 200, 255})
		samples := 0
		txt := "hi"
		res, err := w.WaitAfterAction(context.Background(), pre, winA, action.Action{Type: action.ActType, Text: &txt}, image.Pt(-1, -1), image.Pt(-1, -1), func() (*image.RGBA, x11.WindowInfo, error) {
			samples++
			return post, winA, nil
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Outcome != OutcomeChanged || samples != 2 {
			t.Fatalf("expected changed after 1 baseline + 1 stable sample (2 total), got outcome=%q samples=%d", res.Outcome, samples)
		}
	})
}

func TestDiffRatioSubsamplingLargeFrame(t *testing.T) {
	a := solidFrame(600, 600, color.RGBA{0, 0, 0, 255})
	b := solidFrame(600, 600, color.RGBA{0, 0, 0, 255})
	// Paint 10% of the frame (600x60).
	fillRect(b, image.Rect(0, 0, 600, 60), color.RGBA{255, 255, 255, 255})

	ratio := DiffRatioRects(a, b, 12)
	if ratio < 0.095 || ratio > 0.105 {
		t.Fatalf("expected ~0.10 diff ratio on 600x600 subsampled frame, got %.4f", ratio)
	}
}

func TestWindowChanged(t *testing.T) {
	a := x11.WindowInfo{ID: 1, Title: "Editor"}
	b := x11.WindowInfo{ID: 2, Title: "Terminal"}
	if WindowChanged(a, b) != true {
		t.Fatal("expected different non-zero IDs to count as changed")
	}
	if WindowChanged(a, a) {
		t.Fatal("identical windows must not count as changed")
	}
	if WindowChanged(a, x11.WindowInfo{}) {
		t.Fatal("zero post window (lookup failure) must not count as changed")
	}
	if WindowChanged(x11.WindowInfo{}, b) {
		t.Fatal("zero pre window (lookup failure) must not count as changed")
	}
	if WindowChanged(x11.WindowInfo{ID: 1, Title: "A"}, x11.WindowInfo{ID: 1, Title: "B"}) != true {
		t.Fatal("title change on same window should count as changed")
	}
}
