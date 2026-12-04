// Command viewer runs on the Mac: it shows the Windows screen in a window and
// forwards the mouse and keyboard to the agent.
package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"log"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/ebitenutil"
	"github.com/hajimehoshi/ebiten/v2/inpututil"

	"remotewm/internal/clipsync"
	"remotewm/internal/proto"
	"remotewm/internal/xfer"
)

var (
	addr     = flag.String("addr", "", "agent address, e.g. 192.168.1.20:7070")
	password = flag.String("password", os.Getenv("REMOTEWM_PASSWORD"), "password, if the agent has one (or env REMOTEWM_PASSWORD)")
	macKeys  = flag.Bool("mac-keys", true, "map Cmd→Ctrl and Ctrl→Win so Mac shortcuts work on Windows")
	clipSync = flag.Bool("clipboard", true, "share the clipboard (text and images) with Windows")
)

func main() {
	flag.Parse()
	// Without -addr (e.g. opened from Finder) use the address saved by the
	// last successful connection, or ask for one.
	saved := loadSettings()
	pwSet := false
	flag.Visit(func(f *flag.Flag) { pwSet = pwSet || f.Name == "password" })
	if *addr == "" {
		*addr = saved.Addr
		if !pwSet && *password == "" {
			*password = saved.Password
		}
	}
	if *addr == "" {
		a, err := askAddr("")
		if err != nil {
			if !errors.Is(err, errCanceled) {
				fmt.Fprintln(os.Stderr, "usage: viewer -addr HOST[:7070] [-password SECRET]")
				os.Exit(2)
			}
			return
		}
		*addr = a
	}
	*addr = normalizeAddr(*addr)

	c := newClient(*addr, *password)
	c.reveal = true
	c.interactive = true
	c.onAuthOK = func(addr, password string) {
		if err := saveSettings(settings{Addr: addr, Password: password}); err != nil {
			log.Printf("save settings: %v", err)
		}
	}
	if *clipSync {
		if err := clipsync.Init(); err != nil {
			log.Printf("clipboard sync off: %v", err)
		} else {
			c.clip = &clipsync.Syncer{
				Send: func(b []byte) error { return c.sendBulk(proto.MsgClipboard, b) },
				Logf: log.Printf,
			}
		}
	}
	go c.run()

	g := &game{c: c, keymap: buildKeymap(*macKeys), keysDown: map[uint16]bool{}, suppress: map[ebiten.Key]bool{}, buttonsDown: map[ebiten.MouseButton]bool{}}
	g.title = *addr
	ebiten.SetWindowTitle("Remote — " + *addr)
	ebiten.SetWindowSize(1280, 800)
	ebiten.SetWindowResizingMode(ebiten.WindowResizingModeEnabled)
	ebiten.SetRunnableOnUnfocused(true)
	if err := ebiten.RunGame(g); err != nil {
		log.Fatal(err)
	}
}

// ---------------------------------------------------------------- network

type message struct {
	typ     byte
	payload []byte
}

type session struct {
	out  chan message // input events: small, latency-sensitive, dropped if full
	bulk chan message // file chunks: sent only when no input is waiting
	done chan struct{}
}

type client struct {
	mu             sync.Mutex
	addr, password string   // guarded by mu: can change at runtime
	conn           net.Conn // current connection, closed to switch address

	interactive bool                        // may show dialogs (password, address)
	onAuthOK    func(addr, password string) // called after each successful login
	asking      atomic.Bool                 // a dialog is open

	sess    *session
	status  string      // connection state, set by the viewer
	agent   string      // message from the agent (MsgStatus)
	pending *image.RGBA // newest decoded frame not yet uploaded to the GPU
	pool    sync.Pool

	toast      string // short notice, shown until toastUntil
	toastUntil time.Time

	recv      *xfer.Receiver   // files coming from Windows
	reveal    bool             // show received files in Finder
	clip      *clipsync.Syncer // nil when clipboard sharing is off
	sending   atomic.Bool      // a file batch is going to Windows
	sendDone  atomic.Int64
	sendTotal atomic.Int64
}

func newClient(addr, password string) *client {
	c := &client{addr: addr, password: password}
	c.recv = &xfer.Receiver{Dir: downloadsDir(), OnDone: c.onReceived}
	return c
}

func downloadsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return filepath.Join(home, "Downloads")
}

func (c *client) setToast(msg string) {
	c.mu.Lock()
	c.toast = msg
	c.toastUntil = time.Now().Add(6 * time.Second)
	c.mu.Unlock()
}

func (c *client) onReceived(n int, first string, err error) {
	if err != nil {
		c.setToast(fmt.Sprintf("Loi khi nhan file (%d file da luu): %v", n, err))
		return
	}
	c.setToast(fmt.Sprintf("Da nhan %d file vao ~/Downloads", n))
	if c.reveal && runtime.GOOS == "darwin" && first != "" {
		exec.Command("open", "-R", first).Start() // show it in Finder
	}
}

// sendBulk queues a large message (sent after pending input), waiting for
// room in the queue. It fails if not connected.
func (c *client) sendBulk(typ byte, payload []byte) error {
	c.mu.Lock()
	s := c.sess
	c.mu.Unlock()
	if s == nil {
		return errors.New("not connected")
	}
	select {
	case s.bulk <- message{typ, payload}:
		return nil
	case <-s.done:
		return errors.New("disconnected")
	}
}

// sendFiles uploads items to the Windows Downloads folder in the background.
func (c *client) sendFiles(items []xfer.Item) {
	c.mu.Lock()
	s := c.sess
	c.mu.Unlock()
	if s == nil || len(items) == 0 {
		return
	}
	if !c.sending.CompareAndSwap(false, true) {
		c.setToast("Dang gui file, doi xong roi thu lai.")
		return
	}
	c.sendDone.Store(0)
	c.sendTotal.Store(0)
	go func() {
		defer c.sending.Store(false)
		write := func(typ byte, payload []byte) error {
			select {
			case s.bulk <- message{typ, payload}:
				return nil
			case <-s.done:
				return errors.New("mat ket noi")
			}
		}
		n, err := xfer.Send(items, write, func(done, total int64) {
			c.sendDone.Store(done)
			c.sendTotal.Store(total)
		})
		if err != nil {
			c.setToast("Gui file that bai: " + err.Error())
			return
		}
		c.setToast(fmt.Sprintf("Da gui %d file, dang luu tren Windows...", n))
	}()
}

// overlay returns the progress/notice text to draw, or "".
func (c *client) overlay() string {
	var lines []string
	if c.sending.Load() {
		if total := c.sendTotal.Load(); total > 0 {
			done := c.sendDone.Load()
			lines = append(lines, fmt.Sprintf("Gui sang Windows: %d%% (%s / %s)",
				done*100/total, humanBytes(done), humanBytes(total)))
		} else {
			lines = append(lines, "Gui sang Windows: dang chuan bi...")
		}
	}
	if got, total, files, active := c.recv.Progress(); active {
		pct := int64(100)
		if total > 0 {
			pct = got * 100 / total
		}
		lines = append(lines, fmt.Sprintf("Nhan tu Windows: %d file, %d%% (%s / %s)",
			files, pct, humanBytes(got), humanBytes(total)))
	}
	c.mu.Lock()
	if c.toast != "" && time.Now().Before(c.toastUntil) {
		lines = append(lines, c.toast)
	}
	c.mu.Unlock()
	return strings.Join(lines, "\n")
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

var errAuth = errors.New("wrong password")

func (c *client) setStatus(s string) {
	c.mu.Lock()
	c.status = s
	c.mu.Unlock()
}

func (c *client) target() (addr, password string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.addr, c.password
}

// changeAddr switches to another agent: the current connection is dropped
// and run() reconnects to the new address.
func (c *client) changeAddr(addr string) {
	c.mu.Lock()
	c.addr = addr
	conn := c.conn
	c.mu.Unlock()
	if conn != nil {
		conn.Close()
	}
}

// askNewAddr lets the user type another agent address (Cmd+Shift+A).
func (c *client) askNewAddr() {
	if !c.interactive || !c.asking.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer c.asking.Store(false)
		cur, _ := c.target()
		if host, port, err := net.SplitHostPort(cur); err == nil && port == "7070" {
			cur = host
		}
		if a, err := askAddr(cur); err == nil {
			c.changeAddr(a)
		}
	}()
}

const hintAddr = "\n(Cmd+Shift+A: doi dia chi IP)"

func (c *client) run() {
	for {
		addr, _ := c.target()
		c.setStatus("Connecting to " + addr + " ..." + hintAddr)
		err := c.connectOnce()
		if errors.Is(err, errAuth) {
			if !c.interactive {
				c.setStatus("Authentication failed: wrong password. Restart the viewer with the right -password.")
				return
			}
			c.setStatus("Sai mat khau." + hintAddr)
			c.asking.Store(true)
			pw, err := askText("Mật khẩu của agent "+addr+":", "", true)
			c.asking.Store(false)
			if err == nil {
				c.mu.Lock()
				c.password = pw
				c.mu.Unlock()
				continue
			}
			c.setStatus("Sai mat khau. Mo lai app de nhap lai." + hintAddr)
			for a, _ := c.target(); a == addr; a, _ = c.target() {
				time.Sleep(500 * time.Millisecond) // wait for Cmd+Shift+A
			}
			continue
		}
		c.setStatus(fmt.Sprintf("Disconnected: %v\nRetrying...", err) + hintAddr)
		time.Sleep(2 * time.Second)
	}
}

func (c *client) connectOnce() error {
	addr, password := c.target()
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 15 * time.Second}
	conn, err := dialer.Dial("tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	c.mu.Lock()
	if c.addr != addr { // changed while dialing
		c.mu.Unlock()
		return errors.New("address changed")
	}
	c.conn = conn
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.conn == conn {
			c.conn = nil
		}
		c.mu.Unlock()
	}()
	if tcp, ok := conn.(*net.TCPConn); ok {
		tcp.SetNoDelay(true)
	}

	// Handshake.
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	typ, nonce, err := proto.Read(conn)
	if err != nil {
		return err
	}
	if typ != proto.MsgChallenge {
		return fmt.Errorf("unexpected message %d", typ)
	}
	if err := proto.Write(conn, proto.MsgAuth, proto.AuthMAC(password, nonce)); err != nil {
		return err
	}
	if typ, _, err = proto.Read(conn); err != nil {
		return err
	}
	if typ != proto.MsgAuthOK {
		return errAuth
	}
	conn.SetDeadline(time.Time{})
	if c.onAuthOK != nil {
		c.onAuthOK(addr, password)
	}

	s := &session{out: make(chan message, 1024), bulk: make(chan message, 4), done: make(chan struct{})}
	c.mu.Lock()
	c.sess = s
	c.status = ""
	c.agent = ""
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.sess = nil
		c.mu.Unlock()
		close(s.done)
		c.recv.Abort()
	}()

	if c.clip != nil {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go c.clip.Run(ctx)
		// Offer what was copied on the Mac while disconnected; skipped if
		// it was already sent before.
		go c.clip.SendIfChanged(ctx)
	}

	// Writer: input events (first) and file chunks → agent.
	go func() {
		bw := bufio.NewWriterSize(conn, 512<<10)
		write := func(m message) bool {
			// Write the message plus any queued input, then flush once.
			err := proto.Write(bw, m.typ, m.payload)
			for err == nil && len(s.out) > 0 {
				m = <-s.out
				err = proto.Write(bw, m.typ, m.payload)
			}
			if err == nil {
				err = bw.Flush()
			}
			if err != nil {
				conn.Close()
				return false
			}
			return true
		}
		for {
			// Input always goes before a waiting file chunk.
			select {
			case <-s.done:
				return
			case m := <-s.out:
				if !write(m) {
					return
				}
				continue
			default:
			}
			select {
			case <-s.done:
				return
			case m := <-s.out:
				if !write(m) {
					return
				}
			case m := <-s.bulk:
				if !write(m) {
					return
				}
			}
		}
	}()

	// Reader: frames from agent.
	br := bufio.NewReaderSize(conn, 256<<10)
	for {
		typ, payload, err := proto.Read(br)
		if err != nil {
			return err
		}
		if c.recv.Handle(typ, payload) {
			continue
		}
		if typ == proto.MsgStatus {
			c.mu.Lock()
			c.agent = string(payload)
			c.mu.Unlock()
			continue
		}
		if typ == proto.MsgClipboard {
			if c.clip != nil {
				if err := c.clip.Apply(context.Background(), payload); err != nil {
					log.Printf("clipboard: apply: %v", err)
				}
			}
			continue
		}
		if typ == proto.MsgToast {
			c.setToast(string(payload))
			continue
		}
		if typ != proto.MsgFrame {
			continue
		}
		src, err := jpeg.Decode(bytes.NewReader(payload))
		if err != nil {
			continue
		}
		b := src.Bounds()
		dst, _ := c.pool.Get().(*image.RGBA)
		if dst == nil || dst.Rect.Dx() != b.Dx() || dst.Rect.Dy() != b.Dy() {
			dst = image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		}
		draw.Draw(dst, dst.Rect, src, b.Min, draw.Src)

		c.mu.Lock()
		if c.pending != nil {
			c.pool.Put(c.pending)
		}
		c.pending = dst
		c.mu.Unlock()
	}
}

// send queues an input event; dropped if not connected or the queue is full.
func (c *client) send(typ byte, payload []byte) {
	c.mu.Lock()
	s := c.sess
	c.mu.Unlock()
	if s == nil {
		return
	}
	select {
	case s.out <- message{typ, payload}:
	default:
	}
}

func (c *client) connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sess != nil
}

// ---------------------------------------------------------------- UI

const (
	repeatDelay    = 450 * time.Millisecond
	repeatInterval = 35 * time.Millisecond
)

type game struct {
	c      *client
	keymap map[ebiten.Key]uint16

	screen *ebiten.Image
	fw, fh int

	lastX, lastY int
	buttonsDown  map[ebiten.MouseButton]bool
	wheelX       float64
	wheelY       float64

	keysDown map[uint16]bool
	suppress map[ebiten.Key]bool // shortcut keys kept from Windows until released
	title    string

	msgImg     *ebiten.Image
	msgText    string
	repeatVK   uint16
	repeatNext time.Time
}

func (g *game) Update() error {
	g.uploadFrame()
	if addr, _ := g.c.target(); addr != g.title {
		g.title = addr
		ebiten.SetWindowTitle("Remote — " + addr)
	}
	// Cmd+Shift+A works even while disconnected, to fix a wrong address.
	if g.shortcut(ebiten.KeyA) {
		g.c.askNewAddr()
	}
	if !g.c.connected() || g.screen == nil {
		g.releaseAll()
		return nil
	}
	// Files dragged from Finder onto the window go to Windows.
	if dropped := ebiten.DroppedFiles(); dropped != nil {
		if items, err := xfer.ItemsFromFS(dropped); err == nil {
			g.c.sendFiles(items)
		}
	}
	if !ebiten.IsFocused() {
		g.releaseAll()
		return nil
	}
	g.handleMouse()
	g.handleKeys()
	return nil
}

func (g *game) uploadFrame() {
	g.c.mu.Lock()
	f := g.c.pending
	g.c.pending = nil
	g.c.mu.Unlock()
	if f == nil {
		return
	}
	w, h := f.Rect.Dx(), f.Rect.Dy()
	if g.screen == nil || w != g.fw || h != g.fh {
		if g.screen != nil {
			g.screen.Deallocate()
		}
		g.screen = ebiten.NewImage(w, h)
		g.fw, g.fh = w, h
	}
	g.screen.WritePixels(f.Pix)
	g.c.pool.Put(f)
}

func (g *game) handleMouse() {
	x, y := ebiten.CursorPosition() // already in remote-frame coordinates (see Layout)
	inside := x >= 0 && y >= 0 && x < g.fw && y < g.fh
	if inside && (x != g.lastX || y != g.lastY) {
		g.lastX, g.lastY = x, y
		g.c.send(proto.MsgMouseMove, proto.MouseMove(norm(x, g.fw), norm(y, g.fh)))
	}

	buttons := []struct {
		b  ebiten.MouseButton
		id byte
	}{
		{ebiten.MouseButtonLeft, proto.ButtonLeft},
		{ebiten.MouseButtonRight, proto.ButtonRight},
		{ebiten.MouseButtonMiddle, proto.ButtonMiddle},
	}
	for _, mb := range buttons {
		if inside && inpututil.IsMouseButtonJustPressed(mb.b) {
			g.buttonsDown[mb.b] = true
			g.c.send(proto.MsgMouseButton, proto.MouseButton(mb.id, true))
		}
		if g.buttonsDown[mb.b] && !ebiten.IsMouseButtonPressed(mb.b) {
			delete(g.buttonsDown, mb.b)
			g.c.send(proto.MsgMouseButton, proto.MouseButton(mb.id, false))
		}
	}

	if !inside {
		g.wheelX, g.wheelY = 0, 0
		return
	}
	wx, wy := ebiten.Wheel()
	g.wheelX += wx * 120
	g.wheelY += wy * 120
	dx, dy := math.Trunc(g.wheelX), math.Trunc(g.wheelY)
	if dx != 0 || dy != 0 {
		g.wheelX -= dx
		g.wheelY -= dy
		// Windows: positive horizontal wheel scrolls right; ebiten reports
		// positive x for scrolling left, hence the sign flip.
		g.c.send(proto.MsgWheel, proto.Wheel(clamp16(-dx), clamp16(dy)))
	}
}

// shortcut reports a fresh Cmd+Shift+key press. The key is then kept from
// Windows until released, so the shortcut does nothing there.
func (g *game) shortcut(k ebiten.Key) bool {
	meta := ebiten.IsKeyPressed(ebiten.KeyMetaLeft) || ebiten.IsKeyPressed(ebiten.KeyMetaRight)
	shift := ebiten.IsKeyPressed(ebiten.KeyShiftLeft) || ebiten.IsKeyPressed(ebiten.KeyShiftRight)
	if meta && shift && inpututil.IsKeyJustPressed(k) {
		g.suppress[k] = true
		return true
	}
	return false
}

func (g *game) handleKeys() {
	// Cmd+Shift+D: fetch the files copied on Windows. The D key is kept from
	// Windows until released, so the shortcut does nothing there.
	if g.shortcut(ebiten.KeyD) {
		g.c.send(proto.MsgFetchFiles, nil)
		g.c.setToast("Dang lay file da copy tren Windows...")
	}
	for k := range g.suppress {
		if !ebiten.IsKeyPressed(k) {
			delete(g.suppress, k)
		}
	}

	now := map[uint16]bool{}
	for _, k := range inpututil.AppendPressedKeys(nil) {
		if g.suppress[k] {
			continue
		}
		if vk, ok := g.keymap[k]; ok {
			now[vk] = true
		}
	}
	// Releases first, then presses, so modifier changes land in order.
	for vk := range g.keysDown {
		if !now[vk] {
			delete(g.keysDown, vk)
			g.c.send(proto.MsgKey, proto.Key(vk, false))
			if vk == g.repeatVK {
				g.repeatVK = 0
			}
		}
	}
	for vk := range now {
		if !g.keysDown[vk] {
			g.keysDown[vk] = true
			g.c.send(proto.MsgKey, proto.Key(vk, true))
			if !isModifierVK(vk) {
				g.repeatVK = vk
				g.repeatNext = time.Now().Add(repeatDelay)
			}
		}
	}
	// Windows only auto-repeats keys coming from a real keyboard, so the
	// viewer generates repeats for the most recently pressed key.
	if g.repeatVK != 0 && time.Now().After(g.repeatNext) {
		g.c.send(proto.MsgKey, proto.Key(g.repeatVK, true))
		g.repeatNext = time.Now().Add(repeatInterval)
	}
}

func (g *game) releaseAll() {
	for vk := range g.keysDown {
		g.c.send(proto.MsgKey, proto.Key(vk, false))
	}
	clear(g.keysDown)
	g.repeatVK = 0
	for b := range g.buttonsDown {
		id := map[ebiten.MouseButton]byte{
			ebiten.MouseButtonLeft: proto.ButtonLeft, ebiten.MouseButtonRight: proto.ButtonRight,
			ebiten.MouseButtonMiddle: proto.ButtonMiddle,
		}[b]
		g.c.send(proto.MsgMouseButton, proto.MouseButton(id, false))
	}
	clear(g.buttonsDown)
	g.wheelX, g.wheelY = 0, 0
}

func (g *game) Draw(screen *ebiten.Image) {
	if g.screen != nil {
		screen.DrawImage(g.screen, nil)
	}
	g.c.mu.Lock()
	status, agent := g.c.status, g.c.agent
	g.c.mu.Unlock()
	var msg string
	switch {
	case status != "":
		msg = status
	case agent != "":
		msg = agent
	case g.screen == nil:
		msg = "Connected - waiting for first frame..."
	}
	if o := g.c.overlay(); o != "" {
		if msg != "" {
			msg += "\n"
		}
		msg += o
	}
	if msg != "" {
		g.drawMessage(screen, msg)
	}
}

// drawMessage shows text in a dark box at the top-left, sized so it stays
// readable however large the remote screen is relative to the window.
// The debug font is ASCII-only, so messages must be plain ASCII.
func (g *game) drawMessage(screen *ebiten.Image, text string) {
	lines := strings.Split(text, "\n")
	cols := 0
	for _, l := range lines {
		cols = max(cols, len(l))
	}
	w, h := cols*6+16, len(lines)*16+12
	if g.msgImg == nil || g.msgText != text {
		if g.msgImg != nil {
			g.msgImg.Deallocate()
		}
		g.msgImg = ebiten.NewImage(w, h)
		g.msgImg.Fill(color.RGBA{0, 0, 0, 200})
		ebitenutil.DebugPrintAt(g.msgImg, text, 8, 6)
		g.msgText = text
	}
	// Logical pixels per window pixel: >1 when the remote screen is larger.
	scale := 1.0
	if ww, _ := ebiten.WindowSize(); ww > 0 && g.screen != nil {
		scale = max(1, float64(g.fw)/float64(ww))
	}
	op := &ebiten.DrawImageOptions{}
	op.GeoM.Scale(scale, scale)
	op.GeoM.Translate(8*scale, 8*scale)
	screen.DrawImage(g.msgImg, op)
}

// Layout makes the logical screen equal to the remote frame size; ebiten then
// scales it to the window (keeping aspect ratio) and maps the cursor back.
func (g *game) Layout(outsideW, outsideH int) (int, int) {
	if g.screen == nil {
		return outsideW, outsideH
	}
	return g.fw, g.fh
}

func norm(v, size int) uint16 {
	if size <= 1 {
		return 0
	}
	return uint16(v * 65535 / (size - 1))
}

func clamp16(v float64) int16 {
	return int16(math.Max(math.MinInt16, math.Min(math.MaxInt16, v)))
}
