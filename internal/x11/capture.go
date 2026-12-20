package x11

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"

	"github.com/jezek/xgb/xproto"
	"golang.org/x/image/draw"
)

// CaptureMonitor grabs the specified monitor rectangle into an *image.RGBA.
func (c *Conn) CaptureMonitor(mon Monitor) (*image.RGBA, error) {
	if mon.Width <= 0 || mon.Height <= 0 {
		return nil, fmt.Errorf("invalid monitor bounds: %dx%d", mon.Width, mon.Height)
	}

	reply, err := xproto.GetImage(
		c.X,
		xproto.ImageFormatZPixmap,
		xproto.Drawable(c.Root),
		int16(mon.X),
		int16(mon.Y),
		uint16(mon.Width),
		uint16(mon.Height),
		0xffffffff,
	).Reply()
	if err != nil {
		return nil, fmt.Errorf("xproto GetImage: %w", err)
	}

	img := image.NewRGBA(image.Rect(0, 0, mon.Width, mon.Height))
	data := reply.Data
	expected := mon.Width * mon.Height * 4
	if len(data) < expected {
		return nil, fmt.Errorf("unexpected GetImage byte length: got %d, want >= %d (depth=%d)", len(data), expected, reply.Depth)
	}

	// X11 ZPixmap on little-endian x86_64 24/32-bit screens is BGRX.
	// Pre-slicing lets the compiler eliminate per-iteration bounds checks.
	pix := img.Pix[:expected:expected]
	src := data[:expected:expected]
	for i := 0; i < expected; i += 4 {
		pix[i+0] = src[i+2] // R
		pix[i+1] = src[i+1] // G
		pix[i+2] = src[i+0] // B
		pix[i+3] = 0xff     // A
	}
	return img, nil
}

// CapturePrimary grabs the detected primary monitor.
func (c *Conn) CapturePrimary() (*image.RGBA, error) {
	return c.CaptureMonitor(c.Monitor)
}

// ScaledSize computes the proportional output dimensions when bounding the longest side by maxDim.
func ScaledSize(w, h, maxDim int) (int, int) {
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	if maxDim <= 0 || (w <= maxDim && h <= maxDim) {
		return w, h
	}
	if w >= h {
		return maxDim, max(1, h*maxDim/w)
	}
	return max(1, w*maxDim/h), maxDim
}

// ResizeMaxDim scales img down proportionally if its longest side exceeds maxDim.
func ResizeMaxDim(src image.Image, maxDim int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	nw, nh := ScaledSize(w, h, maxDim)
	if nw == w && nh == h {
		if rgba, ok := src.(*image.RGBA); ok && b.Min.X == 0 && b.Min.Y == 0 {
			return rgba
		}
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Copy(dst, image.Point{}, src, b, draw.Src, nil)
		return dst
	}

	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	draw.BiLinear.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	return dst
}

// EncodeImage encodes img as "jpeg" (default) or "png", scaling to maxDim if > 0.
func EncodeImage(img image.Image, format string, maxDim int, jpegQuality int) ([]byte, int, int, error) {
	scaled := ResizeMaxDim(img, maxDim)
	var buf bytes.Buffer
	switch format {
	case "", "jpeg", "jpg":
		if jpegQuality <= 0 || jpegQuality > 100 {
			jpegQuality = 85
		}
		if err := jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: jpegQuality}); err != nil {
			return nil, 0, 0, fmt.Errorf("encode jpeg: %w", err)
		}
	case "png":
		if err := png.Encode(&buf, scaled); err != nil {
			return nil, 0, 0, fmt.Errorf("encode png: %w", err)
		}
	default:
		return nil, 0, 0, fmt.Errorf("unsupported image format %q", format)
	}
	return buf.Bytes(), scaled.Bounds().Dx(), scaled.Bounds().Dy(), nil
}
