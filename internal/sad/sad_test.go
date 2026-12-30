package sad_test

import (
	"bytes"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/link"
	"github.com/rlfmendes/amiga-remote-cli/internal/sad"
	"github.com/rlfmendes/amiga-remote-cli/internal/sim"
)

func connect(t *testing.T, kick uint16) (*sad.Client, *sim.Machine) {
	t.Helper()
	host, remote := net.Pipe()
	m := sim.NewMachine(kick)
	go sim.ServeSAD(remote, m, kick == 39)
	c, err := sad.Attach(link.FromConn(host), 5*time.Second, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { host.Close() })
	return c, m
}

func TestBothVersions(t *testing.T) {
	for kick, version := range map[uint16]string{39: "SAD V39", 40: "SAD V40 or later"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			c, m := connect(t, kick)
			if c.Version() != version {
				t.Fatalf("identified as %s", c.Version())
			}
			// Longer than one block in both directions.
			data := bytes.Repeat([]byte("SAD\xBF\x00\x0F\x1F"), 300)
			if err := c.WriteMem(0x100001, data); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(m.Mem[0x100001:0x100001+len(data)], data) {
				t.Fatal("memory was not written")
			}
			back, err := c.ReadMem(0x100001, len(data))
			if err != nil || !bytes.Equal(back, data) {
				t.Fatalf("read back differently: %v", err)
			}
			for _, w := range []int{1, 2, 4} {
				if err := c.Poke(0x120000, w, 0x5A); err != nil {
					t.Fatal(err)
				}
				v, err := c.Peek(0x120000, w)
				if w == 2 && kick == 39 {
					if !errors.Is(err, amiga.ErrUnsupported) {
						t.Fatalf("the broken word read gave %v", err)
					}
				} else if err != nil || v != 0x5A {
					t.Fatalf("width %d: %X %v", w, v, err)
				}
			}
			r, err := c.Regs()
			if err != nil || r.PC != 0x00F80C14 || r.D[7] != 0xD0000007 || r.A[6] != 0xA0000006 || r.SR != 0x2000 {
				t.Fatalf("%+v %v", r, err)
			}
			if err := c.Call(0x4000); err != nil || len(m.Calls) != 1 || m.Calls[0] != 0x4000 {
				t.Fatalf("calls %v, %v", m.Calls, err)
			}
			if err := c.KeepAlive(); err != nil {
				t.Fatal(err)
			}
			if err := c.Reset(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRecoversFromALostByte(t *testing.T) {
	host, remote := net.Pipe()
	defer host.Close()
	go sim.ServeSAD(remote, sim.NewMachine(40), false)
	p := &lossy{Port: link.FromConn(host)}
	c, err := sad.Attach(p, 5*time.Second, false)
	if err != nil {
		t.Fatal(err)
	}
	c.ReplyTimeout = 200 * time.Millisecond
	p.drop = true
	b, err := c.ReadMem(4, 4)
	if err != nil || !bytes.Equal(b, []byte{0, 0, 0x10, 0}) {
		t.Fatalf("% X %v", b, err)
	}
}

type lossy struct {
	link.Port
	drop bool
}

func (l *lossy) Write(b []byte) error {
	if l.drop {
		l.drop = false
		b = b[:len(b)-1]
	}
	return l.Port.Write(b)
}
