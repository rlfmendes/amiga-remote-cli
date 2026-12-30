package amiga

import (
	"image"
	"image/color"
)

const (
	modeLace  = 0x0004
	modeHAM   = 0x0800
	modeEHB   = 0x0080
	modeHires = 0x8000
)

// Picture is the content of a screen.
type Picture struct {
	Width, Height, Depth int
	Modes                uint16
	RowBytes             int    // of one plane
	Data                 []byte // row by row, and within a row plane by plane
	palette              [256]color.RGBA
}

// SetPalette takes the colours the screen defines; the rest become black, or
// in extra half-brite mode the darker copies the hardware makes.
func (p *Picture) SetPalette(c []color.RGBA) {
	for i := range p.palette {
		p.palette[i] = color.RGBA{A: 255}
	}
	copy(p.palette[:], c)
	if p.Modes&modeEHB != 0 && p.Depth == 6 || p.Depth == 6 && len(c) == 32 {
		for i, c := range p.palette[:32] {
			p.palette[32+i] = color.RGBA{c.R / 2, c.G / 2, c.B / 2, 255}
		}
	}
}

// PixelScale returns how often to repeat pixels so the picture has roughly the
// proportions it has on a monitor.
func PixelScale(modes uint16) (x, y int) {
	hires, lace := modes&modeHires != 0, modes&modeLace != 0
	switch {
	case hires && !lace:
		return 1, 2
	case !hires && lace:
		return 2, 1
	}
	return 1, 1
}

// AppendRow appends the pixels of one row to dst, as red, green, blue, alpha.
func (p *Picture) AppendRow(dst []byte, y int) []byte {
	row := p.Data[y*p.Depth*p.RowBytes:]
	held := p.palette[0]
	for x := 0; x < p.Width; x++ {
		v := 0
		for i := 0; i < p.Depth; i++ {
			v |= int(row[i*p.RowBytes+x/8]>>(7-x%8)&1) << i
		}
		c := p.palette[v]
		if p.Modes&modeHAM != 0 && p.Depth >= 5 {
			c = p.ham(v, held)
			held = c
		}
		dst = append(dst, c.R, c.G, c.B, c.A)
	}
	return dst
}

func (p *Picture) ham(v int, held color.RGBA) color.RGBA {
	bits := 4
	if p.Depth > 6 {
		bits = 6
	}
	data := v & (1<<bits - 1)
	level := uint8(data * 17)
	if bits == 6 {
		level = uint8(data<<2 | data>>4)
	}
	switch v >> bits {
	case 0:
		return p.palette[data]
	case 1:
		held.B = level
	case 2:
		held.R = level
	case 3:
		held.G = level
	}
	return held
}

// Image draws the picture in roughly the proportions it has on a monitor.
func (p *Picture) Image() *image.RGBA {
	sx, sy := PixelScale(p.Modes)
	img := image.NewRGBA(image.Rect(0, 0, p.Width*sx, p.Height*sy))
	var row []byte
	for y := 0; y < p.Height; y++ {
		row = p.AppendRow(row[:0], y)
		for dy := 0; dy < sy; dy++ {
			out := img.Pix[(y*sy+dy)*img.Stride:]
			for x := 0; x < p.Width*sx; x++ {
				copy(out[4*x:4*x+4], row[x/sx*4:])
			}
		}
	}
	return img
}
