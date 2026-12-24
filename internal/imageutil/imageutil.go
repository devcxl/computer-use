// Package imageutil contains small pixel/box helpers shared by the OCR, UI
// detector, and MCP layers. It has no dependency on X11 or cgo.
package imageutil

import (
	"image"
	"math"

	"golang.org/x/image/draw"
)

// DiffThumbMaxSide is the maximum side length used for frame-diff thumbnails in
// OCR and UI-detector caches so diff cost and sampling density stay consistent
// across screen resolutions.
const DiffThumbMaxSide = 640

// Downscale returns a newly allocated RGBA copy whose longest side is at most
// maxSide. The copy prevents caches from aliasing caller-owned frames.
func Downscale(src *image.RGBA, maxSide int) *image.RGBA {
	if src == nil {
		return nil
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return image.NewRGBA(image.Rect(0, 0, 0, 0))
	}
	if maxSide <= 0 {
		maxSide = DiffThumbMaxSide
	}
	if w <= maxSide && h <= maxSide {
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Copy(dst, image.Point{}, src, b, draw.Src, nil)
		return dst
	}
	scale := float64(maxSide) / float64(max(w, h))
	nw := max(1, int(math.Round(float64(w)*scale)))
	nh := max(1, int(math.Round(float64(h)*scale)))
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	draw.BiLinear.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	return dst
}

// DiffRatio computes a subsampled RGB diff ratio (0..1) to tolerate minor
// flicker/cursor noise. Returns 1.0 when either frame is nil or sizes differ.
func DiffRatio(a, b *image.RGBA, pixelDelta uint8) float64 {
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
			if AbsInt(int(a.Pix[ai+0])-int(b.Pix[bi+0])) >= delta ||
				AbsInt(int(a.Pix[ai+1])-int(b.Pix[bi+1])) >= delta ||
				AbsInt(int(a.Pix[ai+2])-int(b.Pix[bi+2])) >= delta {
				changed++
			}
		}
	}
	if total == 0 {
		return 0
	}
	return float64(changed) / float64(total)
}

// AbsInt returns the absolute value of v.
func AbsInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// ClampInt clamps v to [lo, hi].
func ClampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// OverlapsAny reports whether r's center lies inside any box in list, or the
// intersection with a box covers at least minRatio of the smaller area.
func OverlapsAny(r image.Rectangle, list []image.Rectangle, minRatio float64) bool {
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
		denom := min(areaR, o.Dx()*o.Dy())
		if denom > 0 && float64(inter.Dx()*inter.Dy())/float64(denom) >= minRatio {
			return true
		}
	}
	return false
}
