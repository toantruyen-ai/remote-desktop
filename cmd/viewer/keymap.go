package main

import "github.com/hajimehoshi/ebiten/v2"

// Windows virtual-key codes for the keys the viewer forwards.
// A value OR-ed with extFlag tells the agent to set KEYEVENTF_EXTENDEDKEY.
const extFlag = 0x100

const (
	vkLShift   = 0xA0
	vkRShift   = 0xA1
	vkLControl = 0xA2
	vkRControl = 0xA3
	vkLMenu    = 0xA4 // Alt
	vkRMenu    = 0xA5
	vkLWin     = 0x5B
	vkRWin     = 0x5C
)

var baseKeymap = map[ebiten.Key]uint16{
	ebiten.KeyEnter:         0x0D,
	ebiten.KeyEscape:        0x1B,
	ebiten.KeyBackspace:     0x08,
	ebiten.KeyTab:           0x09,
	ebiten.KeySpace:         0x20,
	ebiten.KeyMinus:         0xBD,
	ebiten.KeyEqual:         0xBB,
	ebiten.KeyBracketLeft:   0xDB,
	ebiten.KeyBracketRight:  0xDD,
	ebiten.KeyBackslash:     0xDC,
	ebiten.KeySemicolon:     0xBA,
	ebiten.KeyQuote:         0xDE,
	ebiten.KeyBackquote:     0xC0,
	ebiten.KeyComma:         0xBC,
	ebiten.KeyPeriod:        0xBE,
	ebiten.KeySlash:         0xBF,
	ebiten.KeyIntlBackslash: 0xE2,

	ebiten.KeyCapsLock:    0x14,
	ebiten.KeyScrollLock:  0x91,
	ebiten.KeyNumLock:     0x90,
	ebiten.KeyPrintScreen: 0x2C,
	ebiten.KeyPause:       0x13,
	ebiten.KeyInsert:      0x2D,
	ebiten.KeyDelete:      0x2E,
	ebiten.KeyHome:        0x24,
	ebiten.KeyEnd:         0x23,
	ebiten.KeyPageUp:      0x21,
	ebiten.KeyPageDown:    0x22,
	ebiten.KeyArrowLeft:   0x25,
	ebiten.KeyArrowUp:     0x26,
	ebiten.KeyArrowRight:  0x27,
	ebiten.KeyArrowDown:   0x28,
	ebiten.KeyContextMenu: 0x5D,

	ebiten.KeyNumpadDecimal:  0x6E,
	ebiten.KeyNumpadDivide:   0x6F,
	ebiten.KeyNumpadMultiply: 0x6A,
	ebiten.KeyNumpadSubtract: 0x6D,
	ebiten.KeyNumpadAdd:      0x6B,
	ebiten.KeyNumpadEnter:    0x0D | extFlag,

	ebiten.KeyShiftLeft:    vkLShift,
	ebiten.KeyShiftRight:   vkRShift,
	ebiten.KeyControlLeft:  vkLControl,
	ebiten.KeyControlRight: vkRControl,
	ebiten.KeyAltLeft:      vkLMenu,
	ebiten.KeyAltRight:     vkRMenu,
	ebiten.KeyMetaLeft:     vkLWin,
	ebiten.KeyMetaRight:    vkRWin,
}

// buildKeymap returns the ebiten→VK table. With macStyle, Cmd acts as Ctrl
// (so Cmd+C / Cmd+V copy and paste on Windows) and Ctrl acts as the Win key.
func buildKeymap(macStyle bool) map[ebiten.Key]uint16 {
	m := make(map[ebiten.Key]uint16, len(baseKeymap)+80)
	for k, v := range baseKeymap {
		m[k] = v
	}
	// Listed explicitly: ebiten's Key enum order is not guaranteed to be contiguous.
	letters := []ebiten.Key{ebiten.KeyA, ebiten.KeyB, ebiten.KeyC, ebiten.KeyD, ebiten.KeyE, ebiten.KeyF,
		ebiten.KeyG, ebiten.KeyH, ebiten.KeyI, ebiten.KeyJ, ebiten.KeyK, ebiten.KeyL, ebiten.KeyM,
		ebiten.KeyN, ebiten.KeyO, ebiten.KeyP, ebiten.KeyQ, ebiten.KeyR, ebiten.KeyS, ebiten.KeyT,
		ebiten.KeyU, ebiten.KeyV, ebiten.KeyW, ebiten.KeyX, ebiten.KeyY, ebiten.KeyZ}
	for i, k := range letters {
		m[k] = uint16('A' + i)
	}
	digits := []ebiten.Key{ebiten.KeyDigit0, ebiten.KeyDigit1, ebiten.KeyDigit2, ebiten.KeyDigit3,
		ebiten.KeyDigit4, ebiten.KeyDigit5, ebiten.KeyDigit6, ebiten.KeyDigit7, ebiten.KeyDigit8, ebiten.KeyDigit9}
	for i, k := range digits {
		m[k] = uint16('0' + i)
	}
	numpad := []ebiten.Key{ebiten.KeyNumpad0, ebiten.KeyNumpad1, ebiten.KeyNumpad2, ebiten.KeyNumpad3,
		ebiten.KeyNumpad4, ebiten.KeyNumpad5, ebiten.KeyNumpad6, ebiten.KeyNumpad7, ebiten.KeyNumpad8, ebiten.KeyNumpad9}
	for i, k := range numpad {
		m[k] = uint16(0x60 + i)
	}
	fkeys := []ebiten.Key{ebiten.KeyF1, ebiten.KeyF2, ebiten.KeyF3, ebiten.KeyF4, ebiten.KeyF5, ebiten.KeyF6,
		ebiten.KeyF7, ebiten.KeyF8, ebiten.KeyF9, ebiten.KeyF10, ebiten.KeyF11, ebiten.KeyF12,
		ebiten.KeyF13, ebiten.KeyF14, ebiten.KeyF15, ebiten.KeyF16, ebiten.KeyF17, ebiten.KeyF18,
		ebiten.KeyF19, ebiten.KeyF20, ebiten.KeyF21, ebiten.KeyF22, ebiten.KeyF23, ebiten.KeyF24}
	for i, k := range fkeys {
		m[k] = uint16(0x70 + i)
	}
	if macStyle {
		m[ebiten.KeyMetaLeft] = vkLControl
		m[ebiten.KeyMetaRight] = vkRControl
		m[ebiten.KeyControlLeft] = vkLWin
		m[ebiten.KeyControlRight] = vkRWin
	}
	return m
}

func isModifierVK(vk uint16) bool {
	switch vk {
	case vkLShift, vkRShift, vkLControl, vkRControl, vkLMenu, vkRMenu, vkLWin, vkRWin, 0x14:
		return true
	}
	return false
}
