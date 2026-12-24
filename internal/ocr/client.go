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

	"computer-use/internal/imageutil"
	"computer-use/internal/locate"
)

// Box and Item alias the shared text-matching types so ocr and a11y agree.
type Box = locate.Box
type Item = locate.Item

// Match and its query/result types are shared with a11y through internal/locate.
type (
	Query          = locate.Query
	Candidate      = locate.Candidate
	AmbiguousError = locate.AmbiguousError
	NotFoundError  = locate.NotFoundError
)

const (
	MatchExact    = locate.MatchExact
	MatchContains = locate.MatchContains
)

// Match searches items for the query; see internal/locate.Match.
func Match(items []Item, imgW, imgH int, q Query) (Candidate, []Candidate, error) {
	return locate.Match(items, imgW, imgH, q)
}

// NormalizeText normalizes full-width characters and whitespace; see internal/locate.
func NormalizeText(s string) string { return locate.NormalizeText(s) }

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

	cacheMu   sync.Mutex
	lastThumb *image.RGBA
	lastItems []Item
	lastAt    time.Time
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
		if c.lastThumb != nil && time.Since(c.lastAt) < c.cacheTTL {
			if imageutil.DiffRatio(c.lastThumb, imageutil.Downscale(img, imageutil.DiffThumbMaxSide), 12) < c.cacheDiffThresh {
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
		c.lastThumb = imageutil.Downscale(img, imageutil.DiffThumbMaxSide)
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
