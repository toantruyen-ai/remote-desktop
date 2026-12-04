//go:build windows

// Package winhost captures the screen and injects input on Windows.
package winhost

import (
	"errors"
	"fmt"
	"image"
	"syscall"
	"unsafe"
)

var (
	user32 = syscall.NewLazyDLL("user32.dll")
	gdi32  = syscall.NewLazyDLL("gdi32.dll")

	procGetDC                         = user32.NewProc("GetDC")
	procReleaseDC                     = user32.NewProc("ReleaseDC")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procSendInput                     = user32.NewProc("SendInput")
	procMapVirtualKeyW                = user32.NewProc("MapVirtualKeyW")
	procCreateCompatibleDC            = gdi32.NewProc("CreateCompatibleDC")
	procCreateDIBSection              = gdi32.NewProc("CreateDIBSection")
	procSelectObject                  = gdi32.NewProc("SelectObject")
	procBitBlt                        = gdi32.NewProc("BitBlt")
	procDeleteObject                  = gdi32.NewProc("DeleteObject")
	procDeleteDC                      = gdi32.NewProc("DeleteDC")
	procGdiFlush                      = gdi32.NewProc("GdiFlush")
)

const (
	smCxScreen = 0
	smCyScreen = 1

	srcCopy    = 0x00CC0020
	captureBlt = 0x40000000

	biRGB        = 0
	dibRGBColors = 0
)

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [1]uint32
}

// InitDPI makes the process DPI-aware so GDI reports and captures real pixels
// instead of a scaled-down virtualized screen. Call once at startup.
func InitDPI() {
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4 (Windows 10 1703+)
	if procSetProcessDpiAwarenessContext.Find() == nil {
		if r, _, _ := procSetProcessDpiAwarenessContext.Call(^uintptr(3)); r != 0 {
			return
		}
	}
	procSetProcessDPIAware.Call()
}

// ScreenSize returns the primary monitor size in physical pixels.
func ScreenSize() (w, h int) {
	cx, _, _ := procGetSystemMetrics.Call(smCxScreen)
	cy, _, _ := procGetSystemMetrics.Call(smCyScreen)
	return int(int32(cx)), int(int32(cy))
}

// Capturer grabs the primary monitor using GDI into a reusable DIB section.
type Capturer struct {
	w, h   int
	memDC  uintptr
	bitmap uintptr
	oldObj uintptr
	bits   []byte // BGRA, top-down, owned by the DIB section
}

func (c *Capturer) Close() {
	if c.memDC != 0 {
		procSelectObject.Call(c.memDC, c.oldObj)
		procDeleteDC.Call(c.memDC)
		c.memDC = 0
	}
	if c.bitmap != 0 {
		procDeleteObject.Call(c.bitmap)
		c.bitmap = 0
	}
	c.bits = nil
}

func (c *Capturer) setup(w, h int) error {
	c.Close()
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return errors.New("GetDC failed")
	}
	defer procReleaseDC.Call(0, screenDC)

	memDC, _, _ := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return errors.New("CreateCompatibleDC failed")
	}
	var bi bitmapInfo
	bi.Header.Size = uint32(unsafe.Sizeof(bi.Header))
	bi.Header.Width = int32(w)
	bi.Header.Height = -int32(h) // negative = top-down rows
	bi.Header.Planes = 1
	bi.Header.BitCount = 32
	bi.Header.Compression = biRGB

	var ptr unsafe.Pointer
	bmp, _, _ := procCreateDIBSection.Call(screenDC, uintptr(unsafe.Pointer(&bi)), dibRGBColors,
		uintptr(unsafe.Pointer(&ptr)), 0, 0)
	if bmp == 0 || ptr == nil {
		procDeleteDC.Call(memDC)
		return errors.New("CreateDIBSection failed")
	}
	old, _, _ := procSelectObject.Call(memDC, bmp)

	c.w, c.h = w, h
	c.memDC, c.bitmap, c.oldObj = memDC, bmp, old
	c.bits = unsafe.Slice((*byte)(ptr), w*h*4)
	return nil
}

// Capture grabs the screen and writes it, scaled by `scale` (0 < scale <= 1),
// into dst, reallocating dst if its size does not match. It returns dst.
func (c *Capturer) Capture(dst *image.RGBA, scale float64) (*image.RGBA, error) {
	w, h := ScreenSize()
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("bad screen size %dx%d", w, h)
	}
	if w != c.w || h != c.h || c.memDC == 0 {
		if err := c.setup(w, h); err != nil {
			return nil, err
		}
	}

	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, errors.New("GetDC failed")
	}
	r, _, _ := procBitBlt.Call(c.memDC, 0, 0, uintptr(w), uintptr(h), screenDC, 0, 0, srcCopy|captureBlt)
	procReleaseDC.Call(0, screenDC)
	if r == 0 {
		// Typically happens on the secure desktop (UAC prompt, lock screen).
		return nil, errors.New("BitBlt failed")
	}
	procGdiFlush.Call()

	if scale <= 0 || scale > 1 {
		scale = 1
	}
	ow, oh := int(float64(w)*scale), int(float64(h)*scale)
	if ow < 1 {
		ow = 1
	}
	if oh < 1 {
		oh = 1
	}
	if dst == nil || dst.Rect.Dx() != ow || dst.Rect.Dy() != oh {
		dst = image.NewRGBA(image.Rect(0, 0, ow, oh))
	}

	src := c.bits
	out := dst.Pix
	if ow == w && oh == h {
		for i := 0; i < len(src); i += 4 {
			out[i+0] = src[i+2]
			out[i+1] = src[i+1]
			out[i+2] = src[i+0]
			out[i+3] = 0xFF
		}
		return dst, nil
	}
	// Nearest-neighbour downscale + BGRA→RGBA in one pass.
	for y := 0; y < oh; y++ {
		sy := y * h / oh
		srow := src[sy*w*4:]
		drow := out[y*dst.Stride:]
		for x := 0; x < ow; x++ {
			sx := (x * w / ow) * 4
			d := x * 4
			drow[d+0] = srow[sx+2]
			drow[d+1] = srow[sx+1]
			drow[d+2] = srow[sx+0]
			drow[d+3] = 0xFF
		}
	}
	return dst, nil
}
