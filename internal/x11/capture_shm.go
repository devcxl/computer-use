package x11

import (
	"fmt"
	"image"
	"sync"

	"github.com/jezek/xgb/shm"
	"github.com/jezek/xgb/xproto"
	"golang.org/x/sys/unix"
)

// shmCapture manages a reusable MIT-SHM shared memory segment for zero-copy X11 screen capture.
// Falls back cleanly to standard xproto.GetImage if MIT-SHM is unavailable or fails.
type shmCapture struct {
	mu      sync.Mutex
	inited  bool
	enabled bool
	seg     shm.Seg
	shmID   int
	buf     []byte
	width   int
	height  int
}

func (s *shmCapture) ensureBuffer(c *Conn, w, h int) ([]byte, shm.Seg, error) {
	need := w * h * 4
	if need <= 0 {
		return nil, 0, fmt.Errorf("invalid shm size %dx%d", w, h)
	}

	if !s.inited {
		s.inited = true
		if err := shm.Init(c.X); err != nil {
			s.enabled = false
			return nil, 0, err
		}
		if _, err := shm.QueryVersion(c.X).Reply(); err != nil {
			s.enabled = false
			return nil, 0, err
		}
		s.enabled = true
	}
	if !s.enabled {
		return nil, 0, fmt.Errorf("MIT-SHM unavailable")
	}

	if s.buf != nil && s.width == w && s.height == h {
		return s.buf, s.seg, nil
	}

	// Reallocate segment if dimensions changed.
	s.releaseLocked(c)

	shmID, err := unix.SysvShmGet(unix.IPC_PRIVATE, need, unix.IPC_CREAT|0o600)
	if err != nil {
		s.enabled = false
		return nil, 0, fmt.Errorf("shmget: %w", err)
	}

	buf, err := unix.SysvShmAttach(shmID, 0, 0)
	if err != nil {
		_, _ = unix.SysvShmCtl(shmID, unix.IPC_RMID, nil)
		s.enabled = false
		return nil, 0, fmt.Errorf("shmat: %w", err)
	}

	seg, err := shm.NewSegId(c.X)
	if err != nil {
		_ = unix.SysvShmDetach(buf)
		_, _ = unix.SysvShmCtl(shmID, unix.IPC_RMID, nil)
		s.enabled = false
		return nil, 0, fmt.Errorf("shm NewSegId: %w", err)
	}

	if err := shm.AttachChecked(c.X, seg, uint32(shmID), false).Check(); err != nil {
		_ = unix.SysvShmDetach(buf)
		_, _ = unix.SysvShmCtl(shmID, unix.IPC_RMID, nil)
		s.enabled = false
		return nil, 0, fmt.Errorf("shm Attach: %w", err)
	}

	// Mark segment for automatic kernel removal once both Xorg and this process detach
	// (guarantees zero SysV SHM leaks even if the process is SIGKILLed).
	_, _ = unix.SysvShmCtl(shmID, unix.IPC_RMID, nil)

	s.seg = seg
	s.shmID = shmID
	s.buf = buf
	s.width = w
	s.height = h
	return s.buf, s.seg, nil
}

func (s *shmCapture) releaseLocked(c *Conn) {
	if s.buf != nil {
		if c != nil && c.X != nil && s.seg != 0 {
			_ = shm.DetachChecked(c.X, s.seg).Check()
		}
		_ = unix.SysvShmDetach(s.buf)
		s.buf = nil
		s.seg = 0
		s.shmID = 0
		s.width = 0
		s.height = 0
	}
}

func (s *shmCapture) close(c *Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseLocked(c)
}

func (c *Conn) captureMonitorSHM(mon Monitor) (*image.RGBA, error) {
	c.shmCap.mu.Lock()
	defer c.shmCap.mu.Unlock()

	buf, seg, err := c.shmCap.ensureBuffer(c, mon.Width, mon.Height)
	if err != nil {
		return nil, err
	}

	reply, err := shm.GetImage(
		c.X,
		xproto.Drawable(c.Root),
		int16(mon.X),
		int16(mon.Y),
		uint16(mon.Width),
		uint16(mon.Height),
		0xffffffff,
		byte(xproto.ImageFormatZPixmap),
		seg,
		0,
	).Reply()
	if err != nil {
		c.shmCap.enabled = false
		c.shmCap.releaseLocked(c)
		return nil, fmt.Errorf("shm GetImage: %w", err)
	}

	expected := mon.Width * mon.Height * 4
	if int(reply.Size) < expected || len(buf) < expected {
		c.shmCap.enabled = false
		c.shmCap.releaseLocked(c)
		return nil, fmt.Errorf("unexpected shm GetImage size %d < %d", reply.Size, expected)
	}

	img := image.NewRGBA(image.Rect(0, 0, mon.Width, mon.Height))
	bgrxToRGBA(img.Pix[:expected:expected], buf[:expected:expected])
	return img, nil
}

// bgrxToRGBA converts X11 little-endian 32-bit ZPixmap BGRX bytes to RGBA bytes.
func bgrxToRGBA(dst, src []byte) {
	n := len(dst)
	if len(src) < n {
		n = len(src)
	}
	n &^= 3
	dst = dst[:n:n]
	src = src[:n:n]
	for i := 0; i < n; i += 4 {
		dst[i+0] = src[i+2] // R
		dst[i+1] = src[i+1] // G
		dst[i+2] = src[i+0] // B
		dst[i+3] = 0xff     // A
	}
}
