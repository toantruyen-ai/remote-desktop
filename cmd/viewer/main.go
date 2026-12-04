// Command viewer runs on the Mac: it shows the Windows screen in a window and
// forwards the mouse and keyboard to the agent.
package main

import (
	"bufio"
	"bytes"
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
	"strings"
	"sync"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/ebitenutil"
	"github.com/hajimehoshi/ebiten/v2/inpututil"

	"remotewm/internal/proto"
)

var (
	addr     = flag.String("addr", "", "agent address, e.g. 192.168.1.20:7070")
	password = flag.String("password", os.Getenv("REMOTEWM_PASSWORD"), "password, if the agent has one (or env REMOTEWM_PASSWORD)")
	macKeys  = flag.Bool("mac-keys", true, "map Cmd→Ctrl and Ctrl→Win so Mac shortcuts work on Windows")
)

func main() {
	flag.Parse()
	if *addr == "" {
		fmt.Fprintln(os.Stderr, "usage: viewer -addr HOST[:7070] [-password SECRET]")
		os.Exit(2)
	}
	if _, _, err := net.SplitHostPort(*addr); err != nil {
		*addr = net.JoinHostPort(*addr, "7070")
	}

	c := &client{addr: *addr, password: *password}
	go c.run()

	g := &game{c: c, keymap: buildKeymap(*macKeys), keysDown: map[uint16]bool{}, buttonsDown: map[ebiten.MouseButton]bool{}}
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
	out  chan message
	done chan struct{}
}

type client struct {
	addr, password string

	mu      sync.Mutex
	sess    *session
	status  string      // connection state, set by the viewer
	agent   string      // message from the agent (MsgStatus)
	pending *image.RGBA // newest decoded frame not yet uploaded to the GPU
	pool    sync.Pool
}

var errAuth = errors.New("wrong password")

func (c *client) setStatus(s string) {
	c.mu.Lock()
	c.status = s
	c.mu.Unlock()
}

func (c *client) run() {
	for {
		c.setStatus("Connecting to " + c.addr + " ...")
		err := c.connectOnce()
		if errors.Is(err, errAuth) {
			c.setStatus("Authentication failed: wrong password. Restart the viewer with the right -password.")
			return
		}
		c.setStatus(fmt.Sprintf("Disconnected: %v\nRetrying...", err))
		time.Sleep(2 * time.Second)
	}
}

func (c *client) connectOnce() error {
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 15 * time.Second}
	conn, err := dialer.Dial("tcp", c.addr)
	if err != nil {
		return err
	}
	defer conn.Close()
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
	if err := proto.Write(conn, proto.MsgAuth, proto.AuthMAC(c.password, nonce)); err != nil {
		return err
	}
	if typ, _, err = proto.Read(conn); err != nil {
		return err
	}
	if typ != proto.MsgAuthOK {
		return errAuth
	}
	conn.SetDeadline(time.Time{})

	s := &session{out: make(chan message, 1024), done: make(chan struct{})}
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
	}()

	// Writer: input events → agent.
	go func() {
		bw := bufio.NewWriter(conn)
		for {
			select {
			case <-s.done:
				return
			case m := <-s.out:
				if proto.Write(bw, m.typ, m.payload) != nil {
					conn.Close()
					return
				}
				// Batch whatever else is already queued, then flush once.
				for len(s.out) > 0 {
					m = <-s.out
					proto.Write(bw, m.typ, m.payload)
				}
				if bw.Flush() != nil {
					conn.Close()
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
		if typ == proto.MsgStatus {
			c.mu.Lock()
			c.agent = string(payload)
			c.mu.Unlock()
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

	msgImg     *ebiten.Image
	msgText    string
	repeatVK   uint16
	repeatNext time.Time
}

func (g *game) Update() error {
	g.uploadFrame()
	if !g.c.connected() || g.screen == nil {
		g.releaseAll()
		return nil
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

func (g *game) handleKeys() {
	now := map[uint16]bool{}
	for _, k := range inpututil.AppendPressedKeys(nil) {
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
	switch {
	case status != "":
		g.drawMessage(screen, status)
	case agent != "":
		g.drawMessage(screen, agent)
	case g.screen == nil:
		g.drawMessage(screen, "Connected - waiting for first frame...")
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
