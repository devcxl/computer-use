package mcpserver

import (
	"context"
	"fmt"
	"image"
	"math"
	"sort"
	"strings"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/agent"
	"computer-use/internal/imageutil"
	"computer-use/internal/uidet"
	"computer-use/internal/x11"
	"golang.org/x/image/draw"
)

// resolveClickNear locates an unlabeled control/icon/switch/input relative to a text anchor
// (e.g. "无限配额" -> right switch, or "sk-" -> right copy icon) without needing zoom turns.
func (s *Server) resolveClickNear(
	ctx context.Context,
	frame *image.RGBA,
	act action.Action,
	mon x11.Monitor,
	win x11.WindowInfo,
	encW, encH int,
) (locateResult, error) {
	if frame == nil {
		return locateResult{}, fmt.Errorf("nil frame for click_near")
	}

	// Step 1: Locate anchor text using the same OCR (1280 -> 1600 retry) + AT-SPI2 resolver.
	anchorText := *act.Anchor
	anchorAct := action.Action{
		Type:       action.ActClickText,
		Text:       &anchorText,
		MatchMode:  act.MatchMode,
		Scope:      act.Scope,
		Region:     act.Region,
		Occurrence: act.Occurrence,
	}
	anchorRes, err := s.resolveClickText(ctx, frame, anchorAct, mon, win, encW, encH)
	if err != nil {
		return locateResult{}, err
	}
	if !anchorRes.ok() {
		f := anchorRes.Failure
		return locateFail(anchorRes.Info, nil, f.Status, fmt.Sprintf("anchor %q %s: %s", anchorText, f.Status, f.Reason), f.Hint), nil
	}
	anchorInfo := anchorRes.Info
	if anchorInfo == nil || anchorInfo.Box == nil {
		return locateFail(anchorInfo, nil, statusNotFound, fmt.Sprintf("anchor %q returned no bounding box", anchorText), "Try desktop_state with zoom_x/zoom_y."), nil
	}

	// Convert anchor box back to frame pixel coordinates.
	b := frame.Bounds()
	anchorRect := s.coordBoxToFrameRect(*anchorInfo.Box, frame, encW, encH)
	if anchorRect.Empty() {
		return locateFail(anchorInfo, nil, statusNotFound, fmt.Sprintf("invalid anchor bounds for %q", anchorText), ""), nil
	}

	// Determine bounding workspace (active window by default, full screen if scope=screen).
	boundRect := b
	if strings.ToLower(strings.TrimSpace(act.Scope)) != "screen" && win.Bounds != nil && win.Bounds.Width > 0 && win.Bounds.Height > 0 {
		wr := image.Rect(
			b.Min.X+(win.Bounds.X-mon.X),
			b.Min.Y+(win.Bounds.Y-mon.Y),
			b.Min.X+(win.Bounds.X-mon.X)+win.Bounds.Width,
			b.Min.Y+(win.Bounds.Y-mon.Y)+win.Bounds.Height,
		).Intersect(b)
		if wr.Dx() >= 32 && wr.Dy() >= 32 {
			boundRect = wr
		}
	}

	// Step 2: Build directional search strip relative to anchorRect.
	strip := buildDirectionalStrip(anchorRect, boundRect, act.Direction)
	if strip.Dx() < 12 || strip.Dy() < 12 {
		return locateFail(anchorInfo, nil, statusNotFound,
			fmt.Sprintf("no room %s of anchor %q", act.Direction, anchorText),
			"Try another direction (right/left/below/above) or use zoom_x/zoom_y."), nil
	}

	// Step 3: Detect clickable controls inside strip (AT-SPI2 + OmniParser ONNX or pure-Go visual detector).
	sub := image.NewRGBA(image.Rect(0, 0, strip.Dx(), strip.Dy()))
	draw.Copy(sub, image.Point{}, frame, strip, draw.Src, nil)

	offX := strip.Min.X - b.Min.X
	offY := strip.Min.Y - b.Min.Y
	screenStrip := image.Rect(mon.X+offX, mon.Y+offY, mon.X+offX+strip.Dx(), mon.Y+offY+strip.Dy())
	anchorLocal := anchorRect.Sub(strip.Min)

	type nearCand struct {
		kind    string
		role    string
		text    string
		value   string
		checked *bool
		focused bool
		cropBox image.Rectangle
		dist    float64
	}
	var cands []nearCand
	var excludeBoxes []image.Rectangle
	if !anchorLocal.Empty() {
		excludeBoxes = append(excludeBoxes, anchorLocal)
	}

	// Source 1: AT-SPI2 interactive controls overlapping the directional strip.
	if s.deps.A11y != nil {
		if elems, aErr := s.deps.A11y.QueryWindow(ctx, win, screenStrip); aErr == nil {
			for _, e := range elems {
				if e.Disabled {
					continue
				}
				cb := e.Box.Sub(screenStrip.Min).Intersect(sub.Bounds())
				if cb.Dx() < 6 || cb.Dy() < 6 {
					continue
				}
				if !anchorLocal.Empty() && imageutil.OverlapsAny(cb, []image.Rectangle{anchorLocal}, 0.50) {
					continue
				}
				if cb.Dx()*cb.Dy() > (strip.Dx()*strip.Dy()*3)/4 {
					continue
				}
				cands = append(cands, nearCand{
					kind:    "a11y",
					role:    e.Role,
					text:    e.Label(),
					value:   e.Value,
					checked: e.Checked,
					focused: e.Focused,
					cropBox: cb,
					dist:    directionalDistance(anchorRect, cb.Add(strip.Min), act.Direction),
				})
				excludeBoxes = append(excludeBoxes, cb)
			}
		}
	}

	// Source 2: OmniParser ONNX UI detector (when installed) or pure-Go visual control detector.
	if s.deps.UIDet != nil {
		if detRes, dErr := s.deps.UIDet.Detect(ctx, sub); dErr == nil {
			for _, det := range detRes.Detections {
				cb := det.Box.Intersect(sub.Bounds())
				if cb.Dx() < 8 || cb.Dy() < 8 {
					continue
				}
				if imageutil.OverlapsAny(cb, excludeBoxes, 0.35) {
					continue
				}
				cands = append(cands, nearCand{
					kind:    det.Kind,
					cropBox: cb,
					dist:    directionalDistance(anchorRect, cb.Add(strip.Min), act.Direction),
				})
				excludeBoxes = append(excludeBoxes, cb)
			}
		}
	} else {
		visuals := uidet.DetectVisualControls(sub, excludeBoxes, 20)
		for _, vc := range visuals {
			cands = append(cands, nearCand{
				kind:    vc.Kind,
				cropBox: vc.Box,
				dist:    directionalDistance(anchorRect, vc.Box.Add(strip.Min), act.Direction),
			})
		}
	}

	// Filter by requested kind.
	filtered := make([]nearCand, 0, len(cands))
	for _, c := range cands {
		if matchesNearKind(c.kind, c.role, c.cropBox, act.Kind) {
			filtered = append(filtered, c)
		}
	}

	sort.SliceStable(filtered, func(i, j int) bool {
		return filtered[i].dist < filtered[j].dist
	})

	// Cache all strip candidates as marks so if index is out of range (or caller inspects), mark_id works immediately.
	fw := float64(max(1, b.Dx()-1))
	fh := float64(max(1, b.Dy()-1))
	stripEntries := make([]uiTarget, 0, min(len(filtered), 8))
	stripCache := make(map[int]cachedTarget, min(len(filtered), 8))
	for i, c := range filtered {
		if i >= 8 {
			break
		}
		id := i + 1
		ctr := boxCenter(c.cropBox)
		absX := mon.X + offX + ctr.X
		absY := mon.Y + offY + ctr.Y
		wb := &x11.WindowBounds{
			X:      mon.X + offX + c.cropBox.Min.X,
			Y:      mon.Y + offY + c.cropBox.Min.Y,
			Width:  c.cropBox.Dx(),
			Height: c.cropBox.Dy(),
		}
		bm := s.formatWindowBounds(wb, mon, encW, encH)
		var boxMeta windowBoundsMeta
		if bm != nil {
			boxMeta = *bm
		}
		entry := uiTarget{
			ID:      id,
			Kind:    c.kind,
			Role:    c.role,
			Text:    c.text,
			Value:   c.value,
			Checked: c.checked,
			Focused: c.focused,
			Center:  s.formatCursor(absX, absY, mon, encW, encH),
			Box:     boxMeta,
		}
		nx := max(0.0, min(1.0, float64(offX+ctr.X)/fw))
		ny := max(0.0, min(1.0, float64(offY+ctr.Y)/fh))
		patch, patchRect, hasPatch := capturePatchFingerprint(frame, b.Min.X+offX+ctr.X, b.Min.Y+offY+ctr.Y)
		stripEntries = append(stripEntries, entry)
		stripCache[id] = cachedTarget{
			entry:     entry,
			nx:        nx,
			ny:        ny,
			windowID:  win.ID,
			hasPatch:  hasPatch,
			patchRect: patchRect,
			patch:     patch,
		}
	}

	idx := 0
	if act.Index != nil {
		idx = *act.Index
	}
	if len(filtered) == 0 || idx >= len(filtered) {
		if len(stripCache) > 0 {
			s.targets.SetAll(stripCache)
		}
		return locateFail(anchorInfo, stripEntries, statusNotFound,
			fmt.Sprintf("found %d %s control(s) %s of anchor %q (wanted index %d)", len(filtered), act.Kind, act.Direction, anchorText, idx),
			"Check nearby_targets or call desktop_state with zoom_x/zoom_y centered near the anchor."), nil
	}

	picked := filtered[idx]
	ctr := boxCenter(picked.cropBox)
	nx := max(0.0, min(1.0, float64(offX+ctr.X)/fw))
	ny := max(0.0, min(1.0, float64(offY+ctr.Y)/fh))
	if act.OffsetX != nil {
		nx += *act.OffsetX
	}
	if act.OffsetY != nil {
		ny += *act.OffsetY
	}
	nx = max(0.0, min(1.0, nx))
	ny = max(0.0, min(1.0, ny))

	clickType := action.ActClick
	switch act.Button {
	case "double":
		clickType = action.ActDoubleClick
	case "right":
		clickType = action.ActRightClick
	}
	resolved := action.Action{
		Type:   clickType,
		X:      &nx,
		Y:      &ny,
		Reason: act.Reason,
	}

	px, py := action.NormToScreen(nx, ny, mon.X, mon.Y, mon.Width, mon.Height)
	finalCenter := s.formatCursor(px, py, mon, encW, encH)
	wb := &x11.WindowBounds{
		X:      mon.X + offX + picked.cropBox.Min.X,
		Y:      mon.Y + offY + picked.cropBox.Min.Y,
		Width:  picked.cropBox.Dx(),
		Height: picked.cropBox.Dy(),
	}
	bm := s.formatWindowBounds(wb, mon, encW, encH)
	info := &ocrLocateInfo{
		MatchedText: fmt.Sprintf("%s -> %s[%d] (%s)", anchorInfo.MatchedText, act.Direction, idx, picked.kind),
		Score:       anchorInfo.Score,
		Center:      &finalCenter,
		Box:         bm,
		Scope:       anchorInfo.Scope,
	}
	return locateResult{Action: resolved, Info: info, TargetLabel: picked.text}, nil
}

func buildDirectionalStrip(anchor, bound image.Rectangle, direction string) image.Rectangle {
	ah := max(16, anchor.Dy())
	aw := max(24, anchor.Dx())
	bw := max(1, bound.Dx())
	bh := max(1, bound.Dy())

	switch direction {
	case "left":
		padY := max(24, ah*12/10)
		spanX := max(360, bw*45/100)
		return image.Rect(anchor.Min.X-spanX, anchor.Min.Y-padY, anchor.Min.X-2, anchor.Max.Y+padY).Intersect(bound)
	case "below":
		padX := max(32, aw/2)
		spanY := max(200, bh*25/100)
		return image.Rect(anchor.Min.X-padX, anchor.Max.Y+2, anchor.Max.X+max(240, aw*2), anchor.Max.Y+spanY).Intersect(bound)
	case "above":
		padX := max(32, aw/2)
		spanY := max(200, bh*25/100)
		return image.Rect(anchor.Min.X-padX, anchor.Min.Y-spanY, anchor.Max.X+max(240, aw*2), anchor.Min.Y-2).Intersect(bound)
	default: // "right"
		padY := max(24, ah*12/10)
		spanX := max(420, bw*45/100)
		return image.Rect(anchor.Max.X+2, anchor.Min.Y-padY, anchor.Max.X+spanX, anchor.Max.Y+padY).Intersect(bound)
	}
}

func directionalDistance(anchor, target image.Rectangle, direction string) float64 {
	ac := boxCenter(anchor)
	tc := boxCenter(target)
	switch direction {
	case "left":
		dx := math.Max(0, float64(anchor.Min.X-target.Max.X))
		dy := math.Abs(float64(tc.Y - ac.Y))
		return dx + 1.5*dy
	case "below":
		dy := math.Max(0, float64(target.Min.Y-anchor.Max.Y))
		dx := math.Abs(float64(tc.X - ac.X))
		return dy + 0.8*dx
	case "above":
		dy := math.Max(0, float64(anchor.Min.Y-target.Max.Y))
		dx := math.Abs(float64(tc.X - ac.X))
		return dy + 0.8*dx
	default: // "right"
		dx := math.Max(0, float64(target.Min.X-anchor.Max.X))
		dy := math.Abs(float64(tc.Y - ac.Y))
		return dx + 1.5*dy
	}
}

func matchesNearKind(kind, role string, box image.Rectangle, want string) bool {
	switch want {
	case "", "any":
		return true
	case "a11y":
		return kind == "a11y"
	case "icon":
		return kind == "icon" || (kind == "a11y" && (role == "button" || role == "menuitem"))
	case "control":
		return kind == "control" || kind == "icon" || kind == "a11y"
	case "input":
		if kind == "a11y" {
			return role == "textbox" || role == "password" || role == "combobox" || role == "spinbox"
		}
		aspect := float64(box.Dx()) / float64(max(1, box.Dy()))
		return kind == "control" && aspect >= 2.0
	default:
		return true
	}
}

func (s *Server) coordBoxToFrameRect(bm windowBoundsMeta, frame *image.RGBA, encW, encH int) image.Rectangle {
	nx0, ny0, err1 := s.toNormalized(bm.X, bm.Y, encW, encH)
	nx1, ny1, err2 := s.toNormalized(bm.X+bm.Width, bm.Y+bm.Height, encW, encH)
	if err1 != nil || err2 != nil {
		return image.Rectangle{}
	}
	b := frame.Bounds()
	w, h := float64(b.Dx()), float64(b.Dy())
	x0 := b.Min.X + int(math.Floor(max(0.0, min(1.0, nx0))*w))
	y0 := b.Min.Y + int(math.Floor(max(0.0, min(1.0, ny0))*h))
	x1 := b.Min.X + int(math.Ceil(max(0.0, min(1.0, nx1))*w))
	y1 := b.Min.Y + int(math.Ceil(max(0.0, min(1.0, ny1))*h))
	if x1 <= x0 {
		x1 = min(b.Max.X, x0+1)
	}
	if y1 <= y0 {
		y1 = min(b.Max.Y, y0+1)
	}
	return image.Rect(x0, y0, x1, y1).Intersect(b)
}

// executeWaitForChange polls until the screen or active window changes (and briefly settles),
// yielding immediately if the user physically moves the mouse (takeover).
func (s *Server) executeWaitForChange(
	ctx context.Context,
	initialFrame *image.RGBA,
	act action.Action,
	mon x11.Monitor,
	initialWin x11.WindowInfo,
	botCursor *image.Point,
) (changed bool, takeoverReason string, lastFrame *image.RGBA, lastWin x11.WindowInfo, elapsedMs int64, err error) {
	start := time.Now()
	timeout := time.Duration(action.DefaultWaitForTextMs) * time.Millisecond
	if act.TimeoutMs != nil && *act.TimeoutMs > 0 {
		timeout = time.Duration(*act.TimeoutMs) * time.Millisecond
	}
	deadline := start.Add(timeout)

	curFrame := initialFrame
	curWin := initialWin

	for time.Now().Before(deadline) {
		step := 100 * time.Millisecond
		if rem := time.Until(deadline); rem < step {
			step = rem
		}
		tm := time.NewTimer(step)
		select {
		case <-ctx.Done():
			tm.Stop()
			return false, "", curFrame, curWin, time.Since(start).Milliseconds(), ctx.Err()
		case <-tm.C:
		}

		if botCursor != nil && s.cfg.TakeoverThresh > 0 {
			if cx, cy, cerr := s.deps.Env.CursorPos(); cerr == nil {
				if reason := checkTakeoverDelta(cx, cy, *botCursor, s.cfg.TakeoverThresh); reason != "" {
					return false, reason, curFrame, curWin, time.Since(start).Milliseconds(), nil
				}
			}
		}

		f, ferr := s.deps.Env.CapturePrimary()
		if ferr != nil {
			return false, "", curFrame, curWin, time.Since(start).Milliseconds(), ferr
		}
		w, _ := s.deps.Env.ActiveWindow()
		curFrame = f
		curWin = w

		winChanged := agent.WindowChanged(initialWin, w)
		if winChanged || agent.DiffRatioRects(initialFrame, curFrame, 12) >= 0.005 {
			// Brief settle capture so caller doesn't see a half-painted frame.
			tm2 := time.NewTimer(120 * time.Millisecond)
			select {
			case <-ctx.Done():
				tm2.Stop()
				return false, "", curFrame, curWin, time.Since(start).Milliseconds(), ctx.Err()
			case <-tm2.C:
			}
			if sf, serr := s.deps.Env.CapturePrimary(); serr == nil {
				curFrame = sf
			}
			if sw, serr := s.deps.Env.ActiveWindow(); serr == nil {
				curWin = sw
			}
			return true, "", curFrame, curWin, time.Since(start).Milliseconds(), nil
		}
	}

	return false, "", curFrame, curWin, time.Since(start).Milliseconds(), nil
}

func checkTakeoverDelta(curX, curY int, expected image.Point, thresh int) string {
	if thresh <= 0 {
		return ""
	}
	dist := math.Hypot(float64(curX-expected.X), float64(curY-expected.Y))
	if dist > float64(thresh) {
		return fmt.Sprintf("user moved pointer %.0fpx away from automated position (%d,%d) to (%d,%d); yielding control",
			dist, expected.X, expected.Y, curX, curY)
	}
	return ""
}
