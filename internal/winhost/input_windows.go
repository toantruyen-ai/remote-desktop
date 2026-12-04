//go:build windows

package winhost

import (
	"sync"
	"unsafe"

	"remotewm/internal/proto"
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseeventfMove       = 0x0001
	mouseeventfLeftDown   = 0x0002
	mouseeventfLeftUp     = 0x0004
	mouseeventfRightDown  = 0x0008
	mouseeventfRightUp    = 0x0010
	mouseeventfMiddleDown = 0x0020
	mouseeventfMiddleUp   = 0x0040
	mouseeventfWheel      = 0x0800
	mouseeventfHWheel     = 0x1000
	mouseeventfAbsolute   = 0x8000

	keyeventfExtendedKey = 0x0001
	keyeventfKeyUp       = 0x0002

	mapvkVkToVsc = 0

	// ExtendedFlag may be OR-ed into a VK code by the viewer to force the
	// extended-key flag (e.g. numpad Enter vs. main Enter).
	ExtendedFlag = 0x100
)

type mouseInput struct {
	Dx, Dy    int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type keybdInput struct {
	Vk        uint16
	Scan      uint16
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

// The Win32 INPUT struct is a tagged union whose size is that of its largest
// member (MOUSEINPUT). Go's alignment rules reproduce the native layout:
// 40 bytes on 64-bit, 28 bytes on 32-bit.
type mouseINPUT struct {
	Type uint32
	Mi   mouseInput
}

type keybdINPUT struct {
	Type uint32
	Ki   keybdInput
	_    [8]byte
}

func sendInput(ptr unsafe.Pointer) {
	procSendInput.Call(1, uintptr(ptr), unsafe.Sizeof(mouseINPUT{}))
}

// Injector applies remote input events and remembers what is held down, so it
// can release everything when the viewer disconnects (no stuck keys).
type Injector struct {
	mu      sync.Mutex
	keys    map[uint16]bool
	buttons map[byte]bool
}

func NewInjector() *Injector {
	return &Injector{keys: map[uint16]bool{}, buttons: map[byte]bool{}}
}

// MouseMove moves the cursor; x and y are normalized 0..65535 over the primary screen.
func (in *Injector) MouseMove(x, y uint16) {
	mi := mouseINPUT{Type: inputMouse, Mi: mouseInput{
		Dx: int32(x), Dy: int32(y), Flags: mouseeventfMove | mouseeventfAbsolute,
	}}
	sendInput(unsafe.Pointer(&mi))
}

func (in *Injector) MouseButton(button byte, down bool) {
	var flag uint32
	switch button {
	case proto.ButtonLeft:
		flag = pick(down, mouseeventfLeftDown, mouseeventfLeftUp)
	case proto.ButtonRight:
		flag = pick(down, mouseeventfRightDown, mouseeventfRightUp)
	case proto.ButtonMiddle:
		flag = pick(down, mouseeventfMiddleDown, mouseeventfMiddleUp)
	default:
		return
	}
	in.mu.Lock()
	in.buttons[button] = down
	in.mu.Unlock()
	mi := mouseINPUT{Type: inputMouse, Mi: mouseInput{Flags: flag}}
	sendInput(unsafe.Pointer(&mi))
}

func (in *Injector) Wheel(dx, dy int16) {
	if dy != 0 {
		mi := mouseINPUT{Type: inputMouse, Mi: mouseInput{Flags: mouseeventfWheel, MouseData: uint32(int32(dy))}}
		sendInput(unsafe.Pointer(&mi))
	}
	if dx != 0 {
		mi := mouseINPUT{Type: inputMouse, Mi: mouseInput{Flags: mouseeventfHWheel, MouseData: uint32(int32(dx))}}
		sendInput(unsafe.Pointer(&mi))
	}
}

// Key presses or releases a Windows virtual key (optionally OR-ed with ExtendedFlag).
func (in *Injector) Key(code uint16, down bool) {
	in.mu.Lock()
	if down {
		in.keys[code] = true
	} else {
		delete(in.keys, code)
	}
	in.mu.Unlock()
	in.key(code, down)
}

func (in *Injector) key(code uint16, down bool) {
	vk := code & 0xFF
	flags := uint32(0)
	if code&ExtendedFlag != 0 || isExtended(vk) {
		flags |= keyeventfExtendedKey
	}
	if !down {
		flags |= keyeventfKeyUp
	}
	scan, _, _ := procMapVirtualKeyW.Call(uintptr(vk), mapvkVkToVsc)
	ki := keybdINPUT{Type: inputKeyboard, Ki: keybdInput{Vk: vk, Scan: uint16(scan), Flags: flags}}
	sendInput(unsafe.Pointer(&ki))
}

// ReleaseAll lifts every key and mouse button still held by the remote side.
func (in *Injector) ReleaseAll() {
	in.mu.Lock()
	keys := in.keys
	buttons := in.buttons
	in.keys = map[uint16]bool{}
	in.buttons = map[byte]bool{}
	in.mu.Unlock()
	for k := range keys {
		in.key(k, false)
	}
	for b, down := range buttons {
		if down {
			in.MouseButton(b, false)
		}
	}
}

func isExtended(vk uint16) bool {
	switch vk {
	case 0x21, 0x22, 0x23, 0x24, // PageUp, PageDown, End, Home
		0x25, 0x26, 0x27, 0x28, // arrows
		0x2C, 0x2D, 0x2E, // PrintScreen, Insert, Delete
		0x5B, 0x5C, 0x5D, // LWin, RWin, Apps
		0x6F,       // Numpad /
		0x90,       // NumLock
		0xA3, 0xA5: // RControl, RMenu (AltGr)
		return true
	}
	return false
}

func pick(c bool, a, b uint32) uint32 {
	if c {
		return a
	}
	return b
}

// Compile-time checks: both INPUT variants must have the native INPUT size
// (40 bytes on 64-bit, 28 on 32-bit), or SendInput rejects them.
var _ = [1]struct{}{}[unsafe.Sizeof(mouseINPUT{})-unsafe.Sizeof(keybdINPUT{})]
var _ = [1]struct{}{}[unsafe.Sizeof(mouseINPUT{})-(16+3*unsafe.Sizeof(uintptr(0)))]
