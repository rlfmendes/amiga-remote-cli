package agent_test

import (
	"bytes"
	"math/rand"
	"reflect"
	"testing"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
)

func TestViewFollowsTheScreen(t *testing.T) {
	c, _ := connect(t, 3)
	scr, err := amiga.FrontScreen(c)
	if err != nil {
		t.Fatal(err)
	}
	var v agent.View
	follow := func() {
		t.Helper()
		for share := 0.0; share < 1; {
			b, err := c.ReadView(false, 384)
			if err != nil {
				t.Fatal(err)
			}
			ch, err := v.Apply(b)
			if err != nil {
				t.Fatal(err)
			}
			share = ch.Share
		}
		want, err := scr.Capture(c, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(v.Image().Pix, want.Image().Pix) {
			t.Fatal("the picture differs from the screen")
		}
	}
	follow()
	// Draw into both planes. The bitmap is in the front screen, which the third
	// library, intuition, points at.
	r := rand.New(rand.NewSource(1))
	libs, err := amiga.ReadList(c, "libs")
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.Peek(libs[2].Addr+60, 4)
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.ReadMem(first+192, 8)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range [][]byte{b[:4], b[4:]} {
		plane := uint32(p[0])<<24 | uint32(p[1])<<16 | uint32(p[2])<<8 | uint32(p[3])
		noise := make([]byte, 700)
		r.Read(noise)
		if err := c.WriteMem(plane+2000, noise); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Input(agent.MoveTo(12, 34)); err != nil {
		t.Fatal(err)
	}
	follow()
	if v.PointerX != 12 || v.PointerY != 34 {
		t.Fatalf("the pointer is at %d,%d", v.PointerX, v.PointerY)
	}
	if err := c.StopView(); err != nil {
		t.Fatal(err)
	}
	follow() // starts again by itself
}

func TestApply(t *testing.T) {
	// 32 x 2 pixels in 1 plane, 2 colours: a fill and a literal, then a copy.
	msg := []byte{3, 0, 0, 5, 0xFF, 0xFF, 0, 0, 0, 0, 0, 0, 0, 8, 0, 32, 0, 2, 0, 0, 1, 0,
		0, 2, 1, 2, 3, 4, 5, 6,
		0xC0 | 2, 0xAA, 0x00, 0x81, 0x80 | 3}
	var v agent.View
	ch, err := v.Apply(msg)
	if err != nil || ch != (agent.ViewChange{Layout: true, Colors: true, From: 0, To: 2, Share: 1}) {
		t.Fatalf("%+v %v", ch, err)
	}
	if want := []byte{0xAA, 0xAA, 0xAA, 0x81, 0xAA, 0xAA, 0xAA, 0x81}; !bytes.Equal(v.Data, want) {
		t.Fatalf("% X", v.Data)
	}
	if v.PointerX != 5 || v.PointerY != -1 {
		t.Fatalf("the pointer is at %d,%d", v.PointerX, v.PointerY)
	}
	// Whatever arrives must neither crash nor leave a view that does.
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 20000; i++ {
		bad := append([]byte{}, msg[:r.Intn(len(msg)+1)]...)
		for j := 0; j < 1+r.Intn(3) && len(bad) > 0; j++ {
			k := r.Intn(len(bad))
			if k == 14 || k == 16 { // no huge pictures
				continue
			}
			bad[k] = byte(r.Int())
		}
		_, _ = v.Apply(bad)
		for y := 0; y < v.Height; y++ {
			v.AppendRow(nil, y)
		}
	}
}

func TestControls(t *testing.T) {
	var c agent.Controls
	type ev = agent.InputEvent
	var got []ev
	got = append(got, c.Key("ShiftLeft", true, false)...)
	got = append(got, c.Key("KeyA", true, false)...)
	got = append(got, c.Key("KeyA", true, false)...)
	got = append(got, c.Key("KeyA", false, false)...)
	got = append(got, c.Key("BrowserHome", true, false)...)
	press, err := c.Button("left", true)
	if err != nil {
		t.Fatal(err)
	}
	got = append(append(got, press...), c.Move(3, 4))
	got = append(got, c.Release()...)
	want := []ev{
		{Class: 1, Code: 0x60, Qualifier: 1}, {Class: 1, Code: 0x20, Qualifier: 1}, {Class: 1, Code: 0x20, Qualifier: 0x201},
		{Class: 1, Code: 0xA0, Qualifier: 1}, {Class: 2, Code: 0x68, Qualifier: 0xC001}, {Class: 4, Qualifier: 0x4001, X: 3, Y: 4},
		{Class: 2, Code: 0xE8, Qualifier: 0x8001}, {Class: 1, Code: 0xE0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if more := c.Release(); len(more) > 0 {
		t.Fatalf("released twice: %+v", more)
	}
}
