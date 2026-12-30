package agent_test

import (
	"bytes"
	"context"
	"errors"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/agentbin"
	"github.com/rlfmendes/amiga-remote-cli/internal/sim"
)

// image mixes long runs, short runs and noise, which take different paths
// through the compression.
func image() []byte {
	r := rand.New(rand.NewSource(1))
	b := make([]byte, agent.ImageSize)
	for i := 0; i < len(b); {
		n := min(1+r.Intn(400), len(b)-i)
		switch r.Intn(3) {
		case 0:
			r.Read(b[i : i+n])
		case 1:
			for j := range n {
				b[i+j] = byte(j / 2)
			}
		}
		i += n
	}
	return b
}

func TestFloppyThereAndBack(t *testing.T) {
	c, m := connect(t, 400)
	want := image()
	m.Floppy.Weak = map[int]int{22: 2}
	var last, total int64
	if err := c.WriteFloppy(context.Background(), 0, want, func(d, n int64) { last, total = d, n }); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m.Floppy.Data, want) || last != agent.ImageSize || total != last {
		t.Fatal("the floppy differs from the image", last, total)
	}
	var got bytes.Buffer
	bad, err := c.ReadFloppy(context.Background(), 0, &got, nil)
	if err != nil || len(bad) != 0 || !bytes.Equal(got.Bytes(), want) {
		t.Fatal("the image differs from the floppy", bad, err)
	}
}

func TestFloppyInfo(t *testing.T) {
	c, m := connect(t, 0)
	f, err := c.Floppy(0)
	if err != nil || f.Name != "amircd" || f.Size() != agent.ImageSize {
		t.Fatalf("%+v %v", f, err)
	}
	m.Floppy.Data = make([]byte, agent.ImageSize)
	if f, err = c.Floppy(0); err != nil || f.Name != "" || f.Unreadable {
		t.Fatalf("%+v %v", f, err)
	}
	m.Floppy = nil
	if _, err = c.Floppy(0); !errors.Is(err, agent.Status(226)) {
		t.Fatal(err)
	}
	if _, err = c.Floppy(1); !errors.Is(err, agent.Status(1132)) {
		t.Fatal(err)
	}
}

func TestFloppyDamage(t *testing.T) {
	c, m := connect(t, 0)
	m.Floppy.Bad = map[int]bool{880: true, 885: true}
	want, _ := agentbin.Disk()
	clear(want[880*512 : 881*512])
	clear(want[885*512 : 886*512])
	var got bytes.Buffer
	bad, err := c.ReadFloppy(context.Background(), 0, &got, nil)
	if err != nil || !reflect.DeepEqual(bad, []int{880, 885}) || !bytes.Equal(got.Bytes(), want) {
		t.Fatal(bad, err)
	}
	for i := range 1760 {
		m.Floppy.Bad[i] = true
	}
	if _, err := c.ReadFloppy(context.Background(), 0, &got, nil); err == nil {
		t.Fatal("an unformatted disk was read")
	}
}

func TestFloppyWriteRefused(t *testing.T) {
	c, m := connect(t, 0)
	before := bytes.Clone(m.Floppy.Data)
	write := func(ctx context.Context, b []byte) error { return c.WriteFloppy(ctx, 0, b, nil) }
	if err := write(context.Background(), make([]byte, 1000)); err == nil {
		t.Error("a short image was accepted")
	}
	if err := write(context.Background(), make([]byte, 2*agent.ImageSize)); err == nil || !strings.Contains(err.Error(), "holds 880 KB") {
		t.Error("a high density image was accepted", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := write(ctx, image()); !errors.Is(err, agent.ErrInterrupted) {
		t.Error(err)
	}
	m.Floppy.Weak = map[int]int{0: 3}
	if err := write(context.Background(), image()); !errors.Is(err, agent.Status(1008)) {
		t.Error("a floppy that keeps failing was accepted", err)
	}
	m.Floppy.Protected = true
	if err := write(context.Background(), image()); !errors.Is(err, agent.Status(214)) {
		t.Error(err)
	}
	if !bytes.Equal(before, m.Floppy.Data) {
		t.Error("the floppy was changed")
	}
}

func TestFloppyNeedsNewAgent(t *testing.T) {
	p, err := sim.Open("sim:agent-old")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c, err := agent.Attach(p, 9600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Floppy(0); err == nil || !strings.Contains(err.Error(), "agent update") {
		t.Fatal(err)
	}
}

func TestParseDrive(t *testing.T) {
	for s, want := range map[string]int{"DF0:": 0, "df3": 3} {
		if n, err := agent.ParseDrive(s); err != nil || n != want {
			t.Error(s, n, err)
		}
	}
	for _, s := range []string{"DF4:", "DH0:", "0", ""} {
		if _, err := agent.ParseDrive(s); err == nil {
			t.Error(s, "was accepted")
		}
	}
}
