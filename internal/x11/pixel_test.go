package x11

import (
	"image/color"
	"testing"

	"github.com/jezek/xgb/xproto"
)

func TestConvertPixmapFormats(t *testing.T) {
	bgrx32 := pixelFormat{bpp: 32, scanlinePad: 32, byteOrder: xproto.ImageOrderLSBFirst,
		rMask: 0xff0000, gMask: 0xff00, bMask: 0xff}
	bgr24 := pixelFormat{bpp: 24, scanlinePad: 32, byteOrder: xproto.ImageOrderLSBFirst,
		rMask: 0xff0000, gMask: 0xff00, bMask: 0xff}
	rgb565 := pixelFormat{bpp: 16, scanlinePad: 32, byteOrder: xproto.ImageOrderLSBFirst,
		rMask: 0xf800, gMask: 0x07e0, bMask: 0x001f}
	rgb101010 := pixelFormat{bpp: 32, scanlinePad: 32, byteOrder: xproto.ImageOrderLSBFirst,
		rMask: 0x3ff00000, gMask: 0x000ffc00, bMask: 0x000003ff}
	bgrx32msb := pixelFormat{bpp: 32, scanlinePad: 32, byteOrder: xproto.ImageOrderMSBFirst,
		rMask: 0xff0000, gMask: 0xff00, bMask: 0xff}

	tests := []struct {
		name string
		pf   pixelFormat
		data []byte
		w, h int
		want color.RGBA
	}{
		{"32bpp_bgrx", bgrx32, []byte{30, 20, 10, 0}, 1, 1, color.RGBA{10, 20, 30, 255}},
		{"24bpp_bgr", bgr24, []byte{30, 20, 10, 0}, 1, 1, color.RGBA{10, 20, 30, 255}},
		{"16bpp_rgb565_red", rgb565, []byte{0x00, 0xf8, 0, 0}, 1, 1, color.RGBA{255, 0, 0, 255}},
		{"32bpp_10bit_magenta", rgb101010, []byte{0xff, 0x03, 0xf0, 0x3f}, 1, 1, color.RGBA{255, 0, 255, 255}},
		{"32bpp_msb", bgrx32msb, []byte{0, 10, 20, 30}, 1, 1, color.RGBA{10, 20, 30, 255}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &Conn{pixelFmt: tc.pf}
			img, err := c.convertPixmap(tc.data, tc.w, tc.h)
			if err != nil {
				t.Fatalf("convertPixmap: %v", err)
			}
			got := img.RGBAAt(0, 0)
			if got.R != tc.want.R || got.G != tc.want.G || got.B != tc.want.B || got.A != 255 {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestConvertPixmapStrideAndErrors(t *testing.T) {
	pf := pixelFormat{bpp: 24, scanlinePad: 32, byteOrder: xproto.ImageOrderLSBFirst,
		rMask: 0xff0000, gMask: 0xff00, bMask: 0xff}
	c := &Conn{pixelFmt: pf}
	if got := pf.stride(3); got != 12 {
		t.Fatalf("stride(3) = %d, want 12", got)
	}
	data := make([]byte, 12)
	data[0], data[1], data[2] = 1, 2, 3 // pixel 0: B=1,G=2,R=3
	data[3], data[4], data[5] = 4, 5, 6 // pixel 1
	data[6], data[7], data[8] = 7, 8, 9 // pixel 2
	img, err := c.convertPixmap(data, 3, 1)
	if err != nil {
		t.Fatalf("convertPixmap: %v", err)
	}
	if got := img.RGBAAt(2, 0); got.R != 9 || got.G != 8 || got.B != 7 {
		t.Fatalf("pixel 2 = %+v", got)
	}
	if _, err := c.convertPixmap(data[:8], 3, 1); err == nil {
		t.Fatal("expected too-short data error")
	}
	bad := &Conn{pixelFmt: pixelFormat{bpp: 8, scanlinePad: 32, rMask: 1, gMask: 1, bMask: 1}}
	if _, err := bad.convertPixmap(make([]byte, 64), 2, 2); err == nil {
		t.Fatal("expected unsupported bpp error")
	}
}
