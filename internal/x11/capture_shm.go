package x11

import (
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/jezek/xgb/shm"
	"github.com/jezek/xgb/xproto"
	"golang.org/x/sys/unix"
)

// shmCapture manages a reusable MIT-SHM shared memory segment for zero-copy X11 screen capture.
// Falls back cleanly to standard xproto.GetImage if MIT-SHM is unavailable or fails.
type shmCapture struct {
	mu            sync.Mutex
	inited        bool
	enabled       bool
	seg           shm.Seg
	shmID         int
	buf           []byte
	width         int
	height        int
	disabledUntil time.Time
}

const shmRetryInterval = 5 * time.Second

func (s *shmCapture) disable() {
	s.enabled = false
	s.inited = false
	s.disabledUntil = time.Now().Add(shmRetryInterval)
}

func (s *shmCapture) ensureBuffer(c *Conn, w, h int) ([]byte, shm.Seg, error) {
	need := c.pixelFmt.stride(w) * h
	if need <= 0 {
		return nil, 0, fmt.Errorf("invalid shm size %dx%d", w, h)
	}

	if !s.enabled {
		if time.Now().Before(s.disabledUntil) {
			return nil, 0, fmt.Errorf("MIT-SHM temporarily unavailable")
		}
		s.enabled = true
	}
	if !s.inited {
		if err := shm.Init(c.X); err != nil {
			s.disable()
			return nil, 0, err
		}
		if _, err := shm.QueryVersion(c.X).Reply(); err != nil {
			s.disable()
			return nil, 0, err
		}
		s.inited = true
	}

	if s.buf != nil && s.width == w && s.height == h {
		return s.buf, s.seg, nil
	}

	// Reallocate segment if dimensions changed.
	s.releaseLocked(c)

	shmID, err := unix.SysvShmGet(unix.IPC_PRIVATE, need, unix.IPC_CREAT|0o600)
	if err != nil {
		s.disable()
		return nil, 0, fmt.Errorf("shmget: %w", err)
	}

	buf, err := unix.SysvShmAttach(shmID, 0, 0)
	if err != nil {
		_, _ = unix.SysvShmCtl(shmID, unix.IPC_RMID, nil)
		s.disable()
		return nil, 0, fmt.Errorf("shmat: %w", err)
	}

	seg, err := shm.NewSegId(c.X)
	if err != nil {
		_ = unix.SysvShmDetach(buf)
		_, _ = unix.SysvShmCtl(shmID, unix.IPC_RMID, nil)
		s.disable()
		return nil, 0, fmt.Errorf("shm NewSegId: %w", err)
	}

	if err := shm.AttachChecked(c.X, seg, uint32(shmID), false).Check(); err != nil {
		_ = unix.SysvShmDetach(buf)
		_, _ = unix.SysvShmCtl(shmID, unix.IPC_RMID, nil)
		s.disable()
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
		c.shmCap.disable()
		c.shmCap.releaseLocked(c)
		return nil, fmt.Errorf("shm GetImage: %w", err)
	}

	expected := c.pixelFmt.stride(mon.Width) * mon.Height
	if int(reply.Size) < expected || len(buf) < expected {
		c.shmCap.disable()
		c.shmCap.releaseLocked(c)
		return nil, fmt.Errorf("unexpected shm GetImage size %d < %d", reply.Size, expected)
	}
	return c.convertPixmap(buf[:expected], mon.Width, mon.Height)
}
