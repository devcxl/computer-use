package mcpserver

import (
	"context"
	"image"
	"math"
	"sort"
	"strings"

	"computer-use/internal/x11"
	"golang.org/x/image/draw"
)

// uiMarkEntry describes one clickable/inspectable target (from AT-SPI2, OCR, or visual icon detection)
// projected into coord_scale with a short integer ID for direct mark_id clicking.
type uiMarkEntry struct {
	ID      int              `json:"id"`
	Kind    string           `json:"kind"` // "a11y" | "text" | "icon" | "control"
	Role    string           `json:"role,omitempty"`
	Text    string           `json:"text,omitempty"`
	Value   string           `json:"value,omitempty"`
	Checked *bool            `json:"checked,omitempty"`
	Focused bool             `json:"focused,omitempty"`
	Center  cursorMeta       `json:"center"`
	Box     windowBoundsMeta `json:"box"`
}

type cachedMark struct {
	entry uiMarkEntry
	nx    float64
	ny    float64
}

type rawMark struct {
	kind    string
	role    string
	text    string
	value   string
	checked *bool
	focused bool
	// cropBox is in pixel coordinates relative to cropRect.Min.
	cropBox image.Rectangle
}

// buildRegionMarks fuses AT-SPI2 interactive controls, native-resolution OCR items, and pure-Go
// visual icon/switch detections inside cropRect (in primary-monitor frame pixel coordinates).
// If focusPt is non-nil (in crop-relative coords), marks are ranked nearest-first; otherwise reading order.
func (s *Server) buildRegionMarks(
	ctx context.Context,
	frame *image.RGBA,
	cropRect image.Rectangle,
	mon x11.Monitor,
	win x11.WindowInfo,
	encW, encH int,
	existingOCR *ocrScanResult,
	focusPt *image.Point,
	maxMarks int,
) ([]uiMarkEntry, []x11.OverlayMark, map[int]cachedMark) {
	if frame == nil || cropRect.Empty() {
		return nil, nil, nil
	}
	if maxMarks <= 0 {
		maxMarks = 28
	}

	b := frame.Bounds()
	clamped := cropRect.Intersect(b)
	if clamped.Dx() < 16 || clamped.Dy() < 16 {
		return nil, nil, nil
	}

	sub := image.NewRGBA(image.Rect(0, 0, clamped.Dx(), clamped.Dy()))
	draw.Copy(sub, image.Point{}, frame, clamped, draw.Src, nil)

	offX := clamped.Min.X - b.Min.X
	offY := clamped.Min.Y - b.Min.Y
	screenClip := image.Rect(
		mon.X+offX,
		mon.Y+offY,
		mon.X+offX+clamped.Dx(),
		mon.Y+offY+clamped.Dy(),
	)

	var combined []rawMark
	var excludeBoxes []image.Rectangle

	// Source 1: AT-SPI2 interactive controls overlapping this region.
	if s.deps.A11y != nil {
		if elems, err := s.deps.A11y.QueryWindow(ctx, win, screenClip); err == nil {
			for _, e := range elems {
				if e.Disabled {
					continue
				}
				cb := e.Box.Sub(screenClip.Min).Intersect(sub.Bounds())
				if cb.Dx() < 6 || cb.Dy() < 6 {
					continue
				}
				// Skip giant container frames that cover most of the crop.
				if cb.Dx()*cb.Dy() > (sub.Bounds().Dx()*sub.Bounds().Dy()*3)/5 {
					continue
				}
				combined = append(combined, rawMark{
					kind:    "a11y",
					role:    e.Role,
					text:    e.Label(),
					value:   e.Value,
					checked: e.Checked,
					focused: e.Focused,
					cropBox: cb,
				})
				excludeBoxes = append(excludeBoxes, cb)
			}
		}
	}

	// Source 2: Native-resolution OCR text inside the cropped region.
	var ocrScan *ocrScanResult
	if existingOCR != nil && existingOCR.Scope == "crop" &&
		existingOCR.OffX == offX && existingOCR.OffY == offY {
		ocrScan = existingOCR
	} else if s.deps.OCR != nil {
		if scan, err := s.runOCRInRect(ctx, frame, clamped, mon, 0); err == nil {
			ocrScan = &scan
		}
	}
	if ocrScan != nil {
		for _, it := range ocrScan.Items {
			cb := image.Rect(it.Box.X, it.Box.Y, it.Box.X+it.Box.Width, it.Box.Y+it.Box.Height).Intersect(sub.Bounds())
			if cb.Dx() < 4 || cb.Dy() < 4 {
				continue
			}
			// If an AT-SPI2 mark already covers this exact box, enrich its empty label rather than duplicating.
			if idx := findOverlappingRawMark(combined, cb, 0.50); idx >= 0 {
				if combined[idx].text == "" {
					combined[idx].text = it.Text
				}
				excludeBoxes = append(excludeBoxes, cb)
				continue
			}
			combined = append(combined, rawMark{
				kind:    "text",
				text:    it.Text,
				cropBox: cb,
			})
			excludeBoxes = append(excludeBoxes, cb)
		}
	}

	// Source 3: Pure-Go visual detector for unlabeled icon buttons, toggle switches, checkboxes.
	visuals := x11.DetectVisualControls(sub, excludeBoxes, maxMarks)
	for _, vc := range visuals {
		combined = append(combined, rawMark{
			kind:    vc.Kind,
			cropBox: vc.Box,
		})
	}

	if len(combined) == 0 {
		return nil, nil, nil
	}

	// Order marks: nearest to focusPt for unchanged click recovery, or reading order for zoom.
	if focusPt != nil {
		sort.SliceStable(combined, func(i, j int) bool {
			ci := boxCenter(combined[i].cropBox)
			cj := boxCenter(combined[j].cropBox)
			di := math.Hypot(float64(ci.X-focusPt.X), float64(ci.Y-focusPt.Y))
			dj := math.Hypot(float64(cj.X-focusPt.X), float64(cj.Y-focusPt.Y))
			return di < dj
		})
	} else {
		// Prioritize a11y/text/visuals near center if exceeding maxMarks, then sort top-to-bottom left-to-right.
		if len(combined) > maxMarks {
			cx, cy := float64(sub.Bounds().Dx())/2.0, float64(sub.Bounds().Dy())/2.0
			sort.SliceStable(combined, func(i, j int) bool {
				pi := markPriority(combined[i].kind)
				pj := markPriority(combined[j].kind)
				if pi != pj {
					return pi > pj
				}
				ci := boxCenter(combined[i].cropBox)
				cj := boxCenter(combined[j].cropBox)
				return math.Hypot(float64(ci.X)-cx, float64(ci.Y)-cy) < math.Hypot(float64(cj.X)-cx, float64(cj.Y)-cy)
			})
			combined = combined[:maxMarks]
		}
		sort.SliceStable(combined, func(i, j int) bool {
			a, b := combined[i].cropBox, combined[j].cropBox
			tol := max(8, max(a.Dy(), b.Dy())/2)
			if absInt(a.Min.Y-b.Min.Y) <= tol {
				return a.Min.X < b.Min.X
			}
			return a.Min.Y < b.Min.Y
		})
	}

	if len(combined) > maxMarks {
		combined = combined[:maxMarks]
	}

	fw := float64(max(1, b.Dx()-1))
	fh := float64(max(1, b.Dy()-1))

	entries := make([]uiMarkEntry, 0, len(combined))
	overlays := make([]x11.OverlayMark, 0, len(combined))
	cache := make(map[int]cachedMark, len(combined))

	for i, rm := range combined {
		id := i + 1
		c := boxCenter(rm.cropBox)
		absX := mon.X + offX + c.X
		absY := mon.Y + offY + c.Y
		wb := &x11.WindowBounds{
			X:      mon.X + offX + rm.cropBox.Min.X,
			Y:      mon.Y + offY + rm.cropBox.Min.Y,
			Width:  rm.cropBox.Dx(),
			Height: rm.cropBox.Dy(),
		}
		bm := s.formatWindowBounds(wb, mon, encW, encH)
		var boxMeta windowBoundsMeta
		if bm != nil {
			boxMeta = *bm
		}

		entry := uiMarkEntry{
			ID:      id,
			Kind:    rm.kind,
			Role:    rm.role,
			Text:    rm.text,
			Value:   rm.value,
			Checked: rm.checked,
			Focused: rm.focused,
			Center:  s.formatCursor(absX, absY, mon, encW, encH),
			Box:     boxMeta,
		}

		nx := float64(offX+c.X) / fw
		ny := float64(offY+c.Y) / fh
		nx = max(0.0, min(1.0, nx))
		ny = max(0.0, min(1.0, ny))

		entries = append(entries, entry)
		overlays = append(overlays, x11.OverlayMark{
			ID:   id,
			Kind: rm.kind,
			Box:  rm.cropBox,
		})
		cache[id] = cachedMark{
			entry: entry,
			nx:    nx,
			ny:    ny,
		}
	}

	return entries, overlays, cache
}

// buildWindowUIElements queries AT-SPI2 for the entire active window and returns structured UI elements
// (including checked/value states) cached in lastMarks for direct mark_id clicking.
func (s *Server) buildWindowUIElements(
	ctx context.Context,
	mon x11.Monitor,
	win x11.WindowInfo,
	encW, encH int,
) ([]uiMarkEntry, map[int]cachedMark, error) {
	if s.deps.A11y == nil {
		return nil, nil, nil
	}
	elems, err := s.deps.A11y.QueryWindow(ctx, win, image.Rectangle{})
	if err != nil {
		return nil, nil, err
	}
	if len(elems) == 0 {
		return nil, nil, nil
	}

	fw := float64(max(1, mon.Width-1))
	fh := float64(max(1, mon.Height-1))
	entries := make([]uiMarkEntry, 0, len(elems))
	cache := make(map[int]cachedMark, len(elems))

	for i, e := range elems {
		id := i + 1
		cx, cy := e.Center()
		wb := &x11.WindowBounds{
			X:      e.Box.Min.X,
			Y:      e.Box.Min.Y,
			Width:  e.Box.Dx(),
			Height: e.Box.Dy(),
		}
		bm := s.formatWindowBounds(wb, mon, encW, encH)
		var boxMeta windowBoundsMeta
		if bm != nil {
			boxMeta = *bm
		}
		entry := uiMarkEntry{
			ID:      id,
			Kind:    "a11y",
			Role:    e.Role,
			Text:    e.Label(),
			Value:   e.Value,
			Checked: e.Checked,
			Focused: e.Focused,
			Center:  s.formatCursor(cx, cy, mon, encW, encH),
			Box:     boxMeta,
		}
		nx := max(0.0, min(1.0, float64(cx-mon.X)/fw))
		ny := max(0.0, min(1.0, float64(cy-mon.Y)/fh))
		entries = append(entries, entry)
		cache[id] = cachedMark{entry: entry, nx: nx, ny: ny}
	}
	return entries, cache, nil
}

// detectNearbyTargets scans a 260x180 px patch around a missed click pixel and returns the
// nearest clickable targets (AT-SPI2 + OCR + visual icons) without performing blind clicks.
func (s *Server) detectNearbyTargets(
	ctx context.Context,
	frame *image.RGBA,
	clickMonX, clickMonY int,
	mon x11.Monitor,
	win x11.WindowInfo,
	encW, encH int,
) []uiMarkEntry {
	if frame == nil {
		return nil
	}
	b := frame.Bounds()
	const halfW, halfH = 130, 90
	x0 := max(b.Min.X, b.Min.X+clickMonX-halfW)
	y0 := max(b.Min.Y, b.Min.Y+clickMonY-halfH)
	x1 := min(b.Max.X, b.Min.X+clickMonX+halfW)
	y1 := min(b.Max.Y, b.Min.Y+clickMonY+halfH)
	patch := image.Rect(x0, y0, x1, y1)
	if patch.Dx() < 24 || patch.Dy() < 24 {
		return nil
	}

	focus := image.Pt(b.Min.X+clickMonX-patch.Min.X, b.Min.Y+clickMonY-patch.Min.Y)
	entries, _, cache := s.buildRegionMarks(ctx, frame, patch, mon, win, encW, encH, nil, &focus, 8)
	if len(cache) > 0 {
		s.lastMarks = cache
	}
	return entries
}

func scaleOverlayMarks(marks []x11.OverlayMark, srcW, srcH, dstW, dstH int) []x11.OverlayMark {
	if len(marks) == 0 || srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 {
		return nil
	}
	sx := float64(dstW) / float64(srcW)
	sy := float64(dstH) / float64(srcH)
	out := make([]x11.OverlayMark, len(marks))
	for i, m := range marks {
		out[i] = x11.OverlayMark{
			ID:   m.ID,
			Kind: m.Kind,
			Box: image.Rect(
				int(math.Round(float64(m.Box.Min.X)*sx)),
				int(math.Round(float64(m.Box.Min.Y)*sy)),
				int(math.Round(float64(m.Box.Max.X)*sx)),
				int(math.Round(float64(m.Box.Max.Y)*sy)),
			),
		}
	}
	return out
}

func findOverlappingRawMark(list []rawMark, r image.Rectangle, minRatio float64) int {
	areaR := r.Dx() * r.Dy()
	if areaR <= 0 {
		return -1
	}
	for i, m := range list {
		inter := r.Intersect(m.cropBox)
		if inter.Empty() {
			continue
		}
		denom := min(areaR, m.cropBox.Dx()*m.cropBox.Dy())
		if denom > 0 && float64(inter.Dx()*inter.Dy())/float64(denom) >= minRatio {
			return i
		}
	}
	return -1
}

func markPriority(kind string) int {
	switch kind {
	case "a11y":
		return 3
	case "text":
		return 2
	default:
		return 1
	}
}

func boxCenter(r image.Rectangle) image.Point {
	return image.Pt((r.Min.X+r.Max.X)/2, (r.Min.Y+r.Max.Y)/2)
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func truncateClipboard(s string, maxBytes int) string {
	s = strings.TrimRight(s, "\x00")
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes] + "...(truncated)"
}
