package amiga

import (
	"errors"
	"image/color"
)

// Screen describes the frontmost Intuition screen.
type Screen struct {
	Title         string
	Width, Height int
	Depth         int
	Modes         uint16
	bytesPerRow   int
	planes        [8]uint32
	colorMap      uint32
}

// FrontScreen reads the screen structures through IntuitionBase.
func FrontScreen(t Target) (*Screen, error) {
	ib, ver, err := findLibrary(t, "intuition.library")
	if err != nil {
		return nil, err
	}
	p, err := t.ReadMem(ib+60, 4) // IntuitionBase.FirstScreen
	if err != nil {
		return nil, err
	}
	scr := be.Uint32(p)
	if err := plausible(scr); err != nil {
		return nil, errors.New("no screen is open")
	}
	b, err := t.ReadMem(scr, 224)
	if err != nil {
		return nil, err
	}
	s := &Screen{
		Width: int(be.Uint16(b[12:])), Height: int(be.Uint16(b[14:])),
		Modes: be.Uint16(b[44+32:]), colorMap: be.Uint32(b[44+4:]),
		bytesPerRow: int(be.Uint16(b[184:])), Depth: int(b[184+5]),
	}
	rows := int(be.Uint16(b[186:]))
	for i := range s.planes {
		s.planes[i] = be.Uint32(b[192+4*i:])
	}
	// Since 3.0 a screen may use a bitmap allocated elsewhere; the RastPort
	// always points at the real one.
	if ver >= 39 {
		if bm := be.Uint32(b[84+4:]); plausible(bm) == nil {
			if m, err := t.ReadMem(bm, 40); err == nil {
				s.bytesPerRow, rows, s.Depth = int(be.Uint16(m)), int(be.Uint16(m[2:])), int(m[5])
				for i := range s.planes {
					s.planes[i] = be.Uint32(m[8+4*i:])
				}
			}
		}
	}
	s.Title, _ = cstr(t, be.Uint32(b[22:]))
	s.Height = min(s.Height, rows)
	if s.Depth < 1 || s.Depth > 8 || s.Height < 1 || s.Height > 2048 || s.Width < 1 ||
		s.bytesPerRow > 4096 || (s.Width+7)/8 > s.bytesPerRow {
		return nil, errors.New("the front screen is not a native planar screen (graphics card screens cannot be captured)")
	}
	return s, nil
}

// Capture reads the picture. progress receives the share done, 0 to 1.
func (s *Screen) Capture(t Target, progress func(float64)) (*Picture, error) {
	colours, err := s.palette(t)
	if err != nil {
		return nil, err
	}
	p := &Picture{Width: s.Width, Height: s.Height, Depth: s.Depth, Modes: s.Modes, RowBytes: (s.Width + 7) / 8}
	p.SetPalette(colours)
	p.Data = make([]byte, p.RowBytes*s.Depth*s.Height)
	// Planes are read in bands, so an interruption is noticed early and
	// interleaved bitmaps need no special case.
	const band = 32
	steps := s.Depth * ((s.Height + band - 1) / band)
	step := 0
	for i := 0; i < s.Depth; i++ {
		if err := plausible(s.planes[i]); err != nil {
			return nil, err
		}
		for y := 0; y < s.Height; y += band {
			n := min(band, s.Height-y)
			b, err := t.ReadMem(s.planes[i]+uint32(y*s.bytesPerRow), n*s.bytesPerRow)
			if err != nil {
				return nil, err
			}
			for j := 0; j < n; j++ {
				copy(p.Data[((y+j)*s.Depth+i)*p.RowBytes:][:p.RowBytes], b[j*s.bytesPerRow:])
			}
			step++
			if progress != nil {
				progress(float64(step) / float64(steps))
			}
		}
	}
	return p, nil
}

func (s *Screen) palette(t Target) ([]color.RGBA, error) {
	if plausible(s.colorMap) != nil {
		return nil, errors.New("the screen has no colour map")
	}
	cm, err := t.ReadMem(s.colorMap, 16)
	if err != nil {
		return nil, err
	}
	n := min(int(be.Uint16(cm[2:])), 256, 1<<s.Depth)
	if n == 0 {
		return nil, nil
	}
	high, err := t.ReadMem(be.Uint32(cm[4:]), 2*n)
	if err != nil {
		return nil, err
	}
	low := high
	// Type 2 (3.0 and later) adds the lower four bits of each gun.
	if ptr := be.Uint32(cm[12:]); cm[1] >= 2 && plausible(ptr) == nil {
		if low, err = t.ReadMem(ptr, 2*n); err != nil {
			return nil, err
		}
	}
	pal := make([]color.RGBA, n)
	for i := range pal {
		h, l := be.Uint16(high[2*i:]), be.Uint16(low[2*i:])
		gun := func(shift int) uint8 { return uint8(h>>shift&15<<4 | l>>shift&15) }
		pal[i] = color.RGBA{R: gun(8), G: gun(4), B: gun(0), A: 255}
	}
	return pal, nil
}
