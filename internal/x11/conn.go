package x11

import (
	"fmt"
	"image"
	"math/bits"
	"sync"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

// Monitor describes a physical display rectangle in X11 root coordinates.
type Monitor struct {
	Name    string
	X       int
	Y       int
	Width   int
	Height  int
	Primary bool
}

// KeyMapping maps an X11 keysym to a physical keycode and shift requirement.
type KeyMapping struct {
	Keycode   xproto.Keycode
	NeedShift bool
}

// Conn wraps an X11 connection along with cached atoms, display geometry, and keymap.
type Conn struct {
	X      *xgb.Conn
	Screen *xproto.ScreenInfo
	Root   xproto.Window

	Monitor Monitor

	pixelFmt pixelFormat

	atomNetActiveWindow  xproto.Atom
	atomNetWMName        xproto.Atom
	atomUTF8String       xproto.Atom
	atomNetClientList    xproto.Atom
	atomNetStackingList  xproto.Atom
	atomNetWMState       xproto.Atom
	atomNetWMStateHidden xproto.Atom
	atomNetWMPID         xproto.Atom
	atomNetWMWindowType  xproto.Atom
	atomWindowTypeDock   xproto.Atom
	atomWindowTypeDesk   xproto.Atom
	atomWmState          xproto.Atom

	mu      sync.Mutex
	keymap  map[xproto.Keysym]KeyMapping
	minKey  xproto.Keycode
	maxKey  xproto.Keycode
	shiftKC xproto.Keycode
	shmCap  shmCapture
}

// pixelFormat captures the root visual's pixel layout so screen captures can be
// converted correctly on 16/24/32bpp (and 30-bit) displays.
type pixelFormat struct {
	bpp         int
	scanlinePad int
	byteOrder   byte
	rMask       uint32
	gMask       uint32
	bMask       uint32
}

// Open connects to the X11 server (using DISPLAY if display is empty) and initializes
// RandR, XTEST, cached atoms, primary monitor geometry, and keyboard mapping.
func Open(display string) (*Conn, error) {
	xc, err := xgb.NewConnDisplay(display)
	if err != nil {
		return nil, fmt.Errorf("connect x11: %w", err)
	}

	setup := xproto.Setup(xc)
	if len(setup.Roots) == 0 {
		xc.Close()
		return nil, fmt.Errorf("no x11 screens found")
	}
	screen := setup.DefaultScreen(xc)

	if err := xtest.Init(xc); err != nil {
		xc.Close()
		return nil, fmt.Errorf("init xtest extension: %w", err)
	}

	c := &Conn{
		X:      xc,
		Screen: screen,
		Root:   screen.Root,
		minKey: setup.MinKeycode,
		maxKey: setup.MaxKeycode,
	}

	if err := c.initAtoms(); err != nil {
		xc.Close()
		return nil, err
	}

	mon, err := c.detectPrimaryMonitor()
	if err != nil {
		// Fallback to full screen geometry if RandR is unavailable.
		mon = Monitor{
			Name:    "default",
			X:       0,
			Y:       0,
			Width:   int(screen.WidthInPixels),
			Height:  int(screen.HeightInPixels),
			Primary: true,
		}
	}
	c.Monitor = mon

	pf, err := detectPixelFormat(setup, screen)
	if err != nil {
		xc.Close()
		return nil, err
	}
	c.pixelFmt = pf

	if err := c.RefreshKeymap(); err != nil {
		xc.Close()
		return nil, err
	}

	return c, nil
}

func detectPixelFormat(setup *xproto.SetupInfo, screen *xproto.ScreenInfo) (pixelFormat, error) {
	var visual *xproto.VisualInfo
	for _, d := range screen.AllowedDepths {
		if d.Depth != screen.RootDepth {
			continue
		}
		for i := range d.Visuals {
			if d.Visuals[i].VisualId == screen.RootVisual {
				visual = &d.Visuals[i]
				break
			}
		}
		if visual != nil {
			break
		}
	}
	if visual == nil {
		return pixelFormat{}, fmt.Errorf("root visual 0x%x not found in screen depths", screen.RootVisual)
	}
	bpp := 0
	pad := 32
	for _, pf := range setup.PixmapFormats {
		if pf.Depth == screen.RootDepth {
			bpp = int(pf.BitsPerPixel)
			pad = int(pf.ScanlinePad)
			break
		}
	}
	if bpp == 0 {
		bpp = 32
	}
	switch bpp {
	case 16, 24, 32:
	default:
		return pixelFormat{}, fmt.Errorf("unsupported root visual %d bpp (only 16/24/32 supported)", bpp)
	}
	if visual.RedMask == 0 || visual.GreenMask == 0 || visual.BlueMask == 0 {
		return pixelFormat{}, fmt.Errorf("root visual has incomplete RGB masks (r=%#x g=%#x b=%#x)", visual.RedMask, visual.GreenMask, visual.BlueMask)
	}
	return pixelFormat{
		bpp:         bpp,
		scanlinePad: pad,
		byteOrder:   setup.ImageByteOrder,
		rMask:       visual.RedMask,
		gMask:       visual.GreenMask,
		bMask:       visual.BlueMask,
	}, nil
}

func (pf pixelFormat) stride(width int) int {
	if pf.bpp <= 0 || width <= 0 {
		return 0
	}
	pad := pf.scanlinePad
	if pad <= 0 {
		pad = 32
	}
	rowBits := width * pf.bpp
	return ((rowBits + pad - 1) / pad) * pad / 8
}

func readPixmapPixel(data []byte, bpp int, order byte) uint32 {
	switch bpp {
	case 2:
		if order == xproto.ImageOrderMSBFirst {
			return uint32(data[0])<<8 | uint32(data[1])
		}
		return uint32(data[0]) | uint32(data[1])<<8
	case 3:
		if order == xproto.ImageOrderMSBFirst {
			return uint32(data[0])<<16 | uint32(data[1])<<8 | uint32(data[2])
		}
		return uint32(data[0]) | uint32(data[1])<<8 | uint32(data[2])<<16
	default:
		if order == xproto.ImageOrderMSBFirst {
			return uint32(data[0])<<24 | uint32(data[1])<<16 | uint32(data[2])<<8 | uint32(data[3])
		}
		return uint32(data[0]) | uint32(data[1])<<8 | uint32(data[2])<<16 | uint32(data[3])<<24
	}
}

func channel8(pixel, mask uint32) uint8 {
	if mask == 0 {
		return 0
	}
	shift := bits.TrailingZeros32(mask)
	val := uint64((pixel & mask) >> shift)
	maxVal := uint64(mask >> shift)
	if maxVal == 0 {
		return 0
	}
	return uint8((val*255 + maxVal/2) / maxVal)
}

// convertPixmap converts ZPixmap bytes in the connection's root visual format
// into an RGBA image starting at (0, 0).
func (c *Conn) convertPixmap(data []byte, w, h int) (*image.RGBA, error) {
	pf := c.pixelFmt
	if pf.bpp == 0 {
		return nil, fmt.Errorf("pixel format not initialized")
	}
	if pf.bpp != 16 && pf.bpp != 24 && pf.bpp != 32 {
		return nil, fmt.Errorf("unsupported pixel format %d bpp", pf.bpp)
	}
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("invalid image size %dx%d", w, h)
	}
	stride := pf.stride(w)
	need := stride * h
	if len(data) < need {
		return nil, fmt.Errorf("pixmap data too short: got %d, want %d (%dx%d, %d bpp)", len(data), need, w, h, pf.bpp)
	}
	bytesPerPixel := pf.bpp / 8
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		row := data[y*stride : y*stride+stride]
		for x := 0; x < w; x++ {
			off := x * bytesPerPixel
			pixel := readPixmapPixel(row[off:off+bytesPerPixel], bytesPerPixel, pf.byteOrder)
			o := img.PixOffset(x, y)
			img.Pix[o+0] = channel8(pixel, pf.rMask)
			img.Pix[o+1] = channel8(pixel, pf.gMask)
			img.Pix[o+2] = channel8(pixel, pf.bMask)
			img.Pix[o+3] = 0xff
		}
	}
	return img, nil
}

// Close releases MIT-SHM buffers and closes the underlying X11 connection.
func (c *Conn) Close() error {
	c.shmCap.close(c)
	if c.X != nil {
		c.X.Close()
	}
	return nil
}

// PrimaryMonitor returns the detected primary monitor bounds.
func (c *Conn) PrimaryMonitor() Monitor {
	return c.Monitor
}

func (c *Conn) internAtom(name string) (xproto.Atom, error) {
	reply, err := xproto.InternAtom(c.X, false, uint16(len(name)), name).Reply()
	if err != nil {
		return 0, fmt.Errorf("intern atom %q: %w", name, err)
	}
	return reply.Atom, nil
}

func (c *Conn) initAtoms() error {
	var err error
	if c.atomNetActiveWindow, err = c.internAtom("_NET_ACTIVE_WINDOW"); err != nil {
		return err
	}
	if c.atomNetWMName, err = c.internAtom("_NET_WM_NAME"); err != nil {
		return err
	}
	if c.atomUTF8String, err = c.internAtom("UTF8_STRING"); err != nil {
		return err
	}
	if c.atomNetClientList, err = c.internAtom("_NET_CLIENT_LIST"); err != nil {
		return err
	}
	if c.atomNetStackingList, err = c.internAtom("_NET_CLIENT_LIST_STACKING"); err != nil {
		return err
	}
	if c.atomNetWMState, err = c.internAtom("_NET_WM_STATE"); err != nil {
		return err
	}
	if c.atomNetWMStateHidden, err = c.internAtom("_NET_WM_STATE_HIDDEN"); err != nil {
		return err
	}
	if c.atomNetWMPID, err = c.internAtom("_NET_WM_PID"); err != nil {
		return err
	}
	if c.atomNetWMWindowType, err = c.internAtom("_NET_WM_WINDOW_TYPE"); err != nil {
		return err
	}
	if c.atomWindowTypeDock, err = c.internAtom("_NET_WM_WINDOW_TYPE_DOCK"); err != nil {
		return err
	}
	if c.atomWindowTypeDesk, err = c.internAtom("_NET_WM_WINDOW_TYPE_DESKTOP"); err != nil {
		return err
	}
	if c.atomWmState, err = c.internAtom("WM_STATE"); err != nil {
		return err
	}
	return nil
}

func (c *Conn) detectPrimaryMonitor() (Monitor, error) {
	if err := randr.Init(c.X); err != nil {
		return Monitor{}, err
	}

	res, err := randr.GetScreenResourcesCurrent(c.X, c.Root).Reply()
	if err != nil {
		return Monitor{}, err
	}

	var primaryOutput randr.Output
	if prim, err := randr.GetOutputPrimary(c.X, c.Root).Reply(); err == nil {
		primaryOutput = prim.Output
	}

	var firstActive *Monitor
	for _, output := range res.Outputs {
		info, err := randr.GetOutputInfo(c.X, output, res.ConfigTimestamp).Reply()
		if err != nil || info.Crtc == 0 || info.Connection != randr.ConnectionConnected {
			continue
		}
		crtc, err := randr.GetCrtcInfo(c.X, info.Crtc, res.ConfigTimestamp).Reply()
		if err != nil || crtc.Width == 0 || crtc.Height == 0 {
			continue
		}
		m := Monitor{
			Name:    string(info.Name),
			X:       int(crtc.X),
			Y:       int(crtc.Y),
			Width:   int(crtc.Width),
			Height:  int(crtc.Height),
			Primary: output == primaryOutput,
		}
		if m.Primary {
			return m, nil
		}
		if firstActive == nil {
			cp := m
			firstActive = &cp
		}
	}

	if firstActive != nil {
		return *firstActive, nil
	}
	return Monitor{}, fmt.Errorf("no active randr monitor found")
}

// RefreshKeymap queries the X server keyboard mapping and caches keysym -> keycode.
func (c *Conn) RefreshKeymap() error {
	countInt := int(c.maxKey) - int(c.minKey) + 1
	if countInt <= 0 {
		return fmt.Errorf("invalid keycode range [%d, %d]", c.minKey, c.maxKey)
	}
	if countInt > 255 {
		countInt = 255
	}
	count := byte(countInt)
	reply, err := xproto.GetKeyboardMapping(c.X, c.minKey, count).Reply()
	if err != nil {
		return fmt.Errorf("get keyboard mapping: %w", err)
	}

	per := int(reply.KeysymsPerKeycode)
	if per == 0 {
		return fmt.Errorf("empty keyboard mapping")
	}

	km := make(map[xproto.Keysym]KeyMapping, len(reply.Keysyms))
	var shiftKC xproto.Keycode

	// First pass: register unshifted keysyms (column 0) with highest priority.
	for i := 0; i < int(count); i++ {
		kc := c.minKey + xproto.Keycode(i)
		base := i * per
		if base >= len(reply.Keysyms) {
			break
		}
		ks := reply.Keysyms[base]
		if ks == 0 {
			continue
		}
		if ks == 0xffe1 && shiftKC == 0 { // XK_Shift_L
			shiftKC = kc
		}
		if ks == 0xffe2 && shiftKC == 0 { // XK_Shift_R fallback
			shiftKC = kc
		}
		if _, exists := km[ks]; !exists {
			km[ks] = KeyMapping{Keycode: kc, NeedShift: false}
		}
	}

	// Second pass: register shifted keysyms (column 1) if not already directly mapped.
	if per >= 2 {
		for i := 0; i < int(count); i++ {
			kc := c.minKey + xproto.Keycode(i)
			idx := i*per + 1
			if idx >= len(reply.Keysyms) {
				break
			}
			ks := reply.Keysyms[idx]
			if ks == 0 {
				continue
			}
			if _, exists := km[ks]; !exists {
				km[ks] = KeyMapping{Keycode: kc, NeedShift: true}
			}
		}
	}

	c.mu.Lock()
	c.keymap = km
	c.shiftKC = shiftKC
	c.mu.Unlock()
	return nil
}

// LookupKeysym looks up the physical keycode and shift requirement for a keysym.
func (c *Conn) LookupKeysym(ks xproto.Keysym) (KeyMapping, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.keymap[ks]
	return m, ok
}

// ShiftKeycode returns the cached Left Shift keycode.
func (c *Conn) ShiftKeycode() xproto.Keycode {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.shiftKC
}
