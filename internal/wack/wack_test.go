package wack

import (
	"bytes"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/link"
	"github.com/rlfmendes/amiga-remote-cli/internal/sim"
)

func connect(t *testing.T) (*Client, *sim.Machine) {
	t.Helper()
	host, remote := net.Pipe()
	m := sim.NewMachine(34)
	go sim.ServeWack(remote, m)
	c, err := Attach(link.FromConn(host), time.Second, false)
	if err != nil {
		t.Fatal(err)
	}
	c.Quiet = 3 * time.Millisecond
	t.Cleanup(func() { host.Close() })
	return c, m
}

func TestMemory(t *testing.T) {
	c, m := connect(t)
	// Odd at both ends, longer than a block, and full of text that looks like
	// parts of a frame.
	data := bytes.Repeat([]byte("100080 4AFC = \r\n\x00"), 9)
	data = data[:len(data)-2]
	m.Mem[0x100000], m.Mem[0x100001+len(data)] = 0x11, 0x22
	if err := c.WriteMem(0x100001, data); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m.Mem[0x100001:0x100001+len(data)], data) {
		t.Fatal("memory was not written")
	}
	if m.Mem[0x100000] != 0x11 || m.Mem[0x100001+len(data)] != 0x22 {
		t.Fatal("a neighbouring byte changed")
	}
	back, err := c.ReadMem(0x100001, len(data))
	if err != nil || !bytes.Equal(back, data) {
		t.Fatalf("read back differently: %v", err)
	}
	if err := c.Poke(0x120000, 4, 0xDEADBEEF); err != nil {
		t.Fatal(err)
	}
	if v, err := c.Peek(0x120000, 4); err != nil || v != 0xDEADBEEF {
		t.Fatalf("%X %v", v, err)
	}
	if err := c.Poke(0x120000, 1, 1); !errors.Is(err, amiga.ErrUnsupported) {
		t.Fatalf("writing a byte gave %v", err)
	}
}

func TestSystem(t *testing.T) {
	c, _ := connect(t)
	s, err := amiga.ReadSystem(c)
	if err != nil || s.Release != "1.3" || len(s.Memory) != 1 {
		t.Fatalf("%+v %v", s, err)
	}
	r, err := c.Regs()
	if err != nil || r.PC != 0xF80C14 || r.D[7] != 0xD0000007 || r.A[6] != 0xA0000006 {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestReset(t *testing.T) {
	c, m := connect(t)
	if err := c.Reset(); err == nil && !m.Reset {
		t.Fatal("no reset")
	}
}

// These are the examples printed in the manual.
func TestManualExamples(t *testing.T) {
	frame := "f000c4\r\n" +
		"F000C4 6578 6563 2E6C 6962 7261 7279 0000 4AFC  e x e c . l i b r a r y . . . .\r\n" +
		"F000D4 00F0 00D2 00F0 2918 0019 0978 00F0 00C4  . . . . . . ) . . . . x . . . .\r\n"
	b, ok := parseFrame(frame, 0xF000C4, 32)
	if !ok || string(b[:12]) != "exec.library" || b[31] != 0xC4 {
		t.Fatalf("% X %v", b, ok)
	}
	if _, ok := parseFrame(frame, 0xF000C6, 16); ok {
		t.Fatal("accepted a frame for another address")
	}
	r := parseRegs("ROM-Wack\r\nPC: F00AB4 SR: 0000 USP: 001268 SSP: 07FFE8 TRAP: 0000 TASK: 0008B8\r\n" +
		"DR: 00000001 00000004 0000000C 00000AB4 00000001 0000001C 00000914 00000914\r\n" +
		"AR: 00000AB4 00F0D348 00011A80 00000B8C 00F20770 00F20380 00000604\r\nSF: 0000 00F0 0AB4\r\n")
	if r == nil || r.PC != 0xF00AB4 || r.SSP != 0x7FFE8 || r.D[7] != 0x914 || r.A[6] != 0x604 {
		t.Fatalf("%+v", r)
	}
	if !prompt.MatchString("DFF09C xxxx = ") || !prompt.MatchString("001400 0280 = ") {
		t.Fatal("prompts are not recognised")
	}
}

func TestInstall(t *testing.T) {
	c, m := connect(t)
	data := bytes.Repeat([]byte("amircd\x00\xC4"), 20)
	if err := c.Install("C:amircd", data, "Run C:amircd", nil); err != nil {
		t.Fatal(err)
	}
	want := payload("C:amircd", data, "Run C:amircd")
	if !bytes.Equal(m.Loaded, want) || !bytes.HasSuffix(m.Loaded, data) {
		t.Fatal("the block arrived differently")
	}
	at := be.Uint32(m.Mem[0x1F000:])
	stub := m.Mem[at:][:len(loader1)]
	if !bytes.Equal(stub[:len(stub)-4], loader1[:len(loader1)-4]) || be.Uint32(stub[len(stub)-4:]) != 0xFF6698 {
		t.Fatal("the loader does not return to the program")
	}
}

func TestInstallRefusesCrash(t *testing.T) {
	c, m := connect(t)
	task := be.Uint32(m.Mem[0x1000+thisTask:])
	m.Mem[task+8] = 1 // a task, not a process
	if err := c.Install("C:amircd", nil, "", nil); !errors.Is(err, ErrStillHere) || m.Loaded != nil {
		t.Fatalf("got %v", err)
	}
}
