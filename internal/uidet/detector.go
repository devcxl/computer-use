package uidet

import (
	"context"
	"fmt"
	"image"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"computer-use/internal/ocr"
	"computer-use/internal/ort"
)

// Detection represents one UI element (icon, button, toggle, input, etc.) detected by the ONNX UI detector.
type Detection struct {
	Box   image.Rectangle `json:"box"`
	Score float64         `json:"score"`
	Kind  string          `json:"kind"` // "icon" | "control"
}

// Result holds all UI detections for one frame.
type Result struct {
	ElapsedMs  int64       `json:"elapsed_ms"`
	Detections []Detection `json:"detections"`
	Cached     bool        `json:"cached,omitempty"`
}

// Detector abstracts the ONNX UI element detector for testability.
type Detector interface {
	Detect(ctx context.Context, img *image.RGBA) (Result, error)
}

// Config configures the embedded OmniParser YOLOv8 ONNX UI element detector.
type Config struct {
	ModelPath       string        // Default: filepath.Join(ocr.DefaultModelDir(), ocr.ModelUIDetFile)
	UseCUDA         bool          // Default: true (falls back to CPU cleanly)
	InputSize       int           // Default: 640
	ConfThresh      float32       // Default: 0.25
	IOUThresh       float64       // Default: 0.45
	MaxDetections   int           // Default: 80
	IntraThreads    int           // Default: 4
	CacheDiffThresh float64       // Default: 0.001
	CacheTTL        time.Duration // Default: 30s
	DisableCache    bool
}

// DefaultConfig returns tuned defaults for OmniParser icon_detect ONNX on desktop/web UIs.
func DefaultConfig() Config {
	return Config{
		ModelPath:       filepath.Join(ocr.DefaultModelDir(), ocr.ModelUIDetFile),
		UseCUDA:         true,
		InputSize:       640,
		ConfThresh:      0.25,
		IOUThresh:       0.45,
		MaxDetections:   80,
		IntraThreads:    4,
		CacheDiffThresh: 0.001,
		CacheTTL:        30 * time.Second,
	}
}

// ONNXDetector runs OmniParser YOLOv8 icon_detect directly in-process via shared internal/ort.
type ONNXDetector struct {
	cfg  Config
	sess *ort.Session

	inferMu sync.Mutex

	cacheMu   sync.Mutex
	lastFrame *image.RGBA
	lastDets  []Detection
	lastAt    time.Time
}

var _ Detector = (*ONNXDetector)(nil)

// NewONNXDetector loads icon_detect.onnx into an ONNX Runtime session.
func NewONNXDetector(cfg Config) (*ONNXDetector, error) {
	def := DefaultConfig()
	if strings.TrimSpace(cfg.ModelPath) == "" {
		cfg.ModelPath = def.ModelPath
	}
	if cfg.InputSize <= 0 {
		cfg.InputSize = def.InputSize
	}
	if cfg.ConfThresh <= 0 {
		cfg.ConfThresh = def.ConfThresh
	}
	if cfg.IOUThresh <= 0 {
		cfg.IOUThresh = def.IOUThresh
	}
	if cfg.MaxDetections <= 0 {
		cfg.MaxDetections = def.MaxDetections
	}
	if cfg.IntraThreads <= 0 {
		cfg.IntraThreads = def.IntraThreads
	}
	if cfg.CacheDiffThresh <= 0 {
		cfg.CacheDiffThresh = def.CacheDiffThresh
	}
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = def.CacheTTL
	}

	sess, err := ort.NewSession(cfg.ModelPath, cfg.UseCUDA, cfg.IntraThreads)
	if err != nil {
		return nil, fmt.Errorf("load ui detector model: %w", err)
	}
	return &ONNXDetector{
		cfg:  cfg,
		sess: sess,
	}, nil
}

// UsingCUDA reports whether inference is running on CUDA.
func (d *ONNXDetector) UsingCUDA() bool {
	return d.sess != nil && d.sess.UsingCUDA()
}

// Close releases the underlying ONNX Runtime session.
func (d *ONNXDetector) Close() error {
	d.inferMu.Lock()
	defer d.inferMu.Unlock()
	if d.sess != nil {
		err := d.sess.Close()
		d.sess = nil
		return err
	}
	return nil
}

// Detect runs OmniParser icon_detect on img and returns NMS-filtered UI boxes in img coordinates.
func (d *ONNXDetector) Detect(ctx context.Context, img *image.RGBA) (Result, error) {
	if img == nil {
		return Result{}, fmt.Errorf("nil image for ui detection")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	if !d.cfg.DisableCache {
		d.cacheMu.Lock()
		if d.lastFrame != nil && time.Since(d.lastAt) < d.cfg.CacheTTL {
			if frameDiffRatio(d.lastFrame, img, 12) < d.cfg.CacheDiffThresh {
				cp := make([]Detection, len(d.lastDets))
				copy(cp, d.lastDets)
				d.cacheMu.Unlock()
				return Result{Detections: cp, Cached: true}, nil
			}
		}
		d.cacheMu.Unlock()
	}

	start := time.Now()
	d.inferMu.Lock()
	defer d.inferMu.Unlock()

	if d.sess == nil {
		return Result{}, fmt.Errorf("ui detector is closed")
	}

	b := img.Bounds()
	origW, origH := b.Dx(), b.Dy()
	if origW <= 0 || origH <= 0 {
		return Result{}, fmt.Errorf("empty image bounds %dx%d", origW, origH)
	}

	inSize := d.cfg.InputSize
	tensor, scale, padX, padY := prepareLetterbox(img, inSize)
	out, shape, err := d.sess.RunFloat32(tensor, []int64{1, 3, int64(inSize), int64(inSize)})
	if err != nil {
		return Result{}, fmt.Errorf("ui detector inference: %w", err)
	}

	dets := decodeYOLO(out, shape, inSize, origW, origH, scale, padX, padY, d.cfg.ConfThresh, d.cfg.IOUThresh, d.cfg.MaxDetections)

	if !d.cfg.DisableCache {
		d.cacheMu.Lock()
		d.lastFrame = img
		d.lastDets = make([]Detection, len(dets))
		copy(d.lastDets, dets)
		d.lastAt = time.Now()
		d.cacheMu.Unlock()
	}

	return Result{
		ElapsedMs:  time.Since(start).Milliseconds(),
		Detections: dets,
		Cached:     false,
	}, nil
}

// prepareLetterbox resizes img preserving aspect ratio into [1, 3, size, size] RGB [0,1]
// with gray (114/255) padding, matching Ultralytics YOLOv8 / OmniParser preprocessing.
func prepareLetterbox(img *image.RGBA, size int) (data []float32, scale float64, padX, padY int) {
	b := img.Bounds()
	origW, origH := b.Dx(), b.Dy()
	scale = math.Min(float64(size)/float64(origW), float64(size)/float64(origH))
	newW := max(1, int(math.Round(float64(origW)*scale)))
	newH := max(1, int(math.Round(float64(origH)*scale)))
	padX = (size - newW) / 2
	padY = (size - newH) / 2

	plane := size * size
	data = make([]float32, 3*plane)
	const padVal float32 = 114.0 / 255.0
	for i := range data {
		data[i] = padVal
	}

	invScaleX := float64(origW) / float64(newW)
	invScaleY := float64(origH) / float64(newH)

	for y := 0; y < newH; y++ {
		sy := (float64(y)+0.5)*invScaleY - 0.5
		if sy < 0 {
			sy = 0
		}
		if sy > float64(origH-1) {
			sy = float64(origH - 1)
		}
		y0 := int(sy)
		y1 := min(origH-1, y0+1)
		fy := float32(sy - float64(y0))
		wy0 := 1 - fy

		row0 := (b.Min.Y+y0-img.Rect.Min.Y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
		row1 := (b.Min.Y+y1-img.Rect.Min.Y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
		dstRow := (padY + y) * size

		for x := 0; x < newW; x++ {
			sx := (float64(x)+0.5)*invScaleX - 0.5
			if sx < 0 {
				sx = 0
			}
			if sx > float64(origW-1) {
				sx = float64(origW - 1)
			}
			x0 := int(sx)
			x1 := min(origW-1, x0+1)
			fx := float32(sx - float64(x0))
			wx0 := 1 - fx

			p00 := row0 + x0*4
			p01 := row0 + x1*4
			p10 := row1 + x0*4
			p11 := row1 + x1*4

			w00 := wy0 * wx0
			w01 := wy0 * fx
			w10 := fy * wx0
			w11 := fy * fx

			r := (w00*float32(img.Pix[p00+0]) + w01*float32(img.Pix[p01+0]) + w10*float32(img.Pix[p10+0]) + w11*float32(img.Pix[p11+0])) / 255.0
			g := (w00*float32(img.Pix[p00+1]) + w01*float32(img.Pix[p01+1]) + w10*float32(img.Pix[p10+1]) + w11*float32(img.Pix[p11+1])) / 255.0
			bl := (w00*float32(img.Pix[p00+2]) + w01*float32(img.Pix[p01+2]) + w10*float32(img.Pix[p10+2]) + w11*float32(img.Pix[p11+2])) / 255.0

			idx := dstRow + padX + x
			data[idx] = r
			data[plane+idx] = g
			data[2*plane+idx] = bl
		}
	}
	return data, scale, padX, padY
}

// decodeYOLO decodes both Ultralytics YOLOv8/v11 [1, C, N] (channels-first, e.g. [1, 5, 8400])
// and [1, N, C] (boxes-first) layouts, applies coordinate un-letterboxing and NMS.
func decodeYOLO(
	out []float32,
	shape []int64,
	inputSize int,
	origW, origH int,
	scale float64,
	padX, padY int,
	confThresh float32,
	iouThresh float64,
	maxDet int,
) []Detection {
	if len(shape) != 3 || shape[0] < 1 {
		return nil
	}
	d1, d2 := int(shape[1]), int(shape[2])
	if d1 <= 0 || d2 <= 0 || len(out) < d1*d2 {
		return nil
	}

	var cands []Detection
	maxArea := int(float64(origW*origH) * 0.25)

	addBox := func(x0, y0, x1, y1, score float64) {
		// Handle normalized [0..1] outputs if an export scales boxes by inputSize.
		if x1 <= 1.5 && y1 <= 1.5 && x0 >= -0.1 && y0 >= -0.1 {
			x0 *= float64(inputSize)
			y0 *= float64(inputSize)
			x1 *= float64(inputSize)
			y1 *= float64(inputSize)
		}
		ox0 := clampInt(int(math.Floor((x0-float64(padX))/scale)), 0, origW)
		oy0 := clampInt(int(math.Floor((y0-float64(padY))/scale)), 0, origH)
		ox1 := clampInt(int(math.Ceil((x1-float64(padX))/scale)), 0, origW)
		oy1 := clampInt(int(math.Ceil((y1-float64(padY))/scale)), 0, origH)

		bw, bh := ox1-ox0, oy1-oy0
		if bw < 8 || bh < 8 || bw*bh > maxArea {
			return
		}
		kind := "icon"
		if bw > 48 || bh > 44 || float64(bw)/float64(bh) > 1.6 {
			kind = "control"
		}
		cands = append(cands, Detection{
			Box:   image.Rect(ox0, oy0, ox1, oy1),
			Score: score,
			Kind:  kind,
		})
	}

	if d1 >= 5 && (d1 < d2 || d2 < 5) {
		// Channels-first [1, C, N], e.g. [1, 5, 8400]: rows 0..3 = cx, cy, w, h; rows 4..C-1 = class probs.
		numC, numN := d1, d2
		for i := 0; i < numN; i++ {
			bestScore := out[4*numN+i]
			for c := 5; c < numC; c++ {
				if v := out[c*numN+i]; v > bestScore {
					bestScore = v
				}
			}
			if bestScore < confThresh {
				continue
			}
			cx := float64(out[0*numN+i])
			cy := float64(out[1*numN+i])
			bw := float64(out[2*numN+i])
			bh := float64(out[3*numN+i])
			addBox(cx-bw/2, cy-bh/2, cx+bw/2, cy+bh/2, float64(bestScore))
		}
	} else if d2 >= 5 {
		// Boxes-first [1, N, C].
		numN, numC := d1, d2
		// Check whether this is post-NMS [1, N, 6] (x1, y1, x2, y2, score, class_id).
		isXYXY := numC == 6 && numN <= 1000
		for i := 0; i < numN; i++ {
			row := out[i*numC : (i+1)*numC]
			if isXYXY {
				score := row[4]
				if score < confThresh {
					continue
				}
				addBox(float64(row[0]), float64(row[1]), float64(row[2]), float64(row[3]), float64(score))
				continue
			}
			bestScore := row[4]
			for c := 5; c < numC; c++ {
				if row[c] > bestScore {
					bestScore = row[c]
				}
			}
			if bestScore < confThresh {
				continue
			}
			cx, cy, bw, bh := float64(row[0]), float64(row[1]), float64(row[2]), float64(row[3])
			addBox(cx-bw/2, cy-bh/2, cx+bw/2, cy+bh/2, float64(bestScore))
		}
	}

	if len(cands) == 0 {
		return nil
	}

	sort.Slice(cands, func(i, j int) bool {
		return cands[i].Score > cands[j].Score
	})

	selected := make([]Detection, 0, min(len(cands), maxDet))
	for _, c := range cands {
		if len(selected) >= maxDet {
			break
		}
		suppressed := false
		for _, s := range selected {
			if boxIOU(c.Box, s.Box) >= iouThresh {
				suppressed = true
				break
			}
		}
		if !suppressed {
			selected = append(selected, c)
		}
	}
	return selected
}

func boxIOU(a, b image.Rectangle) float64 {
	inter := a.Intersect(b)
	if inter.Empty() {
		return 0
	}
	ia := float64(inter.Dx() * inter.Dy())
	ua := float64(a.Dx()*a.Dy()+b.Dx()*b.Dy()) - ia
	if ua <= 0 {
		return 0
	}
	return ia / ua
}

func frameDiffRatio(a, b *image.RGBA, pixelDelta uint8) float64 {
	if a == nil || b == nil {
		return 1.0
	}
	ab, bb := a.Bounds(), b.Bounds()
	w, h := ab.Dx(), ab.Dy()
	if w <= 0 || h <= 0 || w != bb.Dx() || h != bb.Dy() {
		return 1.0
	}
	step := max(1, w/640)
	delta := int(pixelDelta)
	var total, changed int
	for y := 0; y < h; y += step {
		aRow := y * a.Stride
		bRow := y * b.Stride
		for x := 0; x < w; x += step {
			total++
			ai := aRow + x*4
			bi := bRow + x*4
			if absInt(int(a.Pix[ai+0])-int(b.Pix[bi+0])) >= delta ||
				absInt(int(a.Pix[ai+1])-int(b.Pix[bi+1])) >= delta ||
				absInt(int(a.Pix[ai+2])-int(b.Pix[bi+2])) >= delta {
				changed++
			}
		}
	}
	if total == 0 {
		return 0
	}
	return float64(changed) / float64(total)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
