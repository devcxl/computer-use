package locate

import (
	"errors"
	"testing"
)

func TestMatchSubstringInterpolation(t *testing.T) {
	// Merged single OCR box spanning 3 buttons horizontally: x=100..400 (width=300).
	items := []Item{
		{
			Text:  "保存草稿 定时发布 立即发布",
			Score: 0.95,
			Box:   Box{X: 100, Y: 500, Width: 300, Height: 30},
		},
	}

	cand, _, err := Match(items, 1000, 1000, Query{Text: "立即发布"})
	if err != nil {
		t.Fatalf("Match failed: %v", err)
	}
	// "立即发布" is the rightmost 4 of 14 runes -> center around x = 100 + 300*(12/14) = 357.
	if cand.CenterX < 330 || cand.CenterX > 380 {
		t.Fatalf("expected interpolated CenterX near right button (~357), got %d (midpoint would be 250)", cand.CenterX)
	}

	candLeft, _, err := Match(items, 1000, 1000, Query{Text: "保存草稿"})
	if err != nil {
		t.Fatalf("Match left failed: %v", err)
	}
	if candLeft.CenterX > 180 {
		t.Fatalf("expected interpolated CenterX near left button (~143), got %d", candLeft.CenterX)
	}
}

func TestMatchRegionOccurrenceAndAmbiguity(t *testing.T) {
	items := []Item{
		{Text: "发布", Score: 0.97, Box: Box{X: 50, Y: 100, Width: 60, Height: 24}},  // top-left nav
		{Text: "发布", Score: 0.98, Box: Box{X: 600, Y: 900, Width: 80, Height: 32}}, // bottom-right CTA
	}

	// Without region/occurrence -> must return AmbiguousError rather than guessing.
	_, cands, err := Match(items, 1000, 1000, Query{Text: "发布"})
	var ambErr *AmbiguousError
	if !errors.As(err, &ambErr) || len(cands) != 2 {
		t.Fatalf("expected AmbiguousError with 2 candidates, got err=%v cands=%d", err, len(cands))
	}

	// With region="bottom" -> uniquely picks bottom CTA.
	bot, _, err := Match(items, 1000, 1000, Query{Text: "发布", Region: "bottom"})
	if err != nil || bot.CenterY < 800 {
		t.Fatalf("expected bottom candidate, got %+v err=%v", bot, err)
	}

	// With occurrence=-1 -> picks last in reading order.
	last := -1
	picked, _, err := Match(items, 1000, 1000, Query{Text: "发布", Occurrence: &last})
	if err != nil || picked.CenterY < 800 {
		t.Fatalf("expected last occurrence, got %+v err=%v", picked, err)
	}
}

func TestMatchNormalizationAndCJKSpaces(t *testing.T) {
	items := []Item{
		{Text: "文 件 传 输 助 手", Score: 0.92, Box: Box{X: 200, Y: 300, Width: 120, Height: 24}},
		{Text: "ＡＢＣ　123", Score: 0.95, Box: Box{X: 200, Y: 400, Width: 100, Height: 24}},
	}

	if _, _, err := Match(items, 1000, 1000, Query{Text: "文件传输助手"}); err != nil {
		t.Fatalf("expected CJK space-tolerant match, got %v", err)
	}
	if _, _, err := Match(items, 1000, 1000, Query{Text: "abc 123"}); err != nil {
		t.Fatalf("expected fullwidth/case-insensitive match, got %v", err)
	}
}
