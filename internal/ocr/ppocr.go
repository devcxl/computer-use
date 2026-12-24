package ocr

import (
	"context"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"computer-use/internal/imageutil"
	"computer-use/internal/ort"
)

// PPOCRConfig configures the embedded ONNX Runtime PP-OCRv4 engine.
type PPOCRConfig struct {
	ModelDir        string        // Directory containing det.onnx, rec.onnx, dict.txt (default: DefaultModelDir())
	DetPath         string        // Optional explicit path to det.onnx
	RecPath         string        // Optional explicit path to rec.onnx
	DictPath        string        // Optional explicit path to dict.txt
	UseCUDA         bool          // Attempt CUDA execution provider first (falls back to CPU cleanly)
	MinScore        float64       // Minimum recognition confidence [0..1] (default: 0.60)
	DetLimitSide    int           // Max side length for detection resize (default: 1280)
	DetThresh       float32       // Pixel probability threshold for DBNet binarization (default: 0.3)
	DetBoxThresh    float32       // Mean box probability threshold (default: 0.5)
	UnclipRatio     float64       // DBNet unclip expansion ratio (default: 1.6)
	RecBatchSize    int           // Recognition batch size (default: 16)
	IntraThreads    int           // CPU intra-op threads (default: 4)
	CacheDiffThresh float64       // Frame diff threshold for reusing cached OCR (default: 0.001)
	CacheTTL        time.Duration // Maximum cache age (default: 30s)
	DisableCache    bool
}

// DefaultPPOCRConfig returns sensible defaults for desktop UI OCR.
func DefaultPPOCRConfig() PPOCRConfig {
	return PPOCRConfig{
		ModelDir:        DefaultModelDir(),
		UseCUDA:         true,
		MinScore:        0.60,
		DetLimitSide:    1280,
		DetThresh:       0.3,
		DetBoxThresh:    0.5,
		UnclipRatio:     1.6,
		RecBatchSize:    16,
		IntraThreads:    4,
		CacheDiffThresh: 0.001,
		CacheTTL:        30 * time.Second,
	}
}

// PPOCREngine runs PP-OCRv4 (Det + Rec) directly in-process via ONNX Runtime.
type PPOCREngine struct {
	cfg     PPOCRConfig
	detSess *ort.Session
	recSess *ort.Session
	dict    []string

	inferMu sync.Mutex

	cacheMu   sync.Mutex
	lastThumb *image.RGBA
	lastItems []Item
	lastAt    time.Time
}

var _ Recognizer = (*PPOCREngine)(nil)

// EmbeddedSupported reports whether this binary was built with CGo ONNX Runtime support.
func EmbeddedSupported() bool {
	return ort.Supported()
}

// NewPPOCREngine loads det.onnx, rec.onnx, and dict.txt and prepares ONNX Runtime sessions.
func NewPPOCREngine(cfg PPOCRConfig) (*PPOCREngine, error) {
	def := DefaultPPOCRConfig()
	if strings.TrimSpace(cfg.ModelDir) == "" {
		cfg.ModelDir = def.ModelDir
	}
	if strings.TrimSpace(cfg.DetPath) == "" {
		cfg.DetPath = filepath.Join(cfg.ModelDir, ModelDetFile)
	}
	if strings.TrimSpace(cfg.RecPath) == "" {
		cfg.RecPath = filepath.Join(cfg.ModelDir, ModelRecFile)
	}
	if strings.TrimSpace(cfg.DictPath) == "" {
		cfg.DictPath = filepath.Join(cfg.ModelDir, ModelDictFile)
	}
	if cfg.MinScore <= 0 {
		cfg.MinScore = def.MinScore
	}
	if cfg.DetLimitSide == 0 {
		cfg.DetLimitSide = def.DetLimitSide
	}
	if cfg.DetThresh <= 0 {
		cfg.DetThresh = def.DetThresh
	}
	if cfg.DetBoxThresh <= 0 {
		cfg.DetBoxThresh = def.DetBoxThresh
	}
	if cfg.UnclipRatio <= 0 {
		cfg.UnclipRatio = def.UnclipRatio
	}
	if cfg.RecBatchSize <= 0 {
		cfg.RecBatchSize = def.RecBatchSize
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

	dict, err := loadDict(cfg.DictPath)
	if err != nil {
		return nil, fmt.Errorf("load ocr dict: %w", err)
	}

	detSess, err := ort.NewSession(cfg.DetPath, cfg.UseCUDA, cfg.IntraThreads)
	if err != nil {
		return nil, fmt.Errorf("load ocr det model: %w", err)
	}

	recSess, err := ort.NewSession(cfg.RecPath, cfg.UseCUDA, cfg.IntraThreads)
	if err != nil {
		_ = detSess.Close()
		return nil, fmt.Errorf("load ocr rec model: %w", err)
	}

	return &PPOCREngine{
		cfg:     cfg,
		detSess: detSess,
		recSess: recSess,
		dict:    dict,
	}, nil
}

// UsingCUDA reports whether both Det and Rec sessions are running on CUDA.
func (e *PPOCREngine) UsingCUDA() bool {
	e.inferMu.Lock()
	defer e.inferMu.Unlock()
	return e.detSess != nil && e.recSess != nil && e.detSess.UsingCUDA() && e.recSess.UsingCUDA()
}

// Close releases underlying ONNX Runtime sessions.
func (e *PPOCREngine) Close() error {
	e.inferMu.Lock()
	defer e.inferMu.Unlock()
	var err1, err2 error
	if e.detSess != nil {
		err1 = e.detSess.Close()
		e.detSess = nil
	}
	if e.recSess != nil {
		err2 = e.recSess.Close()
		e.recSess = nil
	}
	if err1 != nil {
		return err1
	}
	return err2
}

// Recognize detects and recognizes text regions in img using the configured DetLimitSide.
func (e *PPOCREngine) Recognize(ctx context.Context, img *image.RGBA) (Result, error) {
	return e.recognize(ctx, img, e.cfg.DetLimitSide, !e.cfg.DisableCache)
}

// RecognizeWithLimit runs OCR with an explicit detection side-length limit (e.g. 1600 for
// dense 2K pages or 0 for native 1:1 cropped regions) bypassing the default-resolution cache.
func (e *PPOCREngine) RecognizeWithLimit(ctx context.Context, img *image.RGBA, limitSide int) (Result, error) {
	return e.recognize(ctx, img, limitSide, false)
}

func (e *PPOCREngine) recognize(ctx context.Context, img *image.RGBA, limitSide int, useCache bool) (Result, error) {
	if img == nil {
		return Result{}, fmt.Errorf("nil image for ocr")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	if useCache {
		e.cacheMu.Lock()
		if e.lastThumb != nil && time.Since(e.lastAt) < e.cfg.CacheTTL {
			if imageutil.DiffRatio(e.lastThumb, imageutil.Downscale(img, imageutil.DiffThumbMaxSide), 12) < e.cfg.CacheDiffThresh {
				items := make([]Item, len(e.lastItems))
				copy(items, e.lastItems)
				e.cacheMu.Unlock()
				return Result{Items: items, Cached: true}, nil
			}
		}
		e.cacheMu.Unlock()
	}

	start := time.Now()
	e.inferMu.Lock()
	defer e.inferMu.Unlock()

	if e.detSess == nil || e.recSess == nil {
		return Result{}, fmt.Errorf("ocr engine is closed")
	}

	b := img.Bounds()
	origW, origH := b.Dx(), b.Dy()
	if origW <= 0 || origH <= 0 {
		return Result{}, fmt.Errorf("empty image bounds %dx%d", origW, origH)
	}

	detTensor, detW, detH := prepareDetInput(img, limitSide)
	detOut, detShape, err := e.detSess.RunFloat32(detTensor, []int64{1, 3, int64(detH), int64(detW)})
	if err != nil {
		return Result{}, fmt.Errorf("ocr det inference: %w", err)
	}
	outH, outW := detH, detW
	if len(detShape) == 4 && detShape[2] > 0 && detShape[3] > 0 {
		outH = int(detShape[2])
		outW = int(detShape[3])
	}
	if len(detOut) < outH*outW {
		return Result{}, fmt.Errorf("unexpected det output length %d for %dx%d", len(detOut), outW, outH)
	}

	boxes := extractDBBoxes(detOut[:outH*outW], outW, outH, origW, origH, e.cfg.DetThresh, e.cfg.DetBoxThresh, e.cfg.UnclipRatio)
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	items, err := e.recognizeBoxes(ctx, img, boxes)
	if err != nil {
		return Result{}, err
	}

	sortItemsReadingOrder(items)

	if useCache {
		e.cacheMu.Lock()
		e.lastThumb = imageutil.Downscale(img, imageutil.DiffThumbMaxSide)
		e.lastItems = make([]Item, len(items))
		copy(e.lastItems, items)
		e.lastAt = time.Now()
		e.cacheMu.Unlock()
	}

	return Result{
		ElapsedMs: time.Since(start).Milliseconds(),
		Items:     items,
		Cached:    false,
	}, nil
}

// prepareDetInput resizes img to 32-aligned dimensions (capped at limitSide) and produces
// a NCHW [1, 3, H, W] BGR float32 tensor normalized with PaddleOCR DBNet mean/std.
func prepareDetInput(img *image.RGBA, limitSide int) ([]float32, int, int) {
	b := img.Bounds()
	origW, origH := b.Dx(), b.Dy()

	ratio := 1.0
	maxSide := origW
	if origH > maxSide {
		maxSide = origH
	}
	switch {
	case limitSide < 0:
		// Native resolution: no downscale and no small-image upscale.
	case limitSide > 0 && maxSide > limitSide:
		ratio = float64(limitSide) / float64(maxSide)
	case maxSide < 480:
		// Slightly upscale small cropped regions (e.g. zoom/nearby patches) so 10-12px form text stays crisp for DBNet.
		ratio = math.Min(1.5, 640.0/float64(maxSide))
	}

	detW := roundTo32(float64(origW) * ratio)
	detH := roundTo32(float64(origH) * ratio)

	plane := detW * detH
	data := make([]float32, 3*plane)

	// PaddleOCR DBNet applies ImageNet mean/std directly to OpenCV BGR channels.
	const (
		mean0 = 0.485
		mean1 = 0.456
		mean2 = 0.406
		invS0 = 1.0 / 0.229
		invS1 = 1.0 / 0.224
		invS2 = 1.0 / 0.225
	)

	scaleX := float64(origW) / float64(detW)
	scaleY := float64(origH) / float64(detH)

	for y := 0; y < detH; y++ {
		sy := (float64(y)+0.5)*scaleY - 0.5
		if sy < 0 {
			sy = 0
		}
		if sy > float64(origH-1) {
			sy = float64(origH - 1)
		}
		y0 := int(sy)
		y1 := y0 + 1
		if y1 >= origH {
			y1 = origH - 1
		}
		fy := float32(sy - float64(y0))
		wy0 := 1 - fy

		row0 := y0 * img.Stride
		row1 := y1 * img.Stride
		dstRow := y * detW

		for x := 0; x < detW; x++ {
			sx := (float64(x)+0.5)*scaleX - 0.5
			if sx < 0 {
				sx = 0
			}
			if sx > float64(origW-1) {
				sx = float64(origW - 1)
			}
			x0 := int(sx)
			x1 := x0 + 1
			if x1 >= origW {
				x1 = origW - 1
			}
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

			idx := dstRow + x
			data[idx] = (bl - mean0) * invS0
			data[plane+idx] = (g - mean1) * invS1
			data[2*plane+idx] = (r - mean2) * invS2
		}
	}
	return data, detW, detH
}

func roundTo32(v float64) int {
	n := int(math.Round(v/32.0)) * 32
	if n < 32 {
		return 32
	}
	return n
}

// extractDBBoxes extracts horizontal text boxes from a DBNet probability map using
// pure-Go connected components and DBNet area/perimeter unclip expansion.
func extractDBBoxes(prob []float32, w, h, origW, origH int, thresh, boxThresh float32, unclipRatio float64) []Box {
	n := w * h
	visited := make([]uint8, n)
	queue := make([]int, 0, 256)

	scaleX := float64(origW) / float64(w)
	scaleY := float64(origH) / float64(h)

	var boxes []Box

	for start := 0; start < n; start++ {
		if visited[start] != 0 || prob[start] <= thresh {
			continue
		}
		visited[start] = 1
		queue = queue[:0]
		queue = append(queue, start)

		sx := start % w
		sy := start / w
		minX, maxX := sx, sx
		minY, maxY := sy, sy

		for head := 0; head < len(queue); head++ {
			cur := queue[head]
			cx := cur % w
			cy := cur / w

			if cx < minX {
				minX = cx
			}
			if cx > maxX {
				maxX = cx
			}
			if cy < minY {
				minY = cy
			}
			if cy > maxY {
				maxY = cy
			}

			// 4-connected BFS avoids merging diagonally touching UI text lines.
			if cx > 0 {
				nb := cur - 1
				if visited[nb] == 0 && prob[nb] > thresh {
					visited[nb] = 1
					queue = append(queue, nb)
				}
			}
			if cx+1 < w {
				nb := cur + 1
				if visited[nb] == 0 && prob[nb] > thresh {
					visited[nb] = 1
					queue = append(queue, nb)
				}
			}
			if cy > 0 {
				nb := cur - w
				if visited[nb] == 0 && prob[nb] > thresh {
					visited[nb] = 1
					queue = append(queue, nb)
				}
			}
			if cy+1 < h {
				nb := cur + w
				if visited[nb] == 0 && prob[nb] > thresh {
					visited[nb] = 1
					queue = append(queue, nb)
				}
			}
		}

		bw := maxX - minX + 1
		bh := maxY - minY + 1
		if bw < 3 || bh < 3 {
			continue
		}

		// Compute mean probability over the component pixels only (DBNet box_score_fast).
		var sum float64
		for _, idx := range queue {
			sum += float64(prob[idx])
		}
		score := float32(sum / float64(len(queue)))
		if score < boxThresh {
			continue
		}

		// DBNet unclip: expand each side by d = (area * unclipRatio) / perimeter.
		area := float64(bw * bh)
		perimeter := 2.0 * float64(bw+bh)
		d := area * unclipRatio / perimeter

		ex0 := math.Max(0, float64(minX)-d)
		ey0 := math.Max(0, float64(minY)-d)
		ex1 := math.Min(float64(w), float64(maxX+1)+d)
		ey1 := math.Min(float64(h), float64(maxY+1)+d)

		ox0 := imageutil.ClampInt(int(math.Floor(ex0*scaleX)), 0, origW)
		oy0 := imageutil.ClampInt(int(math.Floor(ey0*scaleY)), 0, origH)
		ox1 := imageutil.ClampInt(int(math.Ceil(ex1*scaleX)), 0, origW)
		oy1 := imageutil.ClampInt(int(math.Ceil(ey1*scaleY)), 0, origH)

		if ox1-ox0 < 4 || oy1-oy0 < 4 {
			continue
		}
		boxes = append(boxes, Box{
			X:      ox0,
			Y:      oy0,
			Width:  ox1 - ox0,
			Height: oy1 - oy0,
		})
	}
	return boxes
}

type recJob struct {
	box     Box
	targetW int
}

const (
	recInputH = 48
	recMinW   = 16
	recMaxW   = 1280
)

func (e *PPOCREngine) recognizeBoxes(ctx context.Context, img *image.RGBA, boxes []Box) ([]Item, error) {
	if len(boxes) == 0 {
		return nil, nil
	}

	jobs := make([]recJob, 0, len(boxes))
	for _, bx := range boxes {
		if bx.Width <= 0 || bx.Height <= 0 {
			continue
		}
		tw := int(math.Ceil(float64(bx.Width) * float64(recInputH) / float64(bx.Height)))
		if tw < recMinW {
			tw = recMinW
		}
		if tw > recMaxW {
			tw = recMaxW
		}
		jobs = append(jobs, recJob{box: bx, targetW: tw})
	}

	// Sort by target width so each batch shares minimal zero-padding.
	sort.Slice(jobs, func(i, j int) bool {
		return jobs[i].targetW < jobs[j].targetW
	})

	batchSize := e.cfg.RecBatchSize
	items := make([]Item, 0, len(jobs))

	for start := 0; start < len(jobs); start += batchSize {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := start + batchSize
		if end > len(jobs) {
			end = len(jobs)
		}
		batch := jobs[start:end]
		bs := len(batch)

		// Pad batch width to widest crop (rounded up to multiple of 8, min 320 for small crops or exact maxW).
		maxW := batch[bs-1].targetW
		if maxW < 32 {
			maxW = 32
		}
		if rem := maxW % 8; rem != 0 {
			maxW += 8 - rem
		}

		plane := recInputH * maxW
		sampleStride := 3 * plane
		tensor := make([]float32, bs*sampleStride)

		for bi, job := range batch {
			fillRecSample(tensor[bi*sampleStride:(bi+1)*sampleStride], img, job.box, job.targetW, maxW)
		}

		out, shape, err := e.recSess.RunFloat32(tensor, []int64{int64(bs), 3, recInputH, int64(maxW)})
		if err != nil {
			return nil, fmt.Errorf("ocr rec inference: %w", err)
		}
		if len(shape) != 3 || int(shape[0]) != bs {
			return nil, fmt.Errorf("unexpected rec output shape %v (batch=%d)", shape, bs)
		}
		timeSteps := int(shape[1])
		numClasses := int(shape[2])
		if len(out) < bs*timeSteps*numClasses {
			return nil, fmt.Errorf("truncated rec output: got %d floats, want %d", len(out), bs*timeSteps*numClasses)
		}

		for bi, job := range batch {
			off := bi * timeSteps * numClasses
			text, score := decodeCTC(out[off:off+timeSteps*numClasses], timeSteps, numClasses, e.dict)
			text = strings.TrimSpace(text)
			if text == "" || score < e.cfg.MinScore {
				continue
			}
			items = append(items, Item{
				Text:  text,
				Score: score,
				Box:   job.box,
			})
		}
	}

	return items, nil
}

// fillRecSample crops box from img, resizes it to (targetW x 48) via bilinear sampling,
// normalizes BGR channels to [-1, 1], and right-pads remaining columns up to batchMaxW with 0.
func fillRecSample(dst []float32, img *image.RGBA, box Box, targetW, batchMaxW int) {
	plane := recInputH * batchMaxW
	srcW := box.Width
	srcH := box.Height
	b := img.Bounds()
	imgW, imgH := b.Dx(), b.Dy()

	scaleX := float64(srcW) / float64(targetW)
	scaleY := float64(srcH) / float64(recInputH)

	for y := 0; y < recInputH; y++ {
		sy := (float64(y)+0.5)*scaleY - 0.5
		if sy < 0 {
			sy = 0
		}
		if sy > float64(srcH-1) {
			sy = float64(srcH - 1)
		}
		y0 := int(sy)
		y1 := y0 + 1
		if y1 >= srcH {
			y1 = srcH - 1
		}
		fy := float32(sy - float64(y0))
		wy0 := 1 - fy

		iy0 := imageutil.ClampInt(box.Y+y0, 0, imgH-1)
		iy1 := imageutil.ClampInt(box.Y+y1, 0, imgH-1)
		row0 := iy0 * img.Stride
		row1 := iy1 * img.Stride
		dstRow := y * batchMaxW

		for x := 0; x < targetW; x++ {
			sx := (float64(x)+0.5)*scaleX - 0.5
			if sx < 0 {
				sx = 0
			}
			if sx > float64(srcW-1) {
				sx = float64(srcW - 1)
			}
			x0 := int(sx)
			x1 := x0 + 1
			if x1 >= srcW {
				x1 = srcW - 1
			}
			fx := float32(sx - float64(x0))
			wx0 := 1 - fx

			ix0 := imageutil.ClampInt(box.X+x0, 0, imgW-1)
			ix1 := imageutil.ClampInt(box.X+x1, 0, imgW-1)

			p00 := row0 + ix0*4
			p01 := row0 + ix1*4
			p10 := row1 + ix0*4
			p11 := row1 + ix1*4

			w00 := wy0 * wx0
			w01 := wy0 * fx
			w10 := fy * wx0
			w11 := fy * fx

			r := (w00*float32(img.Pix[p00+0]) + w01*float32(img.Pix[p01+0]) + w10*float32(img.Pix[p10+0]) + w11*float32(img.Pix[p11+0])) / 255.0
			g := (w00*float32(img.Pix[p00+1]) + w01*float32(img.Pix[p01+1]) + w10*float32(img.Pix[p10+1]) + w11*float32(img.Pix[p11+1])) / 255.0
			bl := (w00*float32(img.Pix[p00+2]) + w01*float32(img.Pix[p01+2]) + w10*float32(img.Pix[p10+2]) + w11*float32(img.Pix[p11+2])) / 255.0

			idx := dstRow + x
			dst[idx] = bl*2.0 - 1.0
			dst[plane+idx] = g*2.0 - 1.0
			dst[2*plane+idx] = r*2.0 - 1.0
		}
	}
}

// decodeCTC performs greedy CTC decoding over a [T, C] probability or logit matrix.
// Index 0 is the CTC blank token; 1..len(dict) map to dict[idx-1]; len(dict)+1 maps to space.
func decodeCTC(scores []float32, timeSteps, numClasses int, dict []string) (string, float64) {
	if timeSteps <= 0 || numClasses <= 0 {
		return "", 0
	}

	var sb strings.Builder
	var probSum float64
	var charCount int
	prevIdx := -1

	for t := 0; t < timeSteps; t++ {
		row := scores[t*numClasses : (t+1)*numClasses]
		bestIdx := 0
		bestVal := row[0]
		minVal := row[0]
		for c := 1; c < numClasses; c++ {
			v := row[c]
			if v > bestVal {
				bestVal = v
				bestIdx = c
			}
			if v < minVal {
				minVal = v
			}
		}

		if bestIdx == 0 {
			prevIdx = 0
			continue
		}
		if bestIdx == prevIdx {
			continue
		}
		prevIdx = bestIdx

		prob := float64(bestVal)
		// If the model emitted raw logits rather than softmax probabilities, convert bestVal via softmax.
		if bestVal > 1.001 || minVal < -0.001 {
			var denom float64
			for c := 0; c < numClasses; c++ {
				denom += math.Exp(float64(row[c] - bestVal))
			}
			if denom > 0 {
				prob = 1.0 / denom
			}
		}

		dictIdx := bestIdx - 1
		if dictIdx >= 0 && dictIdx < len(dict) {
			sb.WriteString(dict[dictIdx])
			probSum += prob
			charCount++
		} else if dictIdx == len(dict) {
			// PP-OCRv4 use_space_char=true places space right after ppocr_keys_v1.txt entries.
			sb.WriteByte(' ')
			probSum += prob
			charCount++
		}
	}

	if charCount == 0 {
		return "", 0
	}
	return sb.String(), probSum / float64(charCount)
}

func loadDict(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	// Strip only trailing empty line caused by final newline.
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("dictionary file %q is empty", path)
	}
	return lines, nil
}

func sortItemsReadingOrder(items []Item) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i].Box, items[j].Box
		lineTol := a.Height
		if b.Height > lineTol {
			lineTol = b.Height
		}
		lineTol /= 2
		if lineTol < 8 {
			lineTol = 8
		}
		if imageutil.AbsInt(a.Y-b.Y) <= lineTol {
			return a.X < b.X
		}
		return a.Y < b.Y
	})
}
