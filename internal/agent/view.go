package agent

import (
	"errors"
	"image/color"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
)

// Requests whose loss people would notice are repeated early. amircd answers
// them at once, even on a 68000, but the Amiga may miss one while it draws.
const quick = 400 * time.Millisecond

// StatusNoView is the answer of an amircd that is too old for OpView.
const StatusNoView = Status(1005)

// Tokens of the encoded picture; see docs/PROTOCOL.md.
const (
	tokenLiteral = 0x00
	tokenSkip    = 0x40
	tokenAbove   = 0x80
	tokenFill    = 0xC0
	tokenLong    = 0x3F
)

// View is the host's copy of the Amiga's front screen.
type View struct {
	amiga.Picture
	Title              string
	PointerX, PointerY int
}

// ViewChange tells what one update did.
type ViewChange struct {
	Layout bool // another size or number of colours; the picture starts out empty
	Colors bool // another palette
	// Rows From up to To may differ.
	From, To int
	Share    float64 // how far down the update got, 1 at the end of the picture
}

// ReadView asks for what changed on the front screen, in at most size bytes.
// Pass the answer to View.Apply. fresh forgets what was sent before.
func (c *Client) ReadView(fresh bool, size int) ([]byte, error) {
	flags := byte(0)
	if fresh {
		flags = 1
	}
	c.watching = true
	return c.doTurn(OpView, []byte{flags, 0, byte(size >> 8), byte(size)}, maxPayload, quick)
}

// StopView lets amircd free its copy of the screen.
func (c *Client) StopView() error {
	c.watching = false
	_, err := c.do(OpView, []byte{2, 0, 0, 0}, 4, quick)
	return err
}

// CanView tells whether this amircd knows OpView.
func (c *Client) CanView() bool { return !errors.Is(c.StopView(), StatusNoView) }

// Capture reads the whole front screen.
func (c *Client) Capture(progress func(float64)) (*View, error) {
	var v View
	defer c.StopView()
	for fresh := true; ; fresh = false {
		b, err := c.ReadView(fresh, c.Hello.MaxData)
		if err != nil {
			return nil, err
		}
		ch, err := v.Apply(b)
		if err != nil {
			return nil, err
		}
		if progress != nil {
			progress(ch.Share)
		}
		if ch.Share == 1 {
			return &v, nil
		}
	}
}

var errView = errors.New("amircd sent an inconsistent screen update")

// Apply changes the view as an answer to ReadView says.
func (v *View) Apply(b []byte) (ch ViewChange, err error) {
	if len(b) < 14 {
		return ch, errView
	}
	flags := b[0]
	v.PointerX, v.PointerY = int(int16(be.Uint16(b[2:]))), int(int16(be.Uint16(b[4:])))
	at, end := int(be.Uint32(b[6:])), int(be.Uint32(b[10:]))
	b = b[14:]
	if flags&1 != 0 {
		if len(b) < 8 || len(b) < 8+int(b[7]) {
			return ch, errView
		}
		ch.Layout = true
		v.Width, v.Height, v.Modes, v.Depth = int(be.Uint16(b)), int(be.Uint16(b[2:])), be.Uint16(b[4:]), int(b[6])
		if v.Width < 1 || v.Height < 1 || v.Depth < 1 || v.Depth > 8 {
			v.Width, v.Height, v.Data = 0, 0, nil
			return ch, errView
		}
		v.RowBytes = (v.Width + 15) / 16 * 2
		v.Data = make([]byte, v.RowBytes*v.Depth*v.Height)
		v.SetPalette(nil)
		v.Title = amiga.Latin1(b[8 : 8+int(b[7])])
		b = b[8+int(b[7]):]
	}
	if flags&2 != 0 {
		if len(b) < 2 || len(b) < 2+3*int(be.Uint16(b)) {
			return ch, errView
		}
		ch.Colors = true
		pal := make([]color.RGBA, be.Uint16(b))
		b = b[2:]
		for i := range pal {
			pal[i] = color.RGBA{R: b[0], G: b[1], B: b[2], A: 255}
			b = b[3:]
		}
		v.SetPalette(pal)
	}
	line := v.RowBytes * v.Depth
	if at > end || end > len(v.Data) || line == 0 {
		return ch, errView
	}
	ch.Share = float64(end) / float64(len(v.Data))
	first, last := end, at // of the bytes that were touched
	for len(b) > 0 {
		kind, n := b[0]&0xC0, int(b[0]&0x3F)+1
		b = b[1:]
		if n == tokenLong+1 && (kind == tokenSkip || kind == tokenAbove) {
			if len(b) < 2 {
				return ch, errView
			}
			n = int(be.Uint16(b))
			b = b[2:]
		}
		if at+n > end {
			return ch, errView
		}
		dst := v.Data[at : at+n]
		switch kind {
		case tokenLiteral:
			if len(b) < n {
				return ch, errView
			}
			copy(dst, b)
			b = b[n:]
		case tokenAbove:
			if at < line {
				return ch, errView
			}
			for i := range dst { // the source may overlap what this writes
				dst[i] = v.Data[at-line+i]
			}
		case tokenFill:
			if len(b) < 1 {
				return ch, errView
			}
			for i := range dst {
				dst[i] = b[0]
			}
			b = b[1:]
		}
		at += n
		if kind != tokenSkip {
			first, last = min(first, at-n), at
		}
	}
	if first < last {
		ch.From, ch.To = first/line, (last+line-1)/line
	}
	return ch, nil
}
