// Command mkicon draws the RemoteWin app icon (a screen on a blue tile) as a
// 1024x1024 PNG, so no binary image lives in the repo.
package main

import (
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
)

const size = 1024

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: mkicon OUT.png")
	}
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	top := color.NRGBA{0x3b, 0x82, 0xf6, 0xff}
	bot := color.NRGBA{0x1e, 0x3a, 0x8a, 0xff}
	white := color.NRGBA{0xff, 0xff, 0xff, 0xff}
	screen := color.NRGBA{0x0f, 0x17, 0x2a, 0xff}
	pane := color.NRGBA{0x60, 0xa5, 0xfa, 0xff}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			// macOS-style tile: 824px rounded square centered in 1024.
			if !inRounded(x, y, 100, 100, 924, 924, 185) {
				continue
			}
			c := lerp(top, bot, float64(y-100)/824)
			switch {
			case inRounded(x, y, 262, 292, 762, 608, 14):
				c = screen
				if inRect(x, y, 420, 370, 505, 445) || inRect(x, y, 519, 370, 604, 445) ||
					inRect(x, y, 420, 459, 505, 534) || inRect(x, y, 519, 459, 604, 534) {
					c = pane
				}
			case inRounded(x, y, 230, 260, 794, 640, 40): // monitor bezel
				c = white
			case inRect(x, y, 472, 640, 552, 720), inRounded(x, y, 372, 712, 652, 752, 20): // stand
				c = white
			}
			img.SetNRGBA(x, y, c)
		}
	}
	f, err := os.Create(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
}

func inRect(x, y, x0, y0, x1, y1 int) bool { return x >= x0 && x < x1 && y >= y0 && y < y1 }

func inRounded(x, y, x0, y0, x1, y1, r int) bool {
	if !inRect(x, y, x0, y0, x1, y1) {
		return false
	}
	cx := min(max(x, x0+r), x1-r-1)
	cy := min(max(y, y0+r), y1-r-1)
	return math.Hypot(float64(x-cx), float64(y-cy)) <= float64(r)
}

func lerp(a, b color.NRGBA, t float64) color.NRGBA {
	m := func(p, q uint8) uint8 { return uint8(float64(p) + (float64(q)-float64(p))*t) }
	return color.NRGBA{m(a.R, b.R), m(a.G, b.G), m(a.B, b.B), 0xff}
}
