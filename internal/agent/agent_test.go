package agent_test

import (
	"bytes"
	"context"
	"errors"
	"math/rand"
	"net"
	"testing"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/link"
	"github.com/rlfmendes/amiga-remote-cli/internal/sim"
)

// noisy damages the first copy of every nth message in each direction.
type noisy struct {
	link.Port
	n, sent, got int
}

func (p *noisy) Write(b []byte) error {
	p.sent++
	if p.n > 0 && p.sent%p.n == 0 {
		b = append([]byte{}, b...)
		b[len(b)-1] ^= 0x10
	}
	return p.Port.Write(b)
}

func (p *noisy) Next(d time.Duration) (byte, error) {
	b, err := p.Port.Next(d)
	p.got++
	if p.n > 0 && p.got%(700*p.n) == 0 {
		b ^= 0x04
	}
	return b, err
}

func connect(t *testing.T, noise int) (*agent.Client, *sim.Machine) {
	t.Helper()
	host, remote := net.Pipe()
	m := sim.NewMachine(40)
	go sim.ServeAgent(remote, m)
	port := &noisy{Port: link.FromConn(host)}
	// On a pipe the rate only sets how long a lost message holds things up.
	c, err := agent.Attach(port, 921600)
	if err != nil {
		t.Fatal(err)
	}
	port.n = noise
	c.Timeout = 50 * time.Millisecond
	t.Cleanup(func() { host.Close() })
	return c, m
}

func TestCRC(t *testing.T) {
	// The published check value of CRC-16/CCITT-FALSE.
	if got := agent.CRC([]byte("123456789")); got != 0x29B1 {
		t.Fatalf("got %04X", got)
	}
}

func TestFilesSurviveANoisyLine(t *testing.T) {
	c, _ := connect(t, 5)
	data := make([]byte, 5000)
	rand.New(rand.NewSource(1)).Read(data)
	if err := c.WriteFile("RAM:data", bytes.NewReader(data), nil); err != nil {
		t.Fatal(err)
	}
	var back bytes.Buffer
	if err := c.ReadFile("RAM:data", &back, nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back.Bytes(), data) {
		t.Fatal("the file changed on the way")
	}
}

func TestFileOperations(t *testing.T) {
	c, _ := connect(t, 0)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(c.Mkdir("RAM:Größe"))
	check(c.WriteFile("RAM:Größe/a", bytes.NewReader(nil), nil))
	check(c.Rename("RAM:Größe/a", "RAM:Größe/b"))
	list, err := c.List("RAM:Größe")
	check(err)
	if len(list) != 1 || list[0].Name != "b" || list[0].Dir {
		t.Fatalf("unexpected listing %+v", list)
	}
	if err := c.Delete("RAM:Größe"); !errors.Is(err, agent.Status(216)) {
		t.Fatalf("deleting a full directory gave %v", err)
	}
	check(c.Delete("RAM:Größe/b"))
	check(c.Delete("RAM:Größe"))
	if _, err := c.Stat("RAM:Größe"); !errors.Is(err, agent.Status(205)) {
		t.Fatalf("stat of a deleted directory gave %v", err)
	}
}

func TestRun(t *testing.T) {
	c, _ := connect(t, 0)
	var out bytes.Buffer
	rc, err := c.Run(context.Background(), "SYS:", "echo hello", 4096, &out)
	if err != nil || rc != 0 || out.String() != "hello\n" {
		t.Fatalf("rc %d, err %v, output %q", rc, err, out.String())
	}
	rc, err = c.Run(context.Background(), "SYS:", "nonsense", 4096, &out)
	if err != nil || rc != 10 {
		t.Fatalf("rc %d, err %v", rc, err)
	}
}

func TestSystemOverAgent(t *testing.T) {
	c, _ := connect(t, 0)
	s, err := amiga.ReadSystem(c)
	if err != nil || s.Release != "3.1" {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestJoin(t *testing.T) {
	for _, c := range [][3]string{
		{"SYS:", "S", "SYS:S"}, {"SYS:S", "x", "SYS:S/x"}, {"SYS:S/a", "/", "SYS:S"},
		{"SYS:S", "/", "SYS:"}, {"SYS:", "/", "SYS:"}, {"SYS:a/b", "//c", "SYS:c"},
		{"SYS:a/b", ":c", "SYS:c"}, {"SYS:a", "RAM:", "RAM:"}, {"SYS:a", "", "SYS:a"},
		{"SYS:a", "b/", "SYS:a/b"},
	} {
		if got := agent.Join(c[0], c[1]); got != c[2] {
			t.Errorf("Join(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestKeyCombo(t *testing.T) {
	evs, err := agent.KeyCombo("ctrl+C")
	if err != nil || len(evs) != 4 {
		t.Fatalf("%v %v", evs, err)
	}
	if evs[0].Code != 0x63 || evs[1].Code != 0x33 || evs[1].Qualifier != 8 || evs[2].Code != 0xB3 || evs[3].Code != 0xE3 {
		t.Fatalf("%+v", evs)
	}
	for _, bad := range []string{"", "hyper+a", "ctrl+", "f11"} {
		if _, err := agent.KeyCombo(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if evs, err := agent.KeyCombo("+"); err != nil || evs[0].Code != 0x0C || evs[0].Qualifier != 1 {
		t.Errorf("plus: %v %v", evs, err)
	}
}

// late hands out the first byte only when the time for it is just over.
type late struct {
	link.Port
	data []byte
}

func (p *late) Next(d time.Duration) (byte, error) {
	if len(p.data) == 0 {
		return 0, link.ErrTimeout
	}
	b := p.data[0]
	if p.data = p.data[1:]; b == 0xA5 {
		time.Sleep(d + time.Millisecond)
	}
	return b, nil
}

func TestFrameThatBeginsAtTheLastMoment(t *testing.T) {
	p := &late{data: agent.Frame(agent.OpPing, 7, []byte("hello"))}
	op, seq, body, err := agent.ReadFrame(p, 5*time.Millisecond, time.Second)
	if err != nil || op != agent.OpPing || seq != 7 || string(body) != "hello" {
		t.Fatal(op, seq, body, err)
	}
}
