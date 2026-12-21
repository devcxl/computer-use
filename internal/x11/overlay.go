package x11

import (
	"fmt"
	"image"
	"image/color"
	"math"

	"golang.org/x/image/draw"
)

// CropNormalized crops src to the normalized rectangle [x0..x1, y0..y1] in [0, 1].
// Returns a newly allocated *image.RGBA starting at (0, 0).
func CropNormalized(src *image.RGBA, x0, y0, x1, y1 float64) (*image.RGBA, error) {
	if src == nil {
		return nil, fmt.Errorf("nil source image")
	}
	if x0 < 0 || y0 < 0 || x1 > 1 || y1 > 1 || x1 <= x0 || y1 <= y0 {
		return nil, fmt.Errorf("invalid normalized crop bounds: [%.4f..%.4f, %.4f..%.4f]", x0, x1, y0, y1)
	}

	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	px0 := int(math.Floor(x0 * float64(w)))
	py0 := int(math.Floor(y0 * float64(h)))
	px1 := int(math.Ceil(x1 * float64(w)))
	py1 := int(math.Ceil(y1 * float64(h)))
	if px1 <= px0 {
		px1 = min(w, px0+1)
	}
	if py1 <= py0 {
		py1 = min(h, py0+1)
	}

	subRect := image.Rect(b.Min.X+px0, b.Min.Y+py0, b.Min.X+px1, b.Min.Y+py1)
	dst := image.NewRGBA(image.Rect(0, 0, subRect.Dx(), subRect.Dy()))
	draw.Copy(dst, image.Point{}, src, subRect, draw.Src, nil)
	return dst, nil
}

// ZoomToMinMaxDim scales a cropped region up to improve legibility for small UI targets
// (up to maxScale times and never exceeding targetMaxDim on its longest side), or scales down
// via ResizeMaxDim if it already exceeds targetMaxDim.
func ZoomToMinMaxDim(src *image.RGBA, targetMaxDim int, maxScale float64) *image.RGBA {
	if src == nil {
		return nil
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || targetMaxDim <= 0 {
		return ResizeMaxDim(src, targetMaxDim)
	}
	longSide := max(w, h)
	if longSide >= targetMaxDim {
		return ResizeMaxDim(src, targetMaxDim)
	}
	if maxScale <= 1.0 {
		return src
	}
	scale := float64(targetMaxDim) / float64(longSide)
	if scale > maxScale {
		scale = maxScale
	}
	nw := max(1, int(math.Round(float64(w)*scale)))
	nh := max(1, int(math.Round(float64(h)*scale)))
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	draw.BiLinear.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	return dst
}

// DrawCoordGrid returns a copy of src with a subtle translucent coordinate grid and
// edge axis labels spanning [xMin..xMax] horizontally and [yMin..yMax] vertically.
// It adapts division counts to image size so edge tick badges never overlap, and
// never mutates src so Waiter frame-diff baselines stay untouched.
func DrawCoordGrid(src *image.RGBA, xMin, yMin, xMax, yMax float64, divisions int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Copy(dst, image.Point{}, src, b, draw.Src, nil)

	if divisions <= 1 || w < 48 || h < 48 {
		return dst
	}

	// Ensure adjacent tick badges have enough room to avoid overlapping text.
	xDivs := min(divisions, max(2, w/56))
	yDivs := min(divisions, max(2, h/40))

	lineColor := color.RGBA{R: 255, G: 64, B: 64, A: 110}
	bgColor := color.RGBA{R: 15, G: 15, B: 20, A: 190}
	fgColor := color.RGBA{R: 255, G: 255, B: 255, A: 255}

	formatTick := func(v float64, span float64) string {
		if span <= 2.0 {
			return fmt.Sprintf("%.2f", v)
		}
		return fmt.Sprintf("%d", int(math.Round(v)))
	}

	xSpan := xMax - xMin
	ySpan := yMax - yMin

	for i := 1; i < xDivs; i++ {
		t := float64(i) / float64(xDivs)
		x := int(math.Round(t * float64(w-1)))
		for y := 0; y < h; y++ {
			blendPixel(dst, x, y, lineColor)
		}
		label := formatTick(xMin+t*xSpan, xSpan)
		drawBadge(dst, x+3, 4, label, bgColor, fgColor)
	}

	for i := 1; i < yDivs; i++ {
		t := float64(i) / float64(yDivs)
		y := int(math.Round(t * float64(h-1)))
		for x := 0; x < w; x++ {
			blendPixel(dst, x, y, lineColor)
		}
		label := formatTick(yMin+t*ySpan, ySpan)
		drawBadge(dst, 4, y+3, label, bgColor, fgColor)
	}

	return dst
}

// OverlayBadge describes one numbered Set-of-Mark box to draw on a screenshot copy.
type OverlayBadge struct {
	ID   int
	Kind string // "a11y", "text", "icon", "control"
	Box  image.Rectangle
}

// DrawTargets returns a copy of src annotated with color-coded outlines and non-overlapping
// numbered badges ([1], [2], ...) so VLMs can select small icons/switches by ID instead of
// estimating pixel coordinates visually.
func DrawTargets(src *image.RGBA, marks []OverlayBadge) *image.RGBA {
	if src == nil {
		return nil
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Copy(dst, image.Point{}, src, b, draw.Src, nil)
	if len(marks) == 0 {
		return dst
	}

	fg := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	placedBadges := make([]image.Rectangle, 0, len(marks))

	for _, m := range marks {
		r := m.Box.Intersect(dst.Bounds())
		if r.Empty() {
			continue
		}
		borderCol := color.RGBA{R: 235, G: 85, B: 20, A: 230} // orange: icon/control
		badgeBg := color.RGBA{R: 210, G: 65, B: 10, A: 235}
		switch m.Kind {
		case "a11y":
			borderCol = color.RGBA{R: 20, G: 120, B: 255, A: 230}
			badgeBg = color.RGBA{R: 15, G: 95, B: 220, A: 235}
		case "text":
			borderCol = color.RGBA{R: 15, G: 170, B: 75, A: 215}
			badgeBg = color.RGBA{R: 12, G: 135, B: 58, A: 230}
		}

		// Draw 1px crisp box border.
		for x := r.Min.X; x < r.Max.X; x++ {
			blendPixel(dst, x, r.Min.Y, borderCol)
			blendPixel(dst, x, r.Max.Y-1, borderCol)
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			blendPixel(dst, r.Min.X, y, borderCol)
			blendPixel(dst, r.Max.X-1, y, borderCol)
		}

		label := fmt.Sprintf("%d", m.ID)
		bw := len(label)*6 + 3
		bh := 11

		// Place badge just above top-left so tiny icons remain completely uncovered;
		// try alternate anchors if overlapping an existing badge.
		candidates := [][2]int{
			{r.Min.X, r.Min.Y - bh - 1},
			{r.Min.X - bw - 1, r.Min.Y},
			{r.Max.X + 1, r.Min.Y},
			{r.Min.X, r.Max.Y + 1},
			{r.Min.X, r.Min.Y},
		}
		bx, by := candidates[0][0], candidates[0][1]
		for _, c := range candidates {
			cx := max(0, min(w-bw-1, c[0]))
			cy := max(0, min(h-bh-1, c[1]))
			br := image.Rect(cx, cy, cx+bw, cy+bh)
			if !badgeOverlaps(br, placedBadges) {
				bx, by = cx, cy
				placedBadges = append(placedBadges, br)
				break
			}
		}
		drawBadge(dst, bx, by, label, badgeBg, fg)
	}
	return dst
}

func badgeOverlaps(r image.Rectangle, list []image.Rectangle) bool {
	for _, o := range list {
		if r.Overlaps(o) {
			return true
		}
	}
	return false
}

func blendPixel(img *image.RGBA, x, y int, c color.RGBA) {
	b := img.Bounds()
	if x < b.Min.X || x >= b.Max.X || y < b.Min.Y || y >= b.Max.Y {
		return
	}
	idx := img.PixOffset(x, y)
	alpha := int(c.A)
	inv := 255 - alpha
	img.Pix[idx+0] = uint8((int(c.R)*alpha + int(img.Pix[idx+0])*inv) / 255)
	img.Pix[idx+1] = uint8((int(c.G)*alpha + int(img.Pix[idx+1])*inv) / 255)
	img.Pix[idx+2] = uint8((int(c.B)*alpha + int(img.Pix[idx+2])*inv) / 255)
	img.Pix[idx+3] = 255
}

// Minimal 5x7 bitmap glyphs for digits 0-9, '.', and '-'.
var glyph5x7 = map[rune][7]byte{
	'0': {0x0e, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0e},
	'1': {0x04, 0x0c, 0x04, 0x04, 0x04, 0x04, 0x0e},
	'2': {0x0e, 0x11, 0x01, 0x06, 0x08, 0x10, 0x1f},
	'3': {0x1e, 0x01, 0x01, 0x0e, 0x01, 0x01, 0x1e},
	'4': {0x02, 0x06, 0x0a, 0x12, 0x1f, 0x02, 0x02},
	'5': {0x1f, 0x10, 0x1e, 0x01, 0x01, 0x11, 0x0e},
	'6': {0x0e, 0x10, 0x1e, 0x11, 0x11, 0x11, 0x0e},
	'7': {0x1f, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8': {0x0e, 0x11, 0x11, 0x0e, 0x11, 0x11, 0x0e},
	'9': {0x0e, 0x11, 0x11, 0x0f, 0x01, 0x02, 0x0c},
	'.': {0x00, 0x00, 0x00, 0x00, 0x00, 0x0c, 0x0c},
	'-': {0x00, 0x00, 0x00, 0x1f, 0x00, 0x00, 0x00},
}

func drawBadge(img *image.RGBA, x, y int, text string, bg, fg color.RGBA) {
	if text == "" {
		return
	}
	const charW = 6 // 5px glyph + 1px spacing
	const charH = 7
	pad := 2
	boxW := len(text)*charW + pad*2 - 1
	boxH := charH + pad*2

	// Clamp badge inside image bounds.
	b := img.Bounds()
	if x+boxW >= b.Max.X {
		x = b.Max.X - boxW - 1
	}
	if y+boxH >= b.Max.Y {
		y = b.Max.Y - boxH - 1
	}
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}

	for dy := 0; dy < boxH; dy++ {
		for dx := 0; dx < boxW; dx++ {
			blendPixel(img, x+dx, y+dy, bg)
		}
	}

	cx := x + pad
	cy := y + pad
	for _, r := range text {
		rows, ok := glyph5x7[r]
		if ok {
			for ry := 0; ry < 7; ry++ {
				bits := rows[ry]
				for rx := 0; rx < 5; rx++ {
					if (bits & (1 << (4 - rx))) != 0 {
						blendPixel(img, cx+rx, cy+ry, fg)
					}
				}
			}
		}
		cx += charW
	}
}
