package ocr

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExtractDBBoxes(t *testing.T) {
	w, h := 64, 64
	prob := make([]float32, w*h)

	// Draw a solid text kernel box at x=[10..30], y=[20..26] (21x7) with prob 0.9.
	for y := 20; y <= 26; y++ {
		for x := 10; x <= 30; x++ {
			prob[y*w+x] = 0.9
		}
	}
	// Draw a tiny 2x2 noise dot that should be filtered out.
	prob[2*w+2] = 0.95
	prob[2*w+3] = 0.95
	prob[3*w+2] = 0.95
	prob[3*w+3] = 0.95

	// Draw a low-confidence patch (0.35 > thresh 0.3, but < boxThresh 0.5).
	for y := 45; y <= 50; y++ {
		for x := 10; x <= 25; x++ {
			prob[y*w+x] = 0.35
		}
	}

	boxes := extractDBBoxes(prob, w, h, 128, 128, 0.3, 0.5, 1.5)
	if len(boxes) != 1 {
		t.Fatalf("expected 1 box, got %d (%+v)", len(boxes), boxes)
	}
	b := boxes[0]
	// Original kernel scaled 2x is x=[20..62], y=[40..54], and unclip expands it outward.
	if b.X >= 20 || b.X+b.Width <= 62 || b.Y >= 40 || b.Y+b.Height <= 54 {
		t.Fatalf("unclipped box %+v did not expand around scaled kernel [20..62, 40..54]", b)
	}
}

func TestDecodeCTC(t *testing.T) {
	dict := []string{"你", "好", "A", "B"}
	// Classes: 0=blank, 1=你, 2=好, 3=A, 4=B, 5=space (len(dict)+1)
	C := len(dict) + 2
	// Sequence: blank, 你, 你, 好, blank, space, A, blank, A
	seq := []int{0, 1, 1, 2, 0, 5, 3, 0, 3}
	scores := make([]float32, len(seq)*C)
	for step, cls := range seq {
		scores[step*C+cls] = 0.95
	}

	text, score := decodeCTC(scores, len(seq), C, dict)
	if text != "你好 AA" {
		t.Fatalf("got %q, want %q", text, "你好 AA")
	}
	if score < 0.94 || score > 0.96 {
		t.Fatalf("unexpected score %f", score)
	}
}

func TestDecodeCTCLogits(t *testing.T) {
	dict := []string{"X", "Y"}
	C := len(dict) + 2
	// Raw logits (negative & >1 values) should be normalized via softmax.
	scores := []float32{
		-2.0, 5.0, -1.0, -3.0, // class 1 = "X"
		-2.0, -1.0, 5.0, -3.0, // class 2 = "Y"
	}
	text, score := decodeCTC(scores, 2, C, dict)
	if text != "XY" {
		t.Fatalf("got %q, want %q", text, "XY")
	}
	if score < 0.95 || score > 1.0 {
		t.Fatalf("expected high softmax probability, got %f", score)
	}
}

func TestLoadDictAndModelsReady(t *testing.T) {
	dir := t.TempDir()
	if ModelsReady(dir) {
		t.Fatalf("empty dir should not be ready")
	}
	dictPath := filepath.Join(dir, ModelDictFile)
	if err := os.WriteFile(dictPath, []byte("你\r\n好\r\n世\n界\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dict, err := loadDict(dictPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(dict) != 4 || dict[0] != "你" || dict[3] != "界" {
		t.Fatalf("unexpected dict: %+v", dict)
	}
}
