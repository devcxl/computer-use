package mcpserver

import (
	"context"
	"fmt"
	"image"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"computer-use/internal/action"
	"computer-use/internal/x11"
)

const (
	defaultOCRMaxItems = 40
	maxOCRMaxItems     = 500
)

func resolveOCRMaxItems(v *int) (int, error) {
	if v == nil {
		return defaultOCRMaxItems, nil
	}
	if *v < 0 {
		return 0, fmt.Errorf("ocr_max_items must be >= 0, got %d", *v)
	}
	if *v > maxOCRMaxItems {
		return 0, fmt.Errorf("ocr_max_items must be <= %d, got %d", maxOCRMaxItems, *v)
	}
	return *v, nil
}

func truncateOCREntries(entries []ocrTextEntry, maxItems int) (out []ocrTextEntry, total int, truncated bool) {
	total = len(entries)
	if maxItems > 0 && total > maxItems {
		return entries[:maxItems], total, true
	}
	return entries, total, false
}

func float64Ptr(v float64) *float64 { return &v }

// normalizedWindowCrop returns the active window rectangle normalized to the
// primary monitor, clamped to the monitor bounds.
func normalizedWindowCrop(win x11.WindowInfo, mon x11.Monitor) (nx0, ny0, nx1, ny1 float64, ok bool) {
	if win.Bounds == nil || mon.Width <= 1 || mon.Height <= 1 {
		return 0, 0, 0, 0, false
	}
	x0 := max(win.Bounds.X, mon.X)
	y0 := max(win.Bounds.Y, mon.Y)
	x1 := min(win.Bounds.X+win.Bounds.Width, mon.X+mon.Width)
	y1 := min(win.Bounds.Y+win.Bounds.Height, mon.Y+mon.Height)
	if x1-x0 < 8 || y1-y0 < 8 {
		return 0, 0, 0, 0, false
	}
	return float64(x0-mon.X) / float64(mon.Width),
		float64(y0-mon.Y) / float64(mon.Height),
		float64(x1-mon.X) / float64(mon.Width),
		float64(y1-mon.Y) / float64(mon.Height),
		true
}

func (s *Server) cropFromNormalized(nx0, ny0, nx1, ny1 float64, encW, encH int) (x, y, w, h *float64) {
	switch s.cfg.CoordScale {
	case action.ScalePixel:
		return float64Ptr(nx0 * float64(encW)),
			float64Ptr(ny0 * float64(encH)),
			float64Ptr((nx1 - nx0) * float64(encW)),
			float64Ptr((ny1 - ny0) * float64(encH))
	case action.ScaleNormalized1:
		return float64Ptr(nx0), float64Ptr(ny0), float64Ptr(nx1 - nx0), float64Ptr(ny1 - ny0)
	default: // grid_1000
		return float64Ptr(nx0 * 1000), float64Ptr(ny0 * 1000),
			float64Ptr((nx1 - nx0) * 1000), float64Ptr((ny1 - ny0) * 1000)
	}
}

func resolveStateWindowScope(in StateInput) (bool, error) {
	scope := strings.ToLower(strings.TrimSpace(in.Scope))
	windowOnly := in.WindowOnly != nil && *in.WindowOnly
	switch scope {
	case "", "screen":
		if windowOnly {
			if scope == "screen" {
				return false, fmt.Errorf("scope=screen conflicts with window_only=true")
			}
			return true, nil
		}
		return false, nil
	case "window":
		return true, nil
	default:
		return false, fmt.Errorf("invalid scope %q (want screen or window)", in.Scope)
	}
}

func hasExplicitCropOrZoom(in StateInput) bool {
	return in.ZoomX != nil || in.ZoomY != nil || in.ZoomRadius != nil ||
		in.CropX != nil || in.CropY != nil || in.CropW != nil || in.CropH != nil
}

type resolvedShotOptions struct {
	scope       string // screen | window
	cropX       *float64
	cropY       *float64
	cropW       *float64
	cropH       *float64
	includeOCR  bool
	ocrMaxItems int
}

func (s *Server) resolveScreenshotOptions(in ScreenshotOptions) (resolvedShotOptions, error) {
	scope := strings.ToLower(strings.TrimSpace(in.ScreenshotScope))
	switch scope {
	case "", "screen":
		scope = "screen"
	case "window":
	default:
		return resolvedShotOptions{}, fmt.Errorf("invalid screenshot_scope %q (want screen or window)", in.ScreenshotScope)
	}
	maxItems, err := resolveOCRMaxItems(in.OCRMaxItems)
	if err != nil {
		return resolvedShotOptions{}, err
	}
	hasCrop := in.CropX != nil || in.CropY != nil || in.CropW != nil || in.CropH != nil
	if hasCrop {
		if in.CropX == nil || in.CropY == nil || in.CropW == nil || in.CropH == nil {
			return resolvedShotOptions{}, fmt.Errorf("post-action crop requires all four fields: crop_x, crop_y, crop_w, crop_h")
		}
		if *in.CropW <= 0 || *in.CropH <= 0 {
			return resolvedShotOptions{}, fmt.Errorf("post-action crop_w and crop_h must be positive")
		}
		if scope == "window" {
			return resolvedShotOptions{}, fmt.Errorf("cannot combine screenshot_scope=window with crop_* fields")
		}
	}
	return resolvedShotOptions{
		scope:       scope,
		cropX:       in.CropX,
		cropY:       in.CropY,
		cropW:       in.CropW,
		cropH:       in.CropH,
		includeOCR:  in.IncludeOCR != nil && *in.IncludeOCR,
		ocrMaxItems: maxItems,
	}, nil
}

type postShotResult struct {
	meta         *screenshotMeta
	img          *mcp.ImageContent
	ocr          []ocrTextEntry
	ocrScope     string
	ocrTotal     int
	ocrTruncated bool
}

// buildPostShot renders the final screenshot and optional OCR for action/sequence
// responses, applying window auto-crop or explicit crop_* options.
func (s *Server) buildPostShot(
	ctx context.Context,
	frame *image.RGBA,
	win x11.WindowInfo,
	mon x11.Monitor,
	encW, encH int,
	useGrid, includeImg bool,
	opts resolvedShotOptions,
	tag string,
) (postShotResult, error) {
	var res postShotResult
	if frame == nil {
		return res, nil
	}
	cropX, cropY, cropW, cropH := opts.cropX, opts.cropY, opts.cropW, opts.cropH
	if opts.scope == "window" && cropX == nil {
		if nx0, ny0, nx1, ny1, ok := normalizedWindowCrop(win, mon); ok {
			cropX, cropY, cropW, cropH = s.cropFromNormalized(nx0, ny0, nx1, ny1, encW, encH)
		}
	}
	hasCrop := cropX != nil || cropY != nil || cropW != nil || cropH != nil
	var cropRect image.Rectangle
	if hasCrop {
		cr, err := s.computeCropPixelRect(frame, encW, encH, cropX, cropY, cropW, cropH)
		if err != nil {
			return res, err
		}
		cropRect = cr
	}
	if includeImg {
		meta, ic, err := s.prepareScreenshotWithMarks(frame, mon, useGrid, cropX, cropY, cropW, cropH, nil, tag)
		if err != nil {
			return res, err
		}
		res.meta = meta
		res.img = ic
	}
	if opts.includeOCR {
		var (
			scan ocrScanResult
			err  error
		)
		if hasCrop && !cropRect.Empty() {
			scan, err = s.runOCRInRect(ctx, frame, cropRect, mon, 0)
		} else {
			scan, err = s.runOCR(ctx, frame, mon, win, "window")
		}
		if err != nil {
			return res, err
		}
		entries := s.formatOCRItems(scan, mon, encW, encH)
		out, total, truncated := truncateOCREntries(entries, opts.ocrMaxItems)
		res.ocr = out
		res.ocrScope = scan.Scope
		res.ocrTotal = total
		res.ocrTruncated = truncated
	}
	return res, nil
}
