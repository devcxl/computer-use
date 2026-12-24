package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"time"

	"computer-use/internal/a11y"
	"computer-use/internal/action"
	"computer-use/internal/agent"
	"computer-use/internal/locate"
	"computer-use/internal/ocr"
	"computer-use/internal/x11"
	"golang.org/x/image/draw"
)

// ocrTextEntry is a compact OCR detection item projected into the configured coord_scale.
type ocrTextEntry struct {
	Text   string           `json:"text"`
	Score  float64          `json:"score"`
	Center cursorMeta       `json:"center"`
	Box    windowBoundsMeta `json:"box"`
}

// ocrLocateInfo summarizes the OCR match (or ambiguity candidates) for click_text / wait_for_text.
type ocrLocateInfo struct {
	MatchedText string            `json:"matched_text,omitempty"`
	Score       float64           `json:"score,omitempty"`
	Center      *cursorMeta       `json:"center,omitempty"`
	Box         *windowBoundsMeta `json:"box,omitempty"`
	Scope       string            `json:"scope"`
	Cached      bool              `json:"cached,omitempty"`
	Candidates  []ocrTextEntry    `json:"candidates,omitempty"`
}

// ocrScanResult holds OCR detections translated into primary-monitor pixel coordinates.
// locateFailure is the user-facing failure detail of a semantic locate attempt.
type locateFailure struct {
	Status string // statusAmbiguous | statusNotFound
	Reason string
	Hint   string
}

// locateResult is the outcome of resolving a semantic action (text or near)
// into a concrete coordinate action. Info/Nearby are returned even on failure
// so callers can attach them to the payload.
type locateResult struct {
	Action      action.Action
	Info        *ocrLocateInfo
	Nearby      []uiTarget
	Failure     *locateFailure
	TargetLabel string // actual matched/candidate label for post-resolution safety gating
}

func (r locateResult) ok() bool { return r.Failure == nil }

func locateFail(info *ocrLocateInfo, nearby []uiTarget, status, reason, hint string) locateResult {
	return locateResult{Info: info, Nearby: nearby, Failure: &locateFailure{Status: status, Reason: reason, Hint: hint}}
}

type ocrScanResult struct {
	Items  []ocr.Item
	Scope  string
	Cached bool
	ImgW   int
	ImgH   int
	OffX   int
	OffY   int
}

type limitRecognizer interface {
	RecognizeWithLimit(ctx context.Context, img *image.RGBA, limitSide int) (ocr.Result, error)
}

func (s *Server) runOCR(ctx context.Context, frame *image.RGBA, mon x11.Monitor, win x11.WindowInfo, scope string) (ocrScanResult, error) {
	return s.runOCRWithLimit(ctx, frame, mon, win, scope, -1)
}

func (s *Server) runOCRWithLimit(ctx context.Context, frame *image.RGBA, mon x11.Monitor, win x11.WindowInfo, scope string, limitSide int) (ocrScanResult, error) {
	if s.deps.OCR == nil {
		return ocrScanResult{}, fmt.Errorf("OCR is not enabled (run 'computer-use ocr-init' once and restart MCP, or pass -ocr-url)")
	}
	if frame == nil {
		return ocrScanResult{}, fmt.Errorf("nil frame for OCR")
	}

	effScope := strings.ToLower(strings.TrimSpace(scope))
	if effScope == "" {
		effScope = "window"
	}

	b := frame.Bounds()
	fullW, fullH := b.Dx(), b.Dy()
	targetImg := frame
	offX, offY := 0, 0

	// Prefer cropping to the active window bounds to double OCR speed and avoid matching other windows.
	if effScope == "window" && win.Bounds != nil && mon.Width > 0 && mon.Height > 0 {
		rx0 := max(0, win.Bounds.X-mon.X)
		ry0 := max(0, win.Bounds.Y-mon.Y)
		rx1 := min(fullW, win.Bounds.X+win.Bounds.Width-mon.X)
		ry1 := min(fullH, win.Bounds.Y+win.Bounds.Height-mon.Y)
		if rx1-rx0 >= 32 && ry1-ry0 >= 32 && (rx0 > 0 || ry0 > 0 || rx1 < fullW || ry1 < fullH) {
			subRect := image.Rect(b.Min.X+rx0, b.Min.Y+ry0, b.Min.X+rx1, b.Min.Y+ry1)
			sub := image.NewRGBA(image.Rect(0, 0, subRect.Dx(), subRect.Dy()))
			draw.Copy(sub, image.Point{}, frame, subRect, draw.Src, nil)
			targetImg = sub
			offX = rx0
			offY = ry0
		} else {
			effScope = "screen"
		}
	} else {
		effScope = "screen"
	}

	var (
		res ocr.Result
		err error
	)
	if limitSide >= 0 {
		if lr, ok := s.deps.OCR.(limitRecognizer); ok {
			res, err = lr.RecognizeWithLimit(ctx, targetImg, limitSide)
		} else {
			res, err = s.deps.OCR.Recognize(ctx, targetImg)
		}
	} else {
		res, err = s.deps.OCR.Recognize(ctx, targetImg)
	}
	if err != nil {
		return ocrScanResult{}, err
	}

	return ocrScanResult{
		Items:  res.Items,
		Scope:  effScope,
		Cached: res.Cached,
		ImgW:   targetImg.Bounds().Dx(),
		ImgH:   targetImg.Bounds().Dy(),
		OffX:   offX,
		OffY:   offY,
	}, nil
}

// runOCRInRect runs OCR directly on a cropped native-resolution sub-rectangle of frame.
func (s *Server) runOCRInRect(ctx context.Context, frame *image.RGBA, rect image.Rectangle, mon x11.Monitor, limitSide int) (ocrScanResult, error) {
	if s.deps.OCR == nil {
		return ocrScanResult{}, fmt.Errorf("OCR is not enabled (run 'computer-use ocr-init' once and restart MCP, or pass -ocr-url)")
	}
	if frame == nil {
		return ocrScanResult{}, fmt.Errorf("nil frame for OCR")
	}
	b := frame.Bounds()
	clamped := rect.Intersect(b)
	if clamped.Dx() < 8 || clamped.Dy() < 8 {
		return ocrScanResult{Scope: "crop"}, nil
	}
	sub := image.NewRGBA(image.Rect(0, 0, clamped.Dx(), clamped.Dy()))
	draw.Copy(sub, image.Point{}, frame, clamped, draw.Src, nil)

	var (
		res ocr.Result
		err error
	)
	if lr, ok := s.deps.OCR.(limitRecognizer); ok {
		res, err = lr.RecognizeWithLimit(ctx, sub, limitSide)
	} else {
		res, err = s.deps.OCR.Recognize(ctx, sub)
	}
	if err != nil {
		return ocrScanResult{}, err
	}
	return ocrScanResult{
		Items:  res.Items,
		Scope:  "crop",
		Cached: res.Cached,
		ImgW:   sub.Bounds().Dx(),
		ImgH:   sub.Bounds().Dy(),
		OffX:   clamped.Min.X - b.Min.X,
		OffY:   clamped.Min.Y - b.Min.Y,
	}, nil
}

func (s *Server) formatOCRCandidate(c ocr.Candidate, offX, offY int, mon x11.Monitor, encW, encH int) ocrTextEntry {
	absCenterX := mon.X + offX + c.CenterX
	absCenterY := mon.Y + offY + c.CenterY
	center := s.formatCursor(absCenterX, absCenterY, mon, encW, encH)

	wb := &x11.WindowBounds{
		X:      mon.X + offX + c.Item.Box.X,
		Y:      mon.Y + offY + c.Item.Box.Y,
		Width:  c.Item.Box.Width,
		Height: c.Item.Box.Height,
	}
	boxMeta := s.formatWindowBounds(wb, mon, encW, encH)
	var bm windowBoundsMeta
	if boxMeta != nil {
		bm = *boxMeta
	}
	return ocrTextEntry{
		Text:   c.Item.Text,
		Score:  c.Item.Score,
		Center: center,
		Box:    bm,
	}
}

func (s *Server) formatOCRItems(scan ocrScanResult, mon x11.Monitor, encW, encH int) []ocrTextEntry {
	entries := make([]ocrTextEntry, 0, len(scan.Items))
	for _, it := range scan.Items {
		cand := ocr.Candidate{
			Item:    it,
			CenterX: it.Box.X + it.Box.Width/2,
			CenterY: it.Box.Y + it.Box.Height/2,
		}
		entries = append(entries, s.formatOCRCandidate(cand, scan.OffX, scan.OffY, mon, encW, encH))
	}
	return entries
}

// resolveClickText locates the text target via OCR and synthesizes a concrete click Action
// (with normalized coordinates) so it passes through the exact same SafetyGate and ExecuteAction path.
// resolveSemanticAction dispatches click_text / click_near to their locator.
func (s *Server) resolveSemanticAction(
	ctx context.Context,
	act action.Action,
	frame *image.RGBA,
	mon x11.Monitor,
	win x11.WindowInfo,
	encW, encH int,
) (locateResult, error) {
	if act.Type == action.ActClickNear {
		return s.resolveClickNear(ctx, frame, act, mon, win, encW, encH)
	}
	return s.resolveClickText(ctx, frame, act, mon, win, encW, encH)
}

func (s *Server) resolveClickText(
	ctx context.Context,
	frame *image.RGBA,
	act action.Action,
	mon x11.Monitor,
	win x11.WindowInfo,
	encW, encH int,
) (locateResult, error) {
	if s.deps.OCR == nil && s.deps.A11y == nil {
		return locateResult{}, fmt.Errorf("OCR is not enabled (run 'computer-use ocr-init' once and restart MCP, or pass -ocr-url)")
	}

	query := locate.Query{
		Text:       *act.Text,
		MatchMode:  act.MatchMode,
		Region:     act.Region,
		Occurrence: act.Occurrence,
	}

	var (
		scan     ocrScanResult
		cand     locate.Candidate
		cands    []locate.Candidate
		matchErr error
	)

	if s.deps.OCR != nil {
		var err error
		scan, err = s.runOCR(ctx, frame, mon, win, act.Scope)
		if err != nil {
			return locateResult{}, err
		}
		cand, cands, matchErr = locate.Match(scan.Items, scan.ImgW, scan.ImgH, query)

		// If not found on a wide window (>1280px), retry once at higher detection resolution (1600)
		// to catch tiny 11-13px web/form labels before falling back to AT-SPI2 or failing.
		var nfCheck *locate.NotFoundError
		if errors.As(matchErr, &nfCheck) && max(scan.ImgW, scan.ImgH) > 1280 {
			if _, ok := s.deps.OCR.(limitRecognizer); ok {
				if hiScan, hiErr := s.runOCRWithLimit(ctx, frame, mon, win, act.Scope, 1600); hiErr == nil {
					if hiCand, hiCands, hiMatchErr := locate.Match(hiScan.Items, hiScan.ImgW, hiScan.ImgH, query); hiMatchErr == nil || !errors.As(hiMatchErr, &nfCheck) {
						scan = hiScan
						cand = hiCand
						cands = hiCands
						matchErr = hiMatchErr
					}
				}
			}
		}
	} else {
		matchErr = &locate.NotFoundError{QueryText: *act.Text}
	}

	// Fallback to AT-SPI2 accessibility labels (catches icon buttons with aria-label/tooltip like "复制" or "更多操作").
	var nfFallback *locate.NotFoundError
	if (s.deps.OCR == nil || errors.As(matchErr, &nfFallback)) && s.deps.A11y != nil {
		if elems, aErr := s.deps.A11y.QueryWindow(ctx, win, image.Rectangle{}); aErr == nil && len(elems) > 0 {
			baseRect := image.Rect(mon.X, mon.Y, mon.X+frame.Bounds().Dx(), mon.Y+frame.Bounds().Dy())
			offX, offY := 0, 0
			if win.Bounds != nil && win.Bounds.Width > 0 && win.Bounds.Height > 0 && strings.ToLower(strings.TrimSpace(act.Scope)) != "screen" {
				baseRect = image.Rect(win.Bounds.X, win.Bounds.Y, win.Bounds.X+win.Bounds.Width, win.Bounds.Y+win.Bounds.Height)
				offX = win.Bounds.X - mon.X
				offY = win.Bounds.Y - mon.Y
			}
			aCand, aCands, aMatchErr := a11y.Match(elems, baseRect, query)
			if aMatchErr == nil || !errors.As(aMatchErr, &nfFallback) {
				scan = ocrScanResult{
					Scope: "a11y",
					ImgW:  baseRect.Dx(),
					ImgH:  baseRect.Dy(),
					OffX:  offX,
					OffY:  offY,
				}
				cand = aCand
				cands = aCands
				matchErr = aMatchErr
			}
		}
	}

	if matchErr != nil {
		var ambErr *locate.AmbiguousError
		if errors.As(matchErr, &ambErr) {
			formatted := make([]ocrTextEntry, 0, len(cands))
			for _, c := range cands {
				formatted = append(formatted, s.formatOCRCandidate(c, scan.OffX, scan.OffY, mon, encW, encH))
			}
			return locateResult{
				Info: &ocrLocateInfo{Scope: scan.Scope, Cached: scan.Cached, Candidates: formatted},
				Failure: &locateFailure{
					Status: statusAmbiguous,
					Reason: ambErr.Error(),
					Hint:   "Specify region (top/bottom/left/right/center) or occurrence (0=first, -1=last), or click one of the returned candidate centers directly.",
				},
			}, nil
		}
		var nfErr *locate.NotFoundError
		if errors.As(matchErr, &nfErr) {
			h := "Text not found in active window OCR/a11y. Try scope=\"screen\", or use desktop_state with zoom_x/zoom_y (which auto-marks clickable targets with mark_id)."
			if scan.Scope == "screen" {
				h = "Text not found on screen. Inspect the screenshot or use desktop_state with zoom_x/zoom_y (auto-marks targets with mark_id)."
			}
			return locateResult{
				Info: &ocrLocateInfo{Scope: scan.Scope, Cached: scan.Cached},
				Failure: &locateFailure{
					Status: statusNotFound,
					Reason: nfErr.Error(),
					Hint:   h,
				},
			}, nil
		}
		return locateResult{}, matchErr
	}

	// Convert matched center from targetImg pixel coords to normalized [0,1] monitor coords.
	fw := float64(max(1, frame.Bounds().Dx()-1))
	fh := float64(max(1, frame.Bounds().Dy()-1))
	nx := float64(scan.OffX+cand.CenterX) / fw
	ny := float64(scan.OffY+cand.CenterY) / fh
	if act.OffsetX != nil {
		nx += *act.OffsetX
	}
	if act.OffsetY != nil {
		ny += *act.OffsetY
	}
	if nx < 0 {
		nx = 0
	} else if nx > 1 {
		nx = 1
	}
	if ny < 0 {
		ny = 0
	} else if ny > 1 {
		ny = 1
	}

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

	entry := s.formatOCRCandidate(cand, scan.OffX, scan.OffY, mon, encW, encH)
	// Report the final click center (including any offset) in coord_scale.
	px, py := action.NormToScreen(nx, ny, mon.X, mon.Y, mon.Width, mon.Height)
	finalCenter := s.formatCursor(px, py, mon, encW, encH)
	boxCopy := entry.Box
	info := &ocrLocateInfo{
		MatchedText: cand.Item.Text,
		Score:       cand.Item.Score,
		Center:      &finalCenter,
		Box:         &boxCopy,
		Scope:       scan.Scope,
		Cached:      scan.Cached,
	}
	return locateResult{Action: resolved, Info: info, TargetLabel: cand.Item.Text}, nil
}

// executeWaitForText polls using cheap DiffRatio gating (<2ms) and only invokes the OCR
// sidecar on the first check, when the screen changes, or every 500ms fallback interval.
func (s *Server) executeWaitForText(
	ctx context.Context,
	initialFrame *image.RGBA,
	act action.Action,
	mon x11.Monitor,
	initialWin x11.WindowInfo,
	botCursor *image.Point,
	encW, encH int,
) (matched bool, info *ocrLocateInfo, takeoverReason string, lastFrame *image.RGBA, lastWin x11.WindowInfo, elapsedMs int64, err error) {
	if s.deps.OCR == nil && s.deps.A11y == nil {
		return false, nil, "", initialFrame, initialWin, 0, fmt.Errorf("OCR is not enabled (run 'computer-use ocr-init' once and restart MCP, or pass -ocr-url)")
	}

	start := time.Now()
	timeout := time.Duration(action.DefaultWaitForTextMs) * time.Millisecond
	if act.TimeoutMs != nil && *act.TimeoutMs > 0 {
		timeout = time.Duration(*act.TimeoutMs) * time.Millisecond
	}
	deadline := start.Add(timeout)

	curFrame := initialFrame
	curWin := initialWin
	var lastOCRFrame *image.RGBA
	var lastOCRAt time.Time

	checkOnce := func() (bool, *ocrLocateInfo, error) {
		query := ocr.Query{
			Text:       *act.Text,
			MatchMode:  act.MatchMode,
			Region:     act.Region,
			Occurrence: act.Occurrence,
		}
		var (
			scan     ocrScanResult
			cand     locate.Candidate
			cands    []locate.Candidate
			matchErr error
		)
		if s.deps.OCR != nil {
			var err error
			scan, err = s.runOCR(ctx, curFrame, mon, curWin, act.Scope)
			if err != nil {
				return false, nil, err
			}
			lastOCRFrame = curFrame
			lastOCRAt = time.Now()
			cand, cands, matchErr = ocr.Match(scan.Items, scan.ImgW, scan.ImgH, query)
		} else {
			matchErr = &ocr.NotFoundError{QueryText: *act.Text}
		}

		var nfFallback *locate.NotFoundError
		if (s.deps.OCR == nil || errors.As(matchErr, &nfFallback)) && s.deps.A11y != nil {
			if elems, aErr := s.deps.A11y.QueryWindow(ctx, curWin, image.Rectangle{}); aErr == nil && len(elems) > 0 {
				baseRect := image.Rect(mon.X, mon.Y, mon.X+curFrame.Bounds().Dx(), mon.Y+curFrame.Bounds().Dy())
				offX, offY := 0, 0
				if curWin.Bounds != nil && curWin.Bounds.Width > 0 && curWin.Bounds.Height > 0 && strings.ToLower(strings.TrimSpace(act.Scope)) != "screen" {
					baseRect = image.Rect(curWin.Bounds.X, curWin.Bounds.Y, curWin.Bounds.X+curWin.Bounds.Width, curWin.Bounds.Y+curWin.Bounds.Height)
					offX = curWin.Bounds.X - mon.X
					offY = curWin.Bounds.Y - mon.Y
				}
				aCand, aCands, aMatchErr := a11y.Match(elems, baseRect, query)
				if aMatchErr == nil || !errors.As(aMatchErr, &nfFallback) {
					scan = ocrScanResult{Scope: "a11y", ImgW: baseRect.Dx(), ImgH: baseRect.Dy(), OffX: offX, OffY: offY}
					cand = aCand
					cands = aCands
					matchErr = aMatchErr
				}
			}
		}
		if matchErr == nil {
			entry := s.formatOCRCandidate(cand, scan.OffX, scan.OffY, mon, encW, encH)
			cCopy := entry.Center
			bCopy := entry.Box
			return true, &ocrLocateInfo{
				MatchedText: cand.Item.Text,
				Score:       cand.Item.Score,
				Center:      &cCopy,
				Box:         &bCopy,
				Scope:       scan.Scope,
				Cached:      scan.Cached,
			}, nil
		}
		var ambErr *ocr.AmbiguousError
		if errors.As(matchErr, &ambErr) && len(cands) > 0 {
			// For wait_for_text, multiple occurrences still prove the text appeared on screen.
			entry := s.formatOCRCandidate(cands[0], scan.OffX, scan.OffY, mon, encW, encH)
			cCopy := entry.Center
			bCopy := entry.Box
			return true, &ocrLocateInfo{
				MatchedText: cands[0].Item.Text,
				Score:       cands[0].Item.Score,
				Center:      &cCopy,
				Box:         &bCopy,
				Scope:       scan.Scope,
				Cached:      scan.Cached,
			}, nil
		}
		var nfErr *ocr.NotFoundError
		if errors.As(matchErr, &nfErr) {
			return false, &ocrLocateInfo{Scope: scan.Scope, Cached: scan.Cached}, nil
		}
		return false, nil, matchErr
	}

	ok, lastInfo, err := checkOnce()
	if err != nil || ok {
		return ok, lastInfo, "", curFrame, curWin, time.Since(start).Milliseconds(), err
	}

	for time.Now().Before(deadline) {
		step := 100 * time.Millisecond
		if rem := time.Until(deadline); rem < step {
			step = rem
		}
		tm := time.NewTimer(step)
		select {
		case <-ctx.Done():
			tm.Stop()
			return false, lastInfo, "", curFrame, curWin, time.Since(start).Milliseconds(), ctx.Err()
		case <-tm.C:
		}

		if botCursor != nil && s.cfg.TakeoverThresh > 0 {
			if cx, cy, cerr := s.deps.Env.CursorPos(); cerr == nil {
				if reason := checkTakeoverDelta(cx, cy, *botCursor, s.cfg.TakeoverThresh); reason != "" {
					return false, lastInfo, reason, curFrame, curWin, time.Since(start).Milliseconds(), nil
				}
			}
		}

		f, ferr := s.deps.Env.CapturePrimary()
		if ferr != nil {
			return false, lastInfo, "", curFrame, curWin, time.Since(start).Milliseconds(), ferr
		}
		w, _ := s.deps.Env.ActiveWindow()
		winChanged := agent.WindowChanged(curWin, w)
		curFrame = f
		curWin = w

		// Gate expensive OCR behind cheap <2ms DiffRatio or 500ms fallback tick.
		if !winChanged && time.Since(lastOCRAt) < 500*time.Millisecond {
			if agent.DiffRatioRects(lastOCRFrame, curFrame, 12) < 0.001 {
				continue
			}
		}

		ok, info, err := checkOnce()
		if info != nil {
			lastInfo = info
		}
		if err != nil || ok {
			return ok, lastInfo, "", curFrame, curWin, time.Since(start).Milliseconds(), err
		}
	}

	return false, lastInfo, "", curFrame, curWin, time.Since(start).Milliseconds(), nil
}
