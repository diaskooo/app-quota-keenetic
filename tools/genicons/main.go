//go:build ignore

// genicons draws the PWA icons (internal/web/ui/icon-*.png) with the same geometry as icon.svg:
// a quota ring filled to 3/4 and clock hands on the accent background, inside the maskable safe zone.
//
//	go run tools/genicons/main.go
package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
)

// Geometry in a 512×512 space; keep in sync with internal/web/ui/icon.svg.
const (
	base    = 512.0
	cx, cy  = 256.0, 256.0
	ringR   = 150.0
	ringW   = 44.0
	handW   = 32.0
	arcFrac = 0.75 // clockwise from 12 o'clock
	track   = 0.35 // opacity of the unfilled part of the ring
	samples = 4    // supersampling per axis
)

var bg = color.NRGBA{0x00, 0x97, 0xdc, 0xff}

// coverage returns white opacity at a point of the 512 space.
func coverage(x, y float64) float64 {
	dx, dy := x-cx, y-cy
	d := math.Hypot(dx, dy)
	if math.Abs(d-ringR) <= ringW/2 {
		a := math.Atan2(dx, -dy) // 0 at 12 o'clock, clockwise
		if a < 0 {
			a += 2 * math.Pi
		}
		if a <= arcFrac*2*math.Pi {
			return 1
		}
		return track
	}
	// round caps of the arc
	end := arcFrac * 2 * math.Pi
	for _, p := range [][2]float64{{cx, cy - ringR}, {cx + ringR*math.Sin(end), cy - ringR*math.Cos(end)}} {
		if math.Hypot(x-p[0], y-p[1]) <= ringW/2 {
			return 1
		}
	}
	// hands: to 12 o'clock and to 3 o'clock, round caps
	if segDist(x, y, cx, cy, cx, cy-86) <= handW/2 || segDist(x, y, cx, cy, cx+60, cy) <= handW/2 {
		return 1
	}
	return 0
}

func segDist(px, py, ax, ay, bx, by float64) float64 {
	vx, vy := bx-ax, by-ay
	t := math.Max(0, math.Min(1, ((px-ax)*vx+(py-ay)*vy)/(vx*vx+vy*vy)))
	return math.Hypot(px-(ax+t*vx), py-(ay+t*vy))
}

func render(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	scale := base / float64(size)
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var w float64
			for sy := 0; sy < samples; sy++ {
				for sx := 0; sx < samples; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/samples) * scale
					y := (float64(py) + (float64(sy)+0.5)/samples) * scale
					w += coverage(x, y)
				}
			}
			w /= samples * samples
			mix := func(c uint8) uint8 { return uint8(math.Round(float64(c)*(1-w) + 255*w)) }
			img.SetNRGBA(px, py, color.NRGBA{mix(bg.R), mix(bg.G), mix(bg.B), 0xff})
		}
	}
	return img
}

func main() {
	for _, size := range []int{192, 512} {
		name := fmt.Sprintf("internal/web/ui/icon-%d.png", size)
		f, err := os.Create(name)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(f, render(size)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := f.Close(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(name)
	}
}
