// Package sad drives SAD, the Simple Amiga Debugger that exec contains from
// Kickstart 3.0 (V39) on.
package sad

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/link"
)

// Command numbers as V40 and later define them. V39 lacks WRITE_BYTE, and
// expects every following number to be one lower, yet acknowledges with these.
const (
	cmdNop        = 0x00
	cmdWriteByte  = 0x01
	cmdWriteWord  = 0x02
	cmdWriteLong  = 0x03
	cmdNext       = 0x04
	cmdReadWord   = 0x05
	cmdReadLong   = 0x06
	cmdCall       = 0x07
	cmdReturn     = 0x08
	cmdFrame      = 0x09
	cmdAlloc      = 0x0A
	cmdFree       = 0x0B
	cmdWriteArray = 0x0E
	cmdReadArray  = 0x0F
	cmdReset      = 0x10
)

// Baud is the rate SAD always starts at.
const Baud = 9600

// SAD drops a command when its bytes come more than two seconds apart, and
// prompts again two seconds after that.
const recover = 2500 * time.Millisecond

const serper = 0xDFF032

var be = binary.BigEndian

// Client is a connection to a machine that is stopped in SAD.
type Client struct {
	p      link.Port
	v39    bool
	prompt byte
	baud   int
	// ReplyTimeout bounds the wait for each reply byte.
	ReplyTimeout time.Duration
}

var _ amiga.Debugger = (*Client)(nil)

type noAck struct{ cmd byte }

func (e noAck) Error() string { return fmt.Sprintf("SAD did not acknowledge command $%02X", e.cmd) }

// Attach waits for SAD's prompt and identifies its version. When crashed is
// set it also sends the DEL that a machine blinking its power LED looks for.
func Attach(p link.Port, wait time.Duration, crashed bool) (*Client, error) {
	c := &Client{p: p, baud: Baud, ReplyTimeout: 2 * time.Second}
	if err := c.awaitPrompt(wait, crashed); err != nil {
		return nil, err
	}
	if err := c.identify(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Client) awaitPrompt(wait time.Duration, crashed bool) error {
	end := time.Now().Add(wait)
	var last [3]byte
	nextDel := time.Now()
	quiet := true
	for time.Now().Before(end) {
		if crashed && quiet && !time.Now().Before(nextDel) {
			if err := c.p.Write([]byte{0x7F}); err != nil {
				return err
			}
			nextDel = time.Now().Add(400 * time.Millisecond)
		}
		b, err := c.p.Next(200 * time.Millisecond)
		if err == link.ErrTimeout {
			continue
		} else if err != nil {
			return err
		}
		quiet = false
		if last == [3]byte{'S', 'A', 'D'} && isPrompt(b) {
			c.prompt = b
			return nil
		}
		last = [3]byte{last[1], last[2], b}
	}
	return ErrNoPrompt
}

// ErrNoPrompt means that SAD is not active.
var ErrNoPrompt = errors.New("the Amiga is not showing SAD's prompt")

func isPrompt(b byte) bool { return b == 0xBF || b == 0x3F || b == 0x21 }

// identify sends the probe from the SAD autodoc: "read word" at the start of
// ROM, which V39 takes for "read long".
func (c *Client) identify() error {
	for try := 0; try < 3; try++ {
		if err := c.p.Write([]byte{0xAF, 0x05, 0x00, 0xF8, 0x00, 0x00}); err != nil {
			return err
		}
		ack, err := c.awaitAck(cmdReadWord, cmdReadLong)
		if err != nil {
			if err := c.awaitPrompt(2*recover, false); err != nil {
				return err
			}
			continue
		}
		c.v39 = ack == cmdReadLong
		n := 2
		if c.v39 {
			n = 4
		}
		_, err = c.done(ack, n)
		return err
	}
	return errors.New("SAD prompts, but does not react to commands (check the Amiga's RxD line)")
}

// awaitAck looks for 00 <cmd>, stepping over prompts sent in the meantime.
func (c *Client) awaitAck(cmds ...byte) (byte, error) {
	prev := byte(0xFF)
	for i := 0; i < 64; i++ {
		b, err := c.p.Next(c.ReplyTimeout)
		if err == link.ErrTimeout {
			return 0, noAck{cmds[0]}
		} else if err != nil {
			return 0, err
		}
		if prev == 0 {
			for _, cmd := range cmds {
				if b == cmd {
					return b, nil
				}
			}
		}
		prev = b
	}
	return 0, noAck{cmds[0]}
}

func (c *Client) read(n int) ([]byte, error) {
	out := make([]byte, n)
	for i := range out {
		b, err := c.p.Next(c.ReplyTimeout)
		if err != nil {
			return nil, fmt.Errorf("SAD reply stopped after %d of %d bytes: %w", i, n, err)
		}
		out[i] = b
	}
	return out, nil
}

func (c *Client) done(cmd byte, n int) ([]byte, error) {
	b, err := c.read(2 + n)
	if err != nil {
		return nil, err
	}
	if b[0] != 0x1F || b[1] != cmd {
		return nil, fmt.Errorf("SAD answered %02X %02X where the end of command $%02X was expected", b[0], b[1], cmd)
	}
	return b[2:], nil
}

func (c *Client) send(cmd byte, args ...uint32) error {
	wire := cmd
	if c.v39 && cmd > cmdWriteByte {
		wire--
	}
	msg := []byte{0xAF, wire}
	for _, a := range args {
		msg = be.AppendUint32(msg, a)
	}
	return c.sendRaw(cmd, msg)
}

func (c *Client) sendRaw(cmd byte, msg []byte) error {
	if err := c.p.Write(msg); err != nil {
		return err
	}
	_, err := c.awaitAck(cmd)
	return err
}

// resync waits until SAD has dropped a damaged command and prompts again.
func (c *Client) resync() error { return c.awaitPrompt(2*recover, false) }

// retry repeats an operation that is safe to run more than once.
func (c *Client) retry(op func() error) error {
	var err error
	for try := 0; try < 3; try++ {
		if err = op(); err == nil {
			return nil
		}
		if rerr := c.resync(); rerr != nil {
			return errors.Join(err, rerr)
		}
	}
	return err
}

func (c *Client) simple(cmd byte, n int, args ...uint32) (out []byte, err error) {
	if err = c.send(cmd, args...); err == nil {
		out, err = c.done(cmd, n)
	}
	return
}

// Method implements amiga.Target.
func (c *Client) Method() string { return "sad" }

// Version describes the debugger found.
func (c *Client) Version() string {
	if c.v39 {
		return "SAD V39"
	}
	return "SAD V40 or later"
}

// ReadMem implements amiga.Target.
func (c *Client) ReadMem(addr uint32, n int) ([]byte, error) {
	var out []byte
	for len(out) < n {
		// Small blocks keep a retry cheap.
		k := min(n-len(out), 1024)
		var part []byte
		err := c.retry(func() (err error) {
			part, err = c.simple(cmdReadArray, k, addr+uint32(len(out)), uint32(k))
			return
		})
		if err != nil {
			return out, err
		}
		out = append(out, part...)
	}
	return out, nil
}

// WriteMem implements amiga.Target.
func (c *Client) WriteMem(addr uint32, data []byte) error {
	for len(data) > 0 {
		k := min(len(data), 256)
		err := c.retry(func() error {
			if err := c.send(cmdWriteArray, addr, uint32(k)); err != nil {
				return err
			}
			if err := c.p.Write(data[:k]); err != nil {
				return err
			}
			_, err := c.done(cmdWriteArray, 0)
			return err
		})
		if err != nil {
			return err
		}
		addr += uint32(k)
		data = data[k:]
	}
	return nil
}

// Peek implements amiga.Target.
func (c *Client) Peek(addr uint32, width int) (uint32, error) {
	cmd := map[int]byte{1: cmdNext, 2: cmdReadWord, 4: cmdReadLong}[width]
	if cmd == 0 {
		return 0, fmt.Errorf("width must be 1, 2 or 4")
	}
	if c.v39 && width == 2 {
		return 0, fmt.Errorf("word reads are broken in Kickstart 3.0's SAD: %w", amiga.ErrUnsupported)
	}
	// Reading some registers has side effects, so this is never repeated.
	b, err := c.simple(cmd, width, addr)
	if err != nil {
		return 0, err
	}
	var v uint32
	for _, x := range b {
		v = v<<8 | uint32(x)
	}
	return v, nil
}

// Poke implements amiga.Target.
func (c *Client) Poke(addr uint32, width int, v uint32) error {
	if width == 1 && c.v39 {
		return c.WriteMem(addr, []byte{byte(v)})
	}
	cmd := map[int]byte{1: cmdWriteByte, 2: cmdWriteWord, 4: cmdWriteLong}[width]
	if cmd == 0 {
		return fmt.Errorf("width must be 1, 2 or 4")
	}
	if err := c.sendPoke(cmd, addr, width, v); err != nil {
		return err
	}
	_, err := c.done(cmd, 0)
	return err
}

func (c *Client) sendPoke(cmd byte, addr uint32, width int, v uint32) error {
	wire := cmd
	if c.v39 {
		wire--
	}
	msg := be.AppendUint32([]byte{0xAF, wire}, addr)
	for i := width - 1; i >= 0; i-- {
		msg = append(msg, byte(v>>(8*i)))
	}
	return c.sendRaw(cmd, msg)
}

// Call runs a subroutine. It returns when the code does.
func (c *Client) Call(addr uint32) error { _, err := c.simple(cmdCall, 0, addr); return err }

// Alloc obtains memory from AmigaOS. That is only safe when the debugger was
// entered through Debug(), not after a crash or interrupt.
func (c *Client) Alloc(size, flags uint32) (uint32, error) {
	if c.prompt != 0x3F {
		return 0, errors.New("the Amiga did not enter the debugger through Debug(), so allocating memory is unsafe")
	}
	b, err := c.simple(cmdAlloc, 4, size, flags)
	if err != nil {
		return 0, err
	}
	if a := be.Uint32(b); a != 0 {
		return a, nil
	}
	return 0, errors.New("the Amiga has no such memory free")
}

// Free releases memory obtained with Alloc.
func (c *Client) Free(addr uint32) error { _, err := c.simple(cmdFree, 0, addr); return err }

// Regs implements amiga.Debugger.
func (c *Client) Regs() (*amiga.Regs, error) {
	var ptr []byte
	err := c.retry(func() (err error) { ptr, err = c.simple(cmdFrame, 4); return })
	if err != nil {
		return nil, err
	}
	f, err := c.ReadMem(be.Uint32(ptr), 86)
	if err != nil {
		return nil, err
	}
	r := &amiga.Regs{VBR: be.Uint32(f), USP: be.Uint32(f[12:]), SR: be.Uint16(f[80:]), PC: be.Uint32(f[82:])}
	for i := range r.D {
		r.D[i] = be.Uint32(f[16+4*i:])
	}
	for i := range r.A {
		r.A[i] = be.Uint32(f[48+4*i:])
	}
	r.Reason = map[byte]string{
		0x3F: "called through Debug()", 0xBF: "interrupted (NMI)", 0x21: "crashed; cannot continue",
	}[c.prompt]
	return r, nil
}

// Resume implements amiga.Debugger.
func (c *Client) Resume() error { return c.send(cmdReturn, 0) }

// Reset implements amiga.Target.
func (c *Client) Reset() error { return c.send(cmdReset, 0xFFFFFFFF) }

// KeepAlive answers SAD's heartbeat; after ten unanswered ones it gives up.
func (c *Client) KeepAlive() error {
	return c.retry(func() error { _, err := c.simple(cmdNop, 0); return err })
}

// SetBaud reprograms the serial port. SAD returns to 9600 when it is left.
func (c *Client) SetBaud(baud int, pal bool) error {
	clock := 3579545
	if pal {
		clock = 3546895
	}
	period := (clock+baud/2)/baud - 1
	if period < 1 || period > 0x7FFF {
		return fmt.Errorf("%d baud is out of range", baud)
	}
	// The end of this command already comes at the new rate; ignore it.
	if err := c.sendPoke(cmdWriteWord, serper, 2, uint32(period)); err != nil {
		return err
	}
	if err := c.p.SetBaud(baud); err != nil {
		return err
	}
	c.baud = baud
	if err := c.resync(); err != nil {
		return fmt.Errorf("lost contact after changing to %d baud: %w", baud, err)
	}
	return c.KeepAlive()
}

// Close leaves the Amiga in the debugger, at its standard rate.
func (c *Client) Close() error {
	if c.baud != Baud {
		_ = c.SetBaud(Baud, true)
	}
	return c.p.Close()
}
