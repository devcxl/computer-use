package mcpserver

import (
	"context"
	"fmt"
	"image"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"computer-use/internal/x11"
)

func truncateClipboard(s string, maxBytes int) string {
	s = strings.TrimRight(s, "\x00")
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes] + "...(truncated)"
}

func (s *Server) handleState(ctx context.Context, _ *mcp.CallToolRequest, in StateInput) (*mcp.CallToolResult, any, error) {
	start := time.Now()
	if err := s.acquireExec(ctx); err != nil {
		return nil, nil, err
	}
	defer s.releaseExec()

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	halted, haltReason := s.IsHalted()
	mon := s.deps.Env.PrimaryMonitor()
	encW, encH := x11.ScaledSize(mon.Width, mon.Height, s.cfg.MaxImageDim)

	includeImg := true
	if in.IncludeScreenshot != nil {
		includeImg = *in.IncludeScreenshot
	}
	includeOCR := in.IncludeOCR != nil && *in.IncludeOCR
	includeUI := in.IncludeUI != nil && *in.IncludeUI
	includeClipboard := in.IncludeClipboard != nil && *in.IncludeClipboard
	useGrid := s.cfg.GridOverlay
	if in.Grid != nil {
		useGrid = *in.Grid
	}

	windowScope, err := resolveStateWindowScope(in)
	if err != nil {
		return nil, nil, err
	}
	if windowScope && hasExplicitCropOrZoom(in) {
		return nil, nil, fmt.Errorf("cannot combine scope=window/window_only with zoom_* or crop_*")
	}
	ocrMaxItems, err := resolveOCRMaxItems(in.OCRMaxItems)
	if err != nil {
		return nil, nil, err
	}

	var cropX, cropY, cropW, cropH *float64
	if !windowScope {
		// Resolve optional centered zoom into crop_x/y/w/h before capturing.
		cropX, cropY, cropW, cropH, err = s.resolveCropOrZoom(in, encW, encH)
		if err != nil {
			return nil, nil, err
		}
	}
	hasCrop := cropX != nil || cropY != nil || cropW != nil || cropH != nil

	// Auto-enable Set-of-Mark numbered badges on zoomed/cropped views (or full-screen if AutoMarks is configured).
	includeMarks := hasCrop || s.cfg.AutoMarks
	if in.IncludeMarks != nil {
		includeMarks = *in.IncludeMarks
	}
	wantWindowMarks := windowScope && (in.IncludeMarks == nil || *in.IncludeMarks)

	// Run independent X11 queries concurrently (xgb.Conn is goroutine-safe).
	var (
		cx, cy    int
		cursorErr error
		win       x11.WindowInfo
		winErr    error
		frame     *image.RGBA
		capErr    error
		wg        sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		cx, cy, cursorErr = s.deps.Env.CursorPos()
	}()
	go func() {
		defer wg.Done()
		win, winErr = s.deps.Env.ActiveWindow()
	}()
	if includeImg || includeOCR || includeMarks || wantWindowMarks || includeUI {
		wg.Add(1)
		go func() {
			defer wg.Done()
			frame, capErr = s.deps.Env.CapturePrimary()
		}()
	}
	wg.Wait()

	if cursorErr != nil {
		return nil, nil, fmt.Errorf("query cursor: %w", cursorErr)
	}
	if winErr != nil {
		s.deps.Logger.Warn("active window query failed", "err", winErr)
	}
	if capErr != nil {
		return nil, nil, fmt.Errorf("capture screen: %w", capErr)
	}

	if windowScope && frame != nil {
		nx0, ny0, nx1, ny1, ok := normalizedWindowCrop(win, mon)
		if !ok {
			return nil, nil, fmt.Errorf("active window has no usable bounds for scope=window")
		}
		cropX, cropY, cropW, cropH = s.cropFromNormalized(nx0, ny0, nx1, ny1, encW, encH)
		hasCrop = true
		if in.IncludeMarks == nil {
			includeMarks = true
		}
	}

	payload := statePayload{
		Halted:             halted,
		HaltReason:         haltReason,
		CoordScale:         string(s.cfg.CoordScale),
		Monitor:            mon,
		Cursor:             s.formatCursor(cx, cy, mon, encW, encH),
		ActiveWindow:       win,
		ActiveWindowBounds: s.formatWindowBounds(win.Bounds, mon, encW, encH),
	}

	// Resolve pixel crop rect in frame coordinates when zoom/crop is active.
	var cropRect image.Rectangle
	if hasCrop && frame != nil {
		cr, cerr := s.computeCropPixelRect(frame, encW, encH, cropX, cropY, cropW, cropH)
		if cerr != nil {
			return nil, nil, cerr
		}
		cropRect = cr
	}

	var cropOCRScan *ocrScanResult
	if includeOCR {
		var (
			scan ocrScanResult
			oerr error
		)
		if hasCrop && !cropRect.Empty() {
			// Run native-resolution OCR on the zoomed/cropped region instead of downscaled full screen.
			scan, oerr = s.runOCRInRect(ctx, frame, cropRect, mon, 0)
			if oerr == nil {
				cropOCRScan = &scan
			}
		} else {
			scan, oerr = s.runOCR(ctx, frame, mon, win, in.OCRScope)
		}
		if oerr != nil {
			return nil, nil, oerr
		}
		entries := s.formatOCRItems(scan, mon, encW, encH)
		out, total, truncated := truncateOCREntries(entries, ocrMaxItems)
		payload.OCR = out
		payload.OCRScope = scan.Scope
		payload.OCRTotal = total
		payload.OCRTruncated = truncated
	}

	var overlayMarks []x11.OverlayBadge
	targetCache := make(map[int]cachedTarget)
	markCount := 0
	if includeMarks && frame != nil {
		targetRect := frame.Bounds()
		maxM := 45
		if hasCrop && !cropRect.Empty() {
			targetRect = cropRect
			maxM = 28
		}
		entries, overlays, cache := s.buildRegionTargets(ctx, frame, targetRect, mon, win, encW, encH, cropOCRScan, nil, maxM)
		if len(entries) > 0 {
			payload.Marks = entries
			overlayMarks = overlays
			for id, ct := range cache {
				targetCache[id] = ct
			}
			markCount = len(entries)
		}
	}

	if includeUI {
		uiElems, uiCache, uerr := s.buildWindowUIElements(ctx, frame, mon, win, encW, encH, markCount)
		if uerr != nil {
			s.deps.Logger.Warn("AT-SPI2 UI query failed", "err", uerr)
		} else if len(uiElems) > 0 {
			payload.UIElements = uiElems
			for id, ct := range uiCache {
				targetCache[id] = ct
			}
		}
	}
	// A state call that asked for targets always replaces the cached namespace, even
	// when the new result is empty, so stale mark_id values cannot be clicked later.
	if includeMarks || includeUI {
		s.targets.SetAll(targetCache)
	}

	if includeClipboard {
		if s.deps.Clipboard == nil {
			return nil, nil, fmt.Errorf("clipboard reader is not configured in this server")
		}
		clipText, _, cerr := s.deps.Clipboard.Read(ctx)
		if cerr != nil {
			return nil, nil, fmt.Errorf("read clipboard: %w", cerr)
		}
		trunc := truncateClipboard(clipText, 8192)
		payload.Clipboard = &trunc
	}

	var imgContent *mcp.ImageContent
	if includeImg {
		meta, ic, err := s.prepareScreenshotWithMarks(frame, mon, useGrid, cropX, cropY, cropW, cropH, overlayMarks, "state")
		if err != nil {
			return nil, nil, err
		}
		payload.Screenshot = meta
		imgContent = ic
	}

	s.writeAudit("desktop_state", in, payload, start)
	return buildToolResult(payload, imgContent, false), nil, nil
}
