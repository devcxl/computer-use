package ocr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Box represents a bounding box in pixels relative to the image passed to Recognize.
type Box struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// Item represents one recognized text span.
type Item struct {
	Text  string  `json:"text"`
	Score float64 `json:"score"`
	Box   Box     `json:"box"`
}

// Result holds all recognized items for a frame.
type Result struct {
	ElapsedMs int64  `json:"elapsed_ms"`
	Items     []Item `json:"items"`
	Cached    bool   `json:"cached,omitempty"`
}

// Recognizer abstracts local or mock OCR backends.
type Recognizer interface {
	Recognize(ctx context.Context, img *image.RGBA) (Result, error)
}

// ClientConfig configures the HTTP OCR sidecar client.
type ClientConfig struct {
	Endpoint        string        // e.g. http://127.0.0.1:18640
	Timeout         time.Duration // Default 5s
	MinScore        float64       // Default 0.65
	CacheDiffThresh float64       // Default 0.001 (0.1% pixel diff reuses cached OCR)
	CacheTTL        time.Duration // Default 30s
	DisableCache    bool
}

// HTTPClient calls a local RapidOCR HTTP sidecar and caches results using DiffRatio.
type HTTPClient struct {
	endpoint        string
	minScore        float64
	cacheDiffThresh float64
	cacheTTL        time.Duration
	disableCache    bool
	httpClient      *http.Client

	cacheMu    sync.Mutex
	lastFrame  *image.RGBA
	lastItems  []Item
	lastAt     time.Time
}

// NewHTTPClient creates a validated OCR HTTPClient.
func NewHTTPClient(cfg ClientConfig) (*HTTPClient, error) {
	ep := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if ep == "" {
		return nil, fmt.Errorf("ocr endpoint is required")
	}
	if !strings.HasSuffix(ep, "/ocr") {
		ep += "/ocr"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	if cfg.MinScore <= 0 {
		cfg.MinScore = 0.65
	}
	if cfg.CacheDiffThresh <= 0 {
		cfg.CacheDiffThresh = 0.001
	}
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = 30 * time.Second
	}

	return &HTTPClient{
		endpoint:        ep,
		minScore:        cfg.MinScore,
		cacheDiffThresh: cfg.CacheDiffThresh,
		cacheTTL:        cfg.CacheTTL,
		disableCache:    cfg.DisableCache,
		httpClient:      &http.Client{Timeout: cfg.Timeout},
	}, nil
}

var _ Recognizer = (*HTTPClient)(nil)

// Recognize runs OCR on img, reusing cached items if the frame changed less than CacheDiffThresh.
func (c *HTTPClient) Recognize(ctx context.Context, img *image.RGBA) (Result, error) {
	if img == nil {
		return Result{}, fmt.Errorf("nil image for ocr")
	}

	if !c.disableCache {
		c.cacheMu.Lock()
		if c.lastFrame != nil && time.Since(c.lastAt) < c.cacheTTL {
			if frameDiffRatio(c.lastFrame, img, 12) < c.cacheDiffThresh {
				items := make([]Item, len(c.lastItems))
				copy(items, c.lastItems)
				c.cacheMu.Unlock()
				return Result{Items: items, Cached: true}, nil
			}
		}
		c.cacheMu.Unlock()
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		return Result{}, fmt.Errorf("encode ocr image: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, &buf)
	if err != nil {
		return Result{}, fmt.Errorf("build ocr request: %w", err)
	}
	req.Header.Set("Content-Type", "image/jpeg")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("ocr sidecar request (%s): %w", c.endpoint, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return Result{}, fmt.Errorf("read ocr response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Result{}, fmt.Errorf("ocr sidecar status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var raw struct {
		ElapsedMs int64  `json:"elapsed_ms"`
		Items     []Item `json:"items"`
		Error     string `json:"error,omitempty"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Result{}, fmt.Errorf("decode ocr response: %w", err)
	}
	if raw.Error != "" {
		return Result{}, fmt.Errorf("ocr sidecar error: %s", raw.Error)
	}

	filtered := make([]Item, 0, len(raw.Items))
	for _, it := range raw.Items {
		if strings.TrimSpace(it.Text) == "" || it.Score < c.minScore {
			continue
		}
		if it.Box.Width <= 0 || it.Box.Height <= 0 {
			continue
		}
		filtered = append(filtered, it)
	}

	if !c.disableCache {
		c.cacheMu.Lock()
		c.lastFrame = img
		c.lastItems = make([]Item, len(filtered))
		copy(c.lastItems, filtered)
		c.lastAt = time.Now()
		c.cacheMu.Unlock()
	}

	return Result{
		ElapsedMs: raw.ElapsedMs,
		Items:     filtered,
		Cached:    false,
	}, nil
}

// frameDiffRatio computes subsampled RGB diff ratio to tolerate minor flicker/cursor noise in OCR cache.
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

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
