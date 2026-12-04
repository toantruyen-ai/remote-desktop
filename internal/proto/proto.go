// Package proto defines the wire protocol shared by agent (Windows) and viewer (Mac).
//
// Every message is framed as:
//
//	[type: 1 byte][length: 4 bytes big-endian][payload: length bytes]
package proto

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	// Handshake
	MsgChallenge byte = 1 // S→C: 32-byte random nonce
	MsgAuth      byte = 2 // C→S: HMAC-SHA256(password, nonce)
	MsgAuthOK    byte = 3 // S→C: empty
	MsgAuthFail  byte = 4 // S→C: empty

	// Server → client
	MsgFrame  byte = 10 // JPEG image of the full screen
	MsgStatus byte = 11 // UTF-8 text shown in the viewer; empty clears it
	MsgToast  byte = 12 // UTF-8 short notice shown for a few seconds

	// Client → server
	MsgMouseMove   byte = 20 // x u16, y u16 — normalized 0..65535 across the screen
	MsgMouseButton byte = 21 // button u8 (0=left,1=right,2=middle), down u8
	MsgWheel       byte = 22 // dx i16, dy i16 — in Windows WHEEL_DELTA units (120 = one notch)
	MsgKey         byte = 23 // vk u16 (Windows virtual-key code), down u8
	MsgFetchFiles  byte = 24 // ask the agent to send the files copied (Ctrl+C) on Windows

	// File transfer, either direction (see package xfer). A batch is sent
	// sequentially: BatchStart, then per file FileStart, FileData…, FileEnd,
	// then BatchEnd.
	MsgBatchStart byte = 30 // files u32, total bytes u64
	MsgFileStart  byte = 31 // size u64, then relative '/'-separated path (UTF-8)
	MsgFileData   byte = 32 // raw bytes
	MsgFileEnd    byte = 33 // empty
	MsgBatchEnd   byte = 34 // empty

	// Clipboard, either direction: [text length u32][UTF-8 text][PNG image].
	MsgClipboard byte = 40
)

const (
	ButtonLeft   = 0
	ButtonRight  = 1
	ButtonMiddle = 2
)

const maxPayload = 32 << 20 // 32 MiB

var ErrTooLarge = errors.New("proto: message too large")

// Write sends one framed message. Not safe for concurrent use; callers serialize.
func Write(w io.Writer, typ byte, payload []byte) error {
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	_, err := w.Write(payload)
	return err
}

// Read receives one framed message.
func Read(r io.Reader) (typ byte, payload []byte, err error) {
	var hdr [5]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > maxPayload {
		return 0, nil, ErrTooLarge
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return hdr[0], payload, nil
}

// AuthMAC computes the challenge response.
func AuthMAC(password string, nonce []byte) []byte {
	m := hmac.New(sha256.New, []byte(password))
	m.Write(nonce)
	return m.Sum(nil)
}

// ---- Event encoding helpers ----

func MouseMove(x, y uint16) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint16(b[0:], x)
	binary.BigEndian.PutUint16(b[2:], y)
	return b
}

func ParseMouseMove(p []byte) (x, y uint16, err error) {
	if len(p) != 4 {
		return 0, 0, fmt.Errorf("mousemove: bad len %d", len(p))
	}
	return binary.BigEndian.Uint16(p[0:]), binary.BigEndian.Uint16(p[2:]), nil
}

func MouseButton(button byte, down bool) []byte {
	return []byte{button, boolByte(down)}
}

func ParseMouseButton(p []byte) (button byte, down bool, err error) {
	if len(p) != 2 {
		return 0, false, fmt.Errorf("mousebutton: bad len %d", len(p))
	}
	return p[0], p[1] != 0, nil
}

func Wheel(dx, dy int16) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint16(b[0:], uint16(dx))
	binary.BigEndian.PutUint16(b[2:], uint16(dy))
	return b
}

func ParseWheel(p []byte) (dx, dy int16, err error) {
	if len(p) != 4 {
		return 0, 0, fmt.Errorf("wheel: bad len %d", len(p))
	}
	return int16(binary.BigEndian.Uint16(p[0:])), int16(binary.BigEndian.Uint16(p[2:])), nil
}

func Key(vk uint16, down bool) []byte {
	b := make([]byte, 3)
	binary.BigEndian.PutUint16(b[0:], vk)
	b[2] = boolByte(down)
	return b
}

func ParseKey(p []byte) (vk uint16, down bool, err error) {
	if len(p) != 3 {
		return 0, false, fmt.Errorf("key: bad len %d", len(p))
	}
	return binary.BigEndian.Uint16(p[0:]), p[2] != 0, nil
}

func boolByte(b bool) byte {
	if b {
		return 1
	}
	return 0
}
