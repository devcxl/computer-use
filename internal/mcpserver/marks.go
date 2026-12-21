package mcpserver

import (
	"context"
	"fmt"
	"image"
	"math"
	"sort"
	"strings"

	"computer-use/internal/x11"
	"golang.org/x/image/draw"
)

// uiMarkEntry describes one clickable/inspectable target (from AT-SPI2, OCR, OmniParser, or visual detection)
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

const patchGridSize = 16

type cachedMark struct {
	entry     uiMarkEntry
	nx        float64
	ny        float64
	windowID  uint32
	hasPatch  bool
	patchRect image.Rectangle
	patch     [patchGridSize * patchGridSize * 3]uint8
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

// capturePatchFingerprint captures a 16x16 RGB fingerprint of a 32x32 pixel area centered at (cx, cy)
// in frame coordinates for <1ms stale-target detection before clicking mark_id.
func capturePatchFingerprint(frame *image.RGBA, cx, cy int) ([patchGridSize * patchGridSize * 3]uint8, image.Rectangle, bool) {
	var out [patchGridSize * patchGridSize * 3]uint8
	if frame == nil {
		return out, image.Rectangle{}, false
	}
	b := frame.Bounds()
	const half = 16
	r := image.Rect(cx-half, cy-half, cx+half, cy+half).Intersect(b)
	if r.Dx() < 8 || r.Dy() < 8 {
		return out, image.Rectangle{}, false
	}
	return samplePatchRect(frame, r), r, true
}

func samplePatchRect(frame *image.RGBA, r image.Rectangle) [patchGridSize * patchGridSize * 3]uint8 {
	var out [patchGridSize * patchGridSize * 3]uint8
	b := frame.Bounds()
	r = r.Intersect(b)
	if r.Empty() {
		return out
	}
	w, h := r.Dx(), r.Dy()
	idx := 0
	for gy := 0; gy < patchGridSize; gy++ {
		sy := r.Min.Y + (gy*h)/patchGridSize
		if sy >= r.Max.Y {
			sy = r.Max.Y - 1
		}
		row := (sy - frame.Rect.Min.Y) * frame.Stride
		for gx := 0; gx < patchGridSize; gx++ {
			sx := r.Min.X + (gx*w)/patchGridSize
			if sx >= r.Max.X {
				sx = r.Max.X - 1
			}
			off := row + (sx-frame.Rect.Min.X)*4
			out[idx+0] = frame.Pix[off+0]
			out[idx+1] = frame.Pix[off+1]
			out[idx+2] = frame.Pix[off+2]
			idx += 3
		}
	}
	return out
}

// isMarkStale verifies whether the active window switched or the local pixel patch around cm
// changed significantly since cm was created (ignoring unrelated clock ticks/cursor blinks).
func isMarkStale(frame *image.RGBA, win x11.WindowInfo, cm cachedMark) (bool, string) {
	if cm.windowID != 0 && win.ID != 0 && win.ID != cm.windowID {
		return true, fmt.Sprintf("active window changed (0x%x -> 0x%x) since mark_id %d was captured", cm.windowID, win.ID, cm.entry.ID)
	}
	if !cm.hasPatch || frame == nil {
		return false, ""
	}
	if !cm.patchRect.In(frame.Bounds()) {
		return false, ""
	}
	cur := samplePatchRect(frame, cm.patchRect)
	const (
		totalPixels = patchGridSize * patchGridSize
		deltaThresh = 20
	)
	changed := 0
	for i := 0; i < len(cur); i += 3 {
		if absInt(int(cur[i+0])-int(cm.patch[i+0])) >= deltaThresh ||
			absInt(int(cur[i+1])-int(cm.patch[i+1])) >= deltaThresh ||
			absInt(int(cur[i+2])-int(cm.patch[i+2])) >= deltaThresh {
			changed++
		}
	}
	ratio := float64(changed) / float64(totalPixels)
	if ratio > 0.22 {
		return true, fmt.Sprintf("target region for mark_id %d changed (local diff=%.2f) since capture; UI may have scrolled or a popup appeared", cm.entry.ID, ratio)
	}
	return false, ""
}

// buildRegionMarks fuses AT-SPI2 interactive controls, native-resolution OCR items, and UI icon/control
// detections (OmniParser ONNX when loaded, otherwise pure-Go visual detector) inside cropRect.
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

	// Source 3: UI icon/control detector — prefer embedded OmniParser ONNX when loaded,
	// falling back cleanly to the pure-Go visual control detector.
	if s.deps.UIDet != nil {
		if detRes, err := s.deps.UIDet.Detect(ctx, sub); err == nil {
			for _, det := range detRes.Detections {
				cb := det.Box.Intersect(sub.Bounds())
				if cb.Dx() < 8 || cb.Dy() < 8 {
					continue
				}
				if overlapsAnyRect(cb, excludeBoxes, 0.40) {
					continue
				}
				combined = append(combined, rawMark{
					kind:    det.Kind,
					cropBox: cb,
				})
				excludeBoxes = append(excludeBoxes, cb)
			}
		}
	} else {
		visuals := x11.DetectVisualControls(sub, excludeBoxes, maxMarks)
		for _, vc := range visuals {
			combined = append(combined, rawMark{
				kind:    vc.Kind,
				cropBox: vc.Box,
			})
		}
	}

	if len(combined) == 0 {
		return nil, nil, nil
	}

	// Order marks: nearest to focusPt for unchanged click recovery, or reading order for zoom/full-screen.
	if focusPt != nil {
		sort.SliceStable(combined, func(i, j int) bool {
			ci := boxCenter(combined[i].cropBox)
			cj := boxCenter(combined[j].cropBox)
			di := math.Hypot(float64(ci.X-focusPt.X), float64(ci.Y-focusPt.Y))
			dj := math.Hypot(float64(cj.X-focusPt.X), float64(cj.Y-focusPt.Y))
			return di < dj
		})
	} else {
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
		frameX := b.Min.X + offX + c.X
		frameY := b.Min.Y + offY + c.Y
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

		nx := max(0.0, min(1.0, float64(offX+c.X)/fw))
		ny := max(0.0, min(1.0, float64(offY+c.Y)/fh))
		patch, patchRect, hasPatch := capturePatchFingerprint(frame, frameX, frameY)

		entries = append(entries, entry)
		overlays = append(overlays, x11.OverlayMark{
			ID:   id,
			Kind: rm.kind,
			Box:  rm.cropBox,
		})
		cache[id] = cachedMark{
			entry:     entry,
			nx:        nx,
			ny:        ny,
			windowID:  win.ID,
			hasPatch:  hasPatch,
			patchRect: patchRect,
			patch:     patch,
		}
	}

	return entries, overlays, cache
}

// buildWindowUIElements queries AT-SPI2 for the entire active window and returns structured UI elements
// (including checked/value states) cached in lastMarks for direct mark_id clicking.
func (s *Server) buildWindowUIElements(
	ctx context.Context,
	frame *image.RGBA,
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
		var (
			patch     [patchGridSize * patchGridSize * 3]uint8
			patchRect image.Rectangle
			hasPatch  bool
		)
		if frame != nil {
			patch, patchRect, hasPatch = capturePatchFingerprint(frame, frame.Bounds().Min.X+(cx-mon.X), frame.Bounds().Min.Y+(cy-mon.Y))
		}
		entries = append(entries, entry)
		cache[id] = cachedMark{
			entry:     entry,
			nx:        nx,
			ny:        ny,
			windowID:  win.ID,
			hasPatch:  hasPatch,
			patchRect: patchRect,
			patch:     patch,
		}
	}
	return entries, cache, nil
}

// detectNearbyTargets scans a 260x180 px patch around a missed click pixel and returns the
// nearest clickable targets (AT-SPI2 + OCR + UI detector) without performing blind clicks.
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

func overlapsAnyRect(r image.Rectangle, list []image.Rectangle, minRatio float64) bool {
	areaR := r.Dx() * r.Dy()
	if areaR <= 0 {
		return true
	}
	for _, o := range list {
		if o.Empty() {
			continue
		}
		inter := r.Intersect(o)
		if inter.Empty() {
			continue
		}
		denom := min(areaR, o.Dx()*o.Dy())
		if denom > 0 && float64(inter.Dx()*inter.Dy())/float64(denom) >= minRatio {
			return true
		}
	}
	return false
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
