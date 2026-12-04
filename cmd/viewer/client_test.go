package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/tls"
	"image"
	"image/color"
	"image/jpeg"
	"path/filepath"
	"testing"
	"time"

	"remotewm/internal/proto"
)

// fakeAgent speaks the agent side of the protocol over TLS on loopback.
func fakeAgent(t *testing.T, password string) (addr, fp string, events chan [2]any) {
	t.Helper()
	cert, fp, err := proto.LoadOrCreateCert(filepath.Join(t.TempDir(), "agent.pem"))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	events = make(chan [2]any, 16)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		nonce := bytes.Repeat([]byte{7}, 32)
		proto.Write(conn, proto.MsgChallenge, nonce)
		_, mac, err := proto.Read(conn)
		if err != nil || !hmac.Equal(mac, proto.AuthMAC(password, nonce)) {
			proto.Write(conn, proto.MsgAuthFail, nil)
			return
		}
		proto.Write(conn, proto.MsgAuthOK, nil)

		img := image.NewRGBA(image.Rect(0, 0, 64, 32))
		for i := range img.Pix {
			img.Pix[i] = 200
		}
		img.Set(0, 0, color.RGBA{255, 0, 0, 255})
		var buf bytes.Buffer
		jpeg.Encode(&buf, img, nil)
		proto.Write(conn, proto.MsgFrame, buf.Bytes())

		for {
			typ, p, err := proto.Read(conn)
			if err != nil {
				return
			}
			events <- [2]any{typ, p}
		}
	}()
	return ln.Addr().String(), fp, events
}

func TestClientEndToEnd(t *testing.T) {
	addr, fp, events := fakeAgent(t, "s3cret!")
	c := &client{addr: addr, password: "s3cret!", pin: fp}
	go c.connectOnce()

	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		f := c.pending
		c.mu.Unlock()
		if f != nil {
			if f.Rect.Dx() != 64 || f.Rect.Dy() != 32 {
				t.Fatalf("frame size %v", f.Rect)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no frame received")
		}
		time.Sleep(10 * time.Millisecond)
	}

	c.send(proto.MsgKey, proto.Key(0x41, true))
	select {
	case ev := <-events:
		vk, down, err := proto.ParseKey(ev[1].([]byte))
		if ev[0].(byte) != proto.MsgKey || err != nil || vk != 0x41 || !down {
			t.Fatalf("bad event %v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("event not delivered")
	}
}

func TestWrongPassword(t *testing.T) {
	addr, fp, _ := fakeAgent(t, "right-pass")
	c := &client{addr: addr, password: "wrong-pass", pin: fp}
	if err := c.connectOnce(); err != errAuth {
		t.Fatalf("want errAuth, got %v", err)
	}
}

func TestFingerprintMismatch(t *testing.T) {
	addr, _, _ := fakeAgent(t, "pw")
	c := &client{addr: addr, password: "pw", pin: "DEAD:BEEF"}
	if err := c.connectOnce(); err == nil {
		t.Fatal("expected TLS pin failure")
	}
}

func TestKeymap(t *testing.T) {
	m := buildKeymap(true)
	if len(m) < 100 {
		t.Fatalf("keymap too small: %d", len(m))
	}
}
