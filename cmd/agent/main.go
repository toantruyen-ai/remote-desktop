//go:build windows

// Command agent runs on the Windows machine: it streams the screen to a viewer
// and applies the viewer's mouse and keyboard input.
package main

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/tls"
	"flag"
	"fmt"
	"image"
	"image/jpeg"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"remotewm/internal/proto"
	"remotewm/internal/winhost"
)

var (
	listenAddr = flag.String("listen", ":7070", "address to listen on")
	password   = flag.String("password", os.Getenv("REMOTEWM_PASSWORD"), "shared password (or env REMOTEWM_PASSWORD)")
	fps        = flag.Int("fps", 20, "max frames per second")
	quality    = flag.Int("quality", 70, "JPEG quality 1-100")
	scale      = flag.Float64("scale", 1.0, "downscale factor for the stream, e.g. 0.5 (0 < scale <= 1)")
)

func main() {
	flag.Parse()
	if len(*password) < 6 {
		log.Fatal("set a password of at least 6 characters with -password or REMOTEWM_PASSWORD")
	}
	winhost.InitDPI()

	cfgDir, err := os.UserConfigDir()
	if err != nil {
		cfgDir = "."
	}
	cert, fp, err := proto.LoadOrCreateCert(filepath.Join(cfgDir, "remotewm", "agent.pem"))
	if err != nil {
		log.Fatalf("certificate: %v", err)
	}
	ln, err := tls.Listen("tcp", *listenAddr, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
	})
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	w, h := winhost.ScreenSize()
	log.Printf("agent listening on %s (screen %dx%d)", *listenAddr, w, h)
	log.Printf("certificate fingerprint: %s", fp)
	for _, ip := range localIPs() {
		log.Printf("  connect from the Mac with: viewer -addr %s%s", ip, portOf(*listenAddr))
	}

	inj := winhost.NewInjector()
	var (
		mu      sync.Mutex
		current net.Conn
	)
	for {
		conn, err := ln.Accept()
		if err != nil {
			log.Printf("accept: %v", err)
			continue
		}
		go func() {
			if err := handshake(conn); err != nil {
				log.Printf("%s: auth failed: %v", conn.RemoteAddr(), err)
				conn.Close()
				return
			}
			// A newly authenticated viewer replaces the previous one.
			mu.Lock()
			if current != nil {
				current.Close()
			}
			current = conn
			mu.Unlock()

			log.Printf("%s: connected", conn.RemoteAddr())
			err := serve(conn, inj)
			inj.ReleaseAll()
			log.Printf("%s: disconnected: %v", conn.RemoteAddr(), err)

			mu.Lock()
			if current == conn {
				current = nil
			}
			mu.Unlock()
		}()
	}
}

func handshake(conn net.Conn) error {
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	defer conn.SetDeadline(time.Time{})

	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	if err := proto.Write(conn, proto.MsgChallenge, nonce); err != nil {
		return err
	}
	typ, mac, err := proto.Read(conn)
	if err != nil {
		return err
	}
	if typ != proto.MsgAuth || !hmac.Equal(mac, proto.AuthMAC(*password, nonce)) {
		time.Sleep(time.Second) // slow down guessing
		proto.Write(conn, proto.MsgAuthFail, nil)
		return fmt.Errorf("wrong password")
	}
	return proto.Write(conn, proto.MsgAuthOK, nil)
}

func serve(conn net.Conn, inj *winhost.Injector) error {
	defer conn.Close()
	errc := make(chan error, 2)
	done := make(chan struct{})
	defer close(done)

	go func() { errc <- streamScreen(conn, done) }()
	go func() { errc <- readInput(conn, inj) }()
	return <-errc
}

func streamScreen(conn net.Conn, done <-chan struct{}) error {
	var (
		capr winhost.Capturer
		img  *image.RGBA
		prev []byte
		buf  bytes.Buffer
	)
	defer capr.Close()
	bw := bufio.NewWriterSize(conn, 256<<10)

	interval := time.Second / time.Duration(max(1, *fps))
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	lastSent := time.Time{}

	for {
		select {
		case <-done:
			return nil
		case <-ticker.C:
		}
		var err error
		img, err = capr.Capture(img, *scale)
		if err != nil {
			continue // e.g. secure desktop; try again next tick
		}
		// Skip unchanged frames, but resend at least every 2s as a keepalive.
		if prev != nil && bytes.Equal(prev, img.Pix) && time.Since(lastSent) < 2*time.Second {
			continue
		}
		prev = append(prev[:0], img.Pix...)

		buf.Reset()
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: *quality}); err != nil {
			return err
		}
		conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if err := proto.Write(bw, proto.MsgFrame, buf.Bytes()); err != nil {
			return err
		}
		if err := bw.Flush(); err != nil {
			return err
		}
		lastSent = time.Now()
	}
}

func readInput(conn net.Conn, inj *winhost.Injector) error {
	br := bufio.NewReader(conn)
	for {
		typ, p, err := proto.Read(br)
		if err != nil {
			return err
		}
		switch typ {
		case proto.MsgMouseMove:
			if x, y, err := proto.ParseMouseMove(p); err == nil {
				inj.MouseMove(x, y)
			}
		case proto.MsgMouseButton:
			if b, down, err := proto.ParseMouseButton(p); err == nil {
				inj.MouseButton(b, down)
			}
		case proto.MsgWheel:
			if dx, dy, err := proto.ParseWheel(p); err == nil {
				inj.Wheel(dx, dy)
			}
		case proto.MsgKey:
			if vk, down, err := proto.ParseKey(p); err == nil {
				inj.Key(vk, down)
			}
		}
	}
}

func localIPs() []string {
	var out []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && !ipn.IP.IsLoopback() {
			out = append(out, ipn.IP.String())
		}
	}
	return out
}

func portOf(addr string) string {
	if _, port, err := net.SplitHostPort(addr); err == nil {
		return ":" + port
	}
	return ""
}
