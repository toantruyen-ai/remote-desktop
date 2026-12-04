//go:build windows

// Command agent runs on the Windows machine: it streams the screen to a viewer
// and applies the viewer's mouse and keyboard input.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/jpeg"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"remotewm/internal/clipsync"
	"remotewm/internal/proto"
	"remotewm/internal/winhost"
	"remotewm/internal/xfer"
)

var (
	listenAddr = flag.String("listen", ":7070", "address to listen on")
	password   = flag.String("password", os.Getenv("REMOTEWM_PASSWORD"), "optional password (or env REMOTEWM_PASSWORD); empty = no password")
	fps        = flag.Int("fps", 20, "max frames per second")
	quality    = flag.Int("quality", 70, "JPEG quality 1-100")
	scale      = flag.Float64("scale", 1.0, "downscale factor for the stream, e.g. 0.5 (0 < scale <= 1)")

	install    = flag.Bool("install", false, "save these settings and start the agent automatically at Windows logon")
	uninstall  = flag.Bool("uninstall", false, "stop starting at logon and delete the saved settings")
	background = flag.Bool("background", false, "run without a console window, logging to %AppData%\\remotewm\\agent.log (used by autostart)")

	updateRepo  = flag.String("update-repo", "toantruyen-ai/remote-desktop", "GitHub repo whose releases provide updates")
	noUpdate    = flag.Bool("no-update", false, "do not update automatically")
	showVersion = flag.Bool("version", false, "print the version and exit")
)

// clipboardOK is set when the Windows clipboard can be used.
var clipboardOK bool

// activePeer is the connected viewer, if any (for update notices).
var activePeer atomic.Pointer[peer]

func notifyViewer(msg string) {
	if p := activePeer.Load(); p != nil {
		p.toast(msg)
	}
}

func main() {
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	explicit := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })

	if *uninstall {
		if err := uninstallAutostart(); err != nil {
			log.Fatalf("uninstall: %v", err)
		}
		fmt.Println("Autostart removed and saved settings deleted. A copy already running keeps running until you sign out or end it in Task Manager.")
		return
	}
	if *background {
		goBackground()
	}
	if err := loadConfig(explicit); err != nil {
		log.Fatalf("config: %v", err)
	}
	if *install {
		elevated, err := installAutostart()
		if err != nil {
			log.Fatalf("install: %v", err)
		}
		log.Printf("settings saved to %s", configPath())
		log.Printf("keep agent.exe where it is now; if you move it, run -install again")
		if elevated {
			// Hand over to the task so the agent keeps running with admin
			// rights after this window is closed.
			stopOtherAgents()
			if err := startTask(); err != nil {
				log.Fatalf("installed, but could not start the task now: %v (it will start at next logon)", err)
			}
			log.Printf("autostart installed WITH administrator rights (Task Scheduler task %q)", taskName)
			log.Printf("the agent is now running in the background; log: %s", filepath.Join(appDir(), "agent.log"))
			return
		}
		log.Printf("autostart installed WITHOUT administrator rights: admin apps (and anything they keep in front) cannot be controlled")
		log.Printf("to fix: open PowerShell with 'Run as administrator' and run: .\\agent.exe -install")
	}
	winhost.InitDPI()
	if err := clipsync.Init(); err != nil {
		log.Printf("clipboard sync off: %v", err)
	} else {
		clipboardOK = true
	}

	// Retry for a while: right after an update the previous version may
	// still hold the port for a moment.
	var ln net.Listener
	var err error
	for i := 0; ; i++ {
		if ln, err = net.Listen("tcp", *listenAddr); err == nil {
			break
		}
		if i == 40 {
			log.Fatalf("listen: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	w, h := winhost.ScreenSize()
	log.Printf("agent v%s listening on %s (screen %dx%d)", version, *listenAddr, w, h)
	go cleanupOldVersions()
	if !*noUpdate {
		go autoUpdate(*updateRepo, func() { ln.Close() })
	}
	if *password == "" {
		log.Printf("no password set: anyone on this network can connect")
	}
	if winhost.SelfElevated() {
		log.Printf("running as administrator: can control admin windows too")
	} else {
		log.Printf("running WITHOUT administrator rights: windows of admin apps cannot be controlled")
	}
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
		if errors.Is(err, net.ErrClosed) {
			select {} // handing over to an updated version, which exits us
		}
		if err != nil {
			log.Printf("accept: %v", err)
			time.Sleep(100 * time.Millisecond)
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
	if typ != proto.MsgAuth || (*password != "" && !hmac.Equal(mac, proto.AuthMAC(*password, nonce))) {
		time.Sleep(time.Second) // slow down guessing
		proto.Write(conn, proto.MsgAuthFail, nil)
		return fmt.Errorf("wrong password")
	}
	return proto.Write(conn, proto.MsgAuthOK, nil)
}

// peer is one connected viewer. Several goroutines (screen, file transfer,
// notices) send to it, so writes go through send, one message at a time.
type peer struct {
	conn    net.Conn
	mu      sync.Mutex
	bw      *bufio.Writer
	sending atomic.Bool // a file batch is going to the viewer
}

func (p *peer) send(typ byte, payload []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if err := proto.Write(p.bw, typ, payload); err != nil {
		return err
	}
	return p.bw.Flush()
}

func (p *peer) toast(msg string) {
	log.Printf("notice: %s", msg)
	p.send(proto.MsgToast, []byte(msg))
}

func serve(conn net.Conn, inj *winhost.Injector) error {
	defer conn.Close()
	p := &peer{conn: conn, bw: bufio.NewWriterSize(conn, 512<<10)}
	activePeer.Store(p)
	defer activePeer.CompareAndSwap(p, nil)
	// Tell the viewer which build it is talking to (shown for a few seconds).
	go p.send(proto.MsgToast, []byte("Agent v"+version+" (tu dong cap nhat: "+updateState()+")"))
	errc := make(chan error, 2)
	done := make(chan struct{})
	defer close(done)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var clip *clipsync.Syncer
	if clipboardOK {
		clip = &clipsync.Syncer{
			Send: func(b []byte) error { return p.send(proto.MsgClipboard, b) },
			Logf: log.Printf,
		}
		go clip.Run(ctx)
	}

	go func() { errc <- streamScreen(p, done) }()
	go func() { errc <- readInput(ctx, p, inj, clip) }()
	return <-errc
}

func streamScreen(p *peer, done <-chan struct{}) error {
	var (
		capr winhost.Capturer
		img  *image.RGBA
		prev []byte
		buf  bytes.Buffer
	)
	defer capr.Close()

	interval := time.Second / time.Duration(max(1, *fps))
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	lastSent := time.Time{}

	// Status shown in the viewer, re-evaluated about once a second.
	status, sentStatus := "", ""
	nextCheck := time.Time{}

	for {
		select {
		case <-done:
			return nil
		case <-ticker.C:
		}
		var err error
		img, err = capr.Capture(img, *scale)
		captureFailed := err != nil
		if time.Now().After(nextCheck) || captureFailed {
			nextCheck = time.Now().Add(time.Second)
			status = agentStatus(captureFailed)
			if status != sentStatus {
				if status != "" {
					log.Printf("status: %s", status)
				}
				if err := p.send(proto.MsgStatus, []byte(status)); err != nil {
					return err
				}
				sentStatus = status
			}
		}
		if captureFailed {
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
		if err := p.send(proto.MsgFrame, buf.Bytes()); err != nil {
			return err
		}
		lastSent = time.Now()
	}
}

// sendClipboardFiles sends the files copied in Explorer to the viewer.
func sendClipboardFiles(p *peer) {
	if !p.sending.CompareAndSwap(false, true) {
		p.toast("Dang gui file sang Mac, doi xong roi thu lai.")
		return
	}
	defer p.sending.Store(false)

	paths, err := winhost.ClipboardFiles()
	if err != nil {
		p.toast("Khong doc duoc clipboard Windows: " + err.Error())
		return
	}
	if len(paths) == 0 {
		p.toast("Chua copy file nao tren Windows. Chon file trong Explorer, nhan Cmd+C roi nhan lai Cmd+Shift+D.")
		return
	}
	log.Printf("sending %d item(s) to the viewer: %v", len(paths), paths)
	n, err := xfer.Send(xfer.ItemsFromPaths(paths), p.send, nil)
	if err != nil {
		log.Printf("send files: %v", err)
		if n == 0 {
			p.toast("Gui file that bai: " + err.Error())
		}
	}
}

// agentStatus explains, in the viewer, why control may not work right now.
func agentStatus(captureFailed bool) string {
	if captureFailed {
		return "Windows dang o man hinh khoa / UAC: agent khong chup va dieu khien duoc man hinh nay."
	}
	if blocked, exe := winhost.InputBlocked(); blocked {
		if exe == "" {
			exe = "cua so dang chon"
		}
		return fmt.Sprintf("Bi chan: %s chay quyen Admin, agent thi khong -> chuot/phim khong co tac dung.\n"+
			"Click sang cua so khac tren Windows, hoac cai lai agent: chay '.\\agent.exe -install' trong PowerShell 'Run as administrator'.", exe)
	}
	return ""
}

func readInput(ctx context.Context, p *peer, inj *winhost.Injector, clip *clipsync.Syncer) error {
	recv := &xfer.Receiver{
		Dir: winhost.DownloadsDir(),
		OnDone: func(n int, first string, err error) {
			log.Printf("received %d file(s) into %s (first: %s), err=%v", n, winhost.DownloadsDir(), first, err)
			if err != nil {
				p.toast(fmt.Sprintf("Loi khi luu file tren Windows (%d file da luu): %v", n, err))
				return
			}
			p.toast(fmt.Sprintf("Da luu %d file vao thu muc Downloads tren Windows.", n))
		},
	}
	defer recv.Abort()

	br := bufio.NewReaderSize(p.conn, 512<<10)
	for {
		typ, payload, err := proto.Read(br)
		if err != nil {
			return err
		}
		if recv.Handle(typ, payload) {
			continue
		}
		switch typ {
		case proto.MsgMouseMove:
			if x, y, err := proto.ParseMouseMove(payload); err == nil {
				inj.MouseMove(x, y)
			}
		case proto.MsgMouseButton:
			if b, down, err := proto.ParseMouseButton(payload); err == nil {
				inj.MouseButton(b, down)
			}
		case proto.MsgWheel:
			if dx, dy, err := proto.ParseWheel(payload); err == nil {
				inj.Wheel(dx, dy)
			}
		case proto.MsgKey:
			if vk, down, err := proto.ParseKey(payload); err == nil {
				inj.Key(vk, down)
			}
		case proto.MsgFetchFiles:
			go sendClipboardFiles(p)
		case proto.MsgClipboard:
			if clip != nil { // in order, so the newest copy wins
				if err := clip.Apply(ctx, payload); err != nil {
					log.Printf("clipboard: apply: %v", err)
				}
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
