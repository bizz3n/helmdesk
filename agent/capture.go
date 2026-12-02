package main

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"time"

	"github.com/kbinani/screenshot"
)

// ScreenSource captures the primary display.
type ScreenSource interface {
	Capture() (img *image.RGBA, w, h int, hash uint32, err error)
	Bounds() image.Rectangle // display position in global desktop coordinates
	SizeChanged(w, h int) bool
	Close()
}

type sizeTracker struct{ w, h int }

func (t *sizeTracker) SizeChanged(w, h int) bool {
	if w != t.w || h != t.h {
		t.w, t.h = w, h
		return true
	}
	return false
}

// ---- real screen ----

type realScreen struct{ sizeTracker }

func (r *realScreen) Bounds() (b image.Rectangle) {
	onDesktop(func() { b = screenshot.GetDisplayBounds(0) })
	return b
}
func (r *realScreen) Close() {}
func (r *realScreen) Capture() (*image.RGBA, int, int, uint32, error) {
	var b image.Rectangle
	var img *image.RGBA
	var err error
	onDesktop(func() {
		b = screenshot.GetDisplayBounds(0)
		img, err = screenshot.CaptureRect(b)
	})
	if err != nil {
		return nil, 0, 0, 0, err
	}
	return img, b.Dx(), b.Dy(), crc32.ChecksumIEEE(img.Pix), nil
}

func newScreenSource(demo bool) (ScreenSource, error) {
	if demo {
		return &demoScreen{start: time.Now()}, nil
	}
	if screenshot.NumActiveDisplays() < 1 {
		return nil, errors.New("no display found (is a desktop session running? On Linux, DISPLAY must point to an X11 session)")
	}
	return &realScreen{}, nil
}

// ---- demo screen (for testing without a desktop) ----

type demoScreen struct {
	sizeTracker
	start  time.Time
	mx, my int
}

func (d *demoScreen) Bounds() image.Rectangle { return image.Rect(0, 0, 1280, 720) }
func (d *demoScreen) Close()                  {}
func (d *demoScreen) Capture() (*image.RGBA, int, int, uint32, error) {
	const w, h = 1280, 720
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	t := time.Since(d.start).Seconds()
	sec := int(t)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(20 + y/8), uint8(60 + x/16), 120, 255})
		}
	}
	// moving square once per second so frames change
	bx := (sec * 97) % (w - 120)
	fill(img, image.Rect(bx, 300, bx+120, 420), color.RGBA{250, 200, 40, 255})
	// pointer marker at last mouse position from input
	fill(img, image.Rect(d.mx-6, d.my-6, d.mx+6, d.my+6), color.RGBA{255, 255, 255, 255})
	drawDigits(img, 40, 40, fmt.Sprintf("%06d", sec))
	return img, w, h, crc32.ChecksumIEEE(img.Pix), nil
}

func fill(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	r = r.Intersect(img.Bounds())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

// 3x5 pixel font for digits, scaled 10x.
var digitFont = [10]string{"111101101101111", "010110010010111", "111001111100111", "111001111001111", "101101111001001",
	"111100111001111", "111100111101111", "111001001001001", "111101111101111", "111101111001111"}

func drawDigits(img *image.RGBA, x0, y0 int, s string) {
	for i, ch := range s {
		g := digitFont[ch-'0']
		for p := 0; p < 15; p++ {
			if g[p] == '1' {
				x, y := x0+i*40+(p%3)*10, y0+(p/3)*10
				fill(img, image.Rect(x, y, x+10, y+10), color.RGBA{255, 255, 255, 255})
			}
		}
	}
}

// ---- encoding ----

func encodeJPEG(img *image.RGBA) ([]byte, error) {
	var src image.Image = img
	if img.Bounds().Dx() > 2560 { // very large screens: halve to keep frames small
		src = halve(img)
	}
	var buf bytes.Buffer
	err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: 60})
	return buf.Bytes(), err
}

func halve(img *image.RGBA) *image.RGBA {
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx()/2, b.Dy()/2))
	for y := 0; y < out.Rect.Dy(); y++ {
		for x := 0; x < out.Rect.Dx(); x++ {
			i := img.PixOffset(b.Min.X+x*2, b.Min.Y+y*2)
			o := out.PixOffset(x, y)
			copy(out.Pix[o:o+4], img.Pix[i:i+4])
		}
	}
	return out
}
