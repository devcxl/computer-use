package x11

import (
	"image"
	"math"
	"sort"
)

// VisualControl represents a compact high-contrast UI control (icon button, toggle switch,
// checkbox, small button) detected purely from pixels without OCR or AT-SPI2.
type VisualControl struct {
	Kind  string          // "icon" or "control"
	Box   image.Rectangle // Pixel coordinates relative to input img
	Score float64
}

// DetectVisualControls locates compact clickable icon/switch/checkbox candidates in img,
// excluding any region already covered by exclude boxes (such as AT-SPI2 or OCR boxes).
func DetectVisualControls(img *image.RGBA, exclude []image.Rectangle, maxControls int) []VisualControl {
	if img == nil {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 24 || h < 24 {
		return nil
	}
	if maxControls <= 0 {
		maxControls = 20
	}

	// Step 1: Compute per-pixel luminance and edge mask.
	n := w * h
	lum := make([]int, n)
	for y := 0; y < h; y++ {
		srcRow := (b.Min.Y+y-img.Rect.Min.Y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
		dstRow := y * w
		for x := 0; x < w; x++ {
			off := srcRow + x*4
			r := int(img.Pix[off+0])
			g := int(img.Pix[off+1])
			bl := int(img.Pix[off+2])
			lum[dstRow+x] = (299*r + 587*g + 114*bl) / 1000
		}
	}

	edge := make([]uint8, n)
	for y := 1; y < h-1; y++ {
		row := y * w
		srcRow := (b.Min.Y+y-img.Rect.Min.Y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
		for x := 1; x < w-1; x++ {
			idx := row + x
			gx := absDiff(lum[idx+1], lum[idx-1])
			gy := absDiff(lum[idx+w], lum[idx-w])
			if gx+gy >= 46 {
				edge[idx] = 1
				continue
			}
			// Catch colored icons/switches on light gray backgrounds where luminance diff is smaller.
			offL := srcRow + (x-1)*4
			offR := srcRow + (x+1)*4
			cDiff := absDiff(int(img.Pix[offR+0]), int(img.Pix[offL+0])) +
				absDiff(int(img.Pix[offR+1]), int(img.Pix[offL+1])) +
				absDiff(int(img.Pix[offR+2]), int(img.Pix[offL+2]))
			if cDiff >= 75 {
				edge[idx] = 1
			}
		}
	}

	// Step 2: Small separable dilation (rx=3, ry=2) to merge multi-stroke icons (copy, "...", gear, switch).
	const (
		dilX = 3
		dilY = 2
	)
	tmp := make([]uint8, n)
	for y := 0; y < h; y++ {
		row := y * w
		for x := 0; x < w; x++ {
			if edge[row+x] == 0 {
				continue
			}
			x0 := max(0, x-dilX)
			x1 := min(w-1, x+dilX)
			for xx := x0; xx <= x1; xx++ {
				tmp[row+xx] = 1
			}
		}
	}
	mask := make([]uint8, n)
	for y := 0; y < h; y++ {
		row := y * w
		for x := 0; x < w; x++ {
			if tmp[row+x] == 0 {
				continue
			}
			y0 := max(0, y-dilY)
			y1 := min(h-1, y+dilY)
			for yy := y0; yy <= y1; yy++ {
				mask[yy*w+x] = 1
			}
		}
	}

	// Step 3: 4-connected BFS components.
	visited := make([]uint8, n)
	queue := make([]int, 0, 256)
	maxBoxArea := max(4096, (w*h)/4)
	imgCx, imgCy := float64(w)/2.0, float64(h)/2.0

	var cands []VisualControl
	for start := 0; start < n; start++ {
		if mask[start] == 0 || visited[start] != 0 {
			continue
		}
		visited[start] = 1
		queue = queue[:0]
		queue = append(queue, start)

		sx, sy := start%w, start/w
		minX, maxX := sx, sx
		minY, maxY := sy, sy

		for head := 0; head < len(queue); head++ {
			cur := queue[head]
			cx, cy := cur%w, cur/w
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
			if cx > 0 {
				nb := cur - 1
				if mask[nb] != 0 && visited[nb] == 0 {
					visited[nb] = 1
					queue = append(queue, nb)
				}
			}
			if cx+1 < w {
				nb := cur + 1
				if mask[nb] != 0 && visited[nb] == 0 {
					visited[nb] = 1
					queue = append(queue, nb)
				}
			}
			if cy > 0 {
				nb := cur - w
				if mask[nb] != 0 && visited[nb] == 0 {
					visited[nb] = 1
					queue = append(queue, nb)
				}
			}
			if cy+1 < h {
				nb := cur + w
				if mask[nb] != 0 && visited[nb] == 0 {
					visited[nb] = 1
					queue = append(queue, nb)
				}
			}
		}

		// Shrink back dilation padding to recover tight visual control box.
		tx0 := min(maxX, minX+dilX-1)
		ty0 := min(maxY, minY+dilY-1)
		tx1 := max(tx0+1, maxX-dilX+2)
		ty1 := max(ty0+1, maxY-dilY+2)
		bw := tx1 - tx0
		bh := ty1 - ty0
		if bw < 10 || bh < 10 || bw > 128 || bh > 64 {
			continue
		}
		area := bw * bh
		if area > maxBoxArea {
			continue
		}
		aspect := float64(bw) / float64(bh)
		if aspect < 0.25 || aspect > 4.5 {
			continue
		}

		// Require meaningful edge density inside the tight box (filters hollow borders/panels).
		edgeCount := 0
		for y := ty0; y < ty1; y++ {
			r := y * w
			for x := tx0; x < tx1; x++ {
				if edge[r+x] != 0 {
					edgeCount++
				}
			}
		}
		density := float64(edgeCount) / float64(area)
		if density < 0.08 {
			continue
		}

		rect := image.Rect(tx0, ty0, tx1, ty1)
		if overlapsAny(rect, exclude, 0.30) {
			continue
		}

		kind := "icon"
		if bw >= 26 && bw <= 90 && bh >= 14 && bh <= 38 && aspect >= 1.45 && aspect <= 3.0 {
			kind = "control"
		}

		// Score favors crisp icons/controls near the center of the zoomed region.
		cx := float64(tx0+tx1) / 2.0
		cy := float64(ty0+ty1) / 2.0
		dist := math.Hypot(cx-imgCx, cy-imgCy) / math.Max(1.0, math.Hypot(imgCx, imgCy))
		score := density*(1.2-0.5*dist) + 0.1
		cands = append(cands, VisualControl{
			Kind:  kind,
			Box:   rect,
			Score: score,
		})
	}

	sort.Slice(cands, func(i, j int) bool {
		return cands[i].Score > cands[j].Score
	})

	// Deduplicate overlapping visual candidates and cap count.
	selected := make([]VisualControl, 0, min(len(cands), maxControls))
	selBoxes := make([]image.Rectangle, 0, maxControls)
	for _, c := range cands {
		if len(selected) >= maxControls {
			break
		}
		if overlapsAny(c.Box, selBoxes, 0.35) {
			continue
		}
		selected = append(selected, c)
		selBoxes = append(selBoxes, c.Box)
	}
	return selected
}

func overlapsAny(r image.Rectangle, list []image.Rectangle, minRatio float64) bool {
	cx := (r.Min.X + r.Max.X) / 2
	cy := (r.Min.Y + r.Max.Y) / 2
	areaR := r.Dx() * r.Dy()
	if areaR <= 0 {
		return true
	}
	for _, o := range list {
		if o.Empty() {
			continue
		}
		if cx >= o.Min.X && cx <= o.Max.X && cy >= o.Min.Y && cy <= o.Max.Y {
			return true
		}
		inter := r.Intersect(o)
		if inter.Empty() {
			continue
		}
		areaO := o.Dx() * o.Dy()
		denom := min(areaR, areaO)
		if denom > 0 && float64(inter.Dx()*inter.Dy())/float64(denom) >= minRatio {
			return true
		}
	}
	return false
}

func absDiff(a, b int) int {
	if a > b {
		return a - b
	}
	return b - a
}
