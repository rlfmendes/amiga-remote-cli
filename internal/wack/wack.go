// Package wack drives ROM-Wack, the debugger in Kickstart 1.x and 2.x. It is
// made for people: it echoes keys and prints frames of text. This follows
// chapter 8 of the ROM Kernel Reference Manual: Exec.
package wack

import (
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/link"
)

// Baud is the only rate ROM-Wack uses.
const Baud = 9600

const (
	keyClear = "\x18" // drops a half-typed line
	keyDel   = 0x7F   // catches a machine that is blinking its power LED

	blockSize = 128 // bytes per frame; small, so that a retry is cheap
)

var be = binary.BigEndian

// Client is a connection to a machine that is stopped in ROM-Wack.
type Client struct {
	p     link.Port
	frame int // current frame size, -1 when unknown
	regs  *amiga.Regs
	// Quiet is the silence that ends an answer of unknown length.
	Quiet time.Duration
	// Timeout bounds the wait for an answer.
	Timeout time.Duration
}

var _ amiga.Debugger = (*Client)(nil)

// Attach finds out whether ROM-Wack is listening. When crashed is set it first
// waits for a machine that blinks its power LED.
func Attach(p link.Port, wait time.Duration, crashed bool) (*Client, error) {
	c := &Client{p: p, frame: -1, Quiet: 100 * time.Millisecond, Timeout: 2 * time.Second}
	end := time.Now().Add(wait)
	for {
		if crashed {
			// Stop at the first answer: more DELs upset ROM-Wack.
			if err := p.Write([]byte{keyDel}); err != nil {
				return nil, err
			}
			b, err := p.Next(400 * time.Millisecond)
			if err != nil && err != link.ErrTimeout {
				return nil, err
			}
			if err == nil {
				rest, err := c.collect(nil)
				if err != nil {
					return nil, err
				}
				c.regs = parseRegs(string(b) + rest)
				crashed = false
			}
		}
		if !crashed {
			ok, err := c.probe()
			if err != nil {
				return nil, err
			}
			if ok {
				return c, nil
			}
		}
		if !time.Now().Before(end) {
			return nil, errors.New("the Amiga does not answer like ROM-Wack")
		}
	}
}

// probe asks for a frame at address 4, where every Amiga holds ExecBase.
func (c *Client) probe() (bool, error) {
	if err := c.p.Flush(); err != nil {
		return false, err
	}
	if err := c.p.Write([]byte(keyClear)); err != nil {
		return false, err
	}
	if _, err := c.collect(nil); err != nil {
		return false, err
	}
	old := c.Timeout
	c.Timeout = 500 * time.Millisecond
	defer func() { c.Timeout = old }()
	_, err := c.readBlock(4, 4)
	if errors.Is(err, errNoAnswer) {
		c.frame = -1
		return false, nil
	}
	return err == nil, err
}

var errNoAnswer = errors.New("ROM-Wack did not give the expected answer")

// collect gathers text until done accepts it, or until the line falls silent.
func (c *Client) collect(done func(string) bool) (string, error) {
	var sb strings.Builder
	end := time.Now().Add(c.Timeout)
	for time.Now().Before(end) {
		b, err := c.p.Next(c.Quiet)
		if err == link.ErrTimeout {
			if done == nil {
				break
			}
			continue
		} else if err != nil {
			return sb.String(), err
		}
		sb.WriteByte(b)
		if done != nil && done(sb.String()) {
			return sb.String(), nil
		}
	}
	return sb.String(), nil
}

// enter types a line. ROM-Wack has no input buffer, so each key waits for the
// echo of the one before.
func (c *Client) enter(line string, done func(string) bool) (string, error) {
	if err := c.send(line); err != nil {
		return "", err
	}
	return c.collect(done)
}

// send types a line and leaves the answer unread.
func (c *Client) send(line string) error {
	for i := 0; i < len(line); i++ {
		if err := c.p.Write([]byte{line[i]}); err != nil {
			return err
		}
		if _, err := c.p.Next(c.Timeout); err == link.ErrTimeout {
			return errNoAnswer
		} else if err != nil {
			return err
		}
	}
	return c.p.Write([]byte{'\r'})
}

// settle consumes the rest of an answer, so nothing is typed over it.
func (c *Client) settle() error { _, err := c.collect(nil); return err }

// retry repeats an operation that is safe to run more than once.
func (c *Client) retry(op func() error) error {
	var err error
	for try := 0; try < 3; try++ {
		if err = op(); !errors.Is(err, errNoAnswer) {
			return err
		}
		if werr := c.p.Write([]byte(keyClear + "\r")); werr != nil {
			return werr
		}
		if serr := c.settle(); serr != nil {
			return serr
		}
		c.frame = -1
	}
	return err
}

func (c *Client) setFrame(n int) error {
	if c.frame == n {
		return nil
	}
	if _, err := c.enter(fmt.Sprintf(":%x", n), nil); err != nil {
		return err
	}
	c.frame = n
	return nil
}

// parseFrame picks n bytes starting at addr out of printed frame lines:
// an address, words of memory, and the same as text.
func parseFrame(text string, addr uint32, n int) ([]byte, bool) {
	var out []byte
	for _, line := range strings.FieldsFunc(text, func(r rune) bool { return r == '\r' || r == '\n' }) {
		if len(out) >= n {
			break
		}
		f := strings.Fields(line)
		if len(f) < 2 || !isAddress(f[0], addr+uint32(len(out))) {
			continue
		}
		words := min((n-len(out)+1)/2, 8)
		if len(f) < 1+words {
			return nil, false
		}
		for _, w := range f[1 : 1+words] {
			v, err := strconv.ParseUint(w, 16, 16)
			if err != nil || len(w) != 4 {
				return nil, false
			}
			out = be.AppendUint16(out, uint16(v))
		}
	}
	return out, len(out) == n
}

// isAddress accepts six digits, which drop the top byte, up to eight.
func isAddress(s string, want uint32) bool {
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil || len(s) < 6 {
		return false
	}
	if len(s) == 6 {
		want &= 0xFFFFFF
	}
	return uint32(v) == want
}

func (c *Client) readBlock(addr uint32, n int) ([]byte, error) {
	if err := c.setFrame(n); err != nil {
		return nil, err
	}
	var out []byte
	if _, err := c.enter(fmt.Sprintf("%x", addr), func(s string) bool {
		if !strings.HasSuffix(s, " ") && !strings.HasSuffix(s, "\n") && !strings.HasSuffix(s, "\r") {
			return false
		}
		b, ok := parseFrame(s, addr, n)
		if ok {
			out = b
		}
		return ok
	}); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errNoAnswer
	}
	return out, c.settle()
}

// Method implements amiga.Target.
func (c *Client) Method() string { return "wack" }

// ReadMem implements amiga.Target.
func (c *Client) ReadMem(addr uint32, n int) ([]byte, error) {
	if n <= 0 {
		return nil, nil
	}
	start := addr &^ 1
	total := (n + int(addr-start) + 1) &^ 1
	var out []byte
	for len(out) < total {
		k := min(total-len(out), blockSize)
		var part []byte
		err := c.retry(func() (err error) {
			part, err = c.readBlock(start+uint32(len(out)), k)
			return
		})
		if err != nil {
			return nil, err
		}
		out = append(out, part...)
	}
	return out[addr-start:][:n], nil
}

var prompt = regexp.MustCompile(`([0-9A-Fa-f]{6,8})\s+([0-9A-Fa-f]{4}|[xX]{4})\s*=\s*$`)

// alter stores words with the "alter" command. With a frame size of zero it
// does not read them first, as write-only registers require.
func (c *Client) alter(addr uint32, words []uint16) error {
	if err := c.setFrame(0); err != nil {
		return err
	}
	if _, err := c.enter(fmt.Sprintf("%x", addr), nil); err != nil {
		return err
	}
	at := func(a uint32) func(string) bool {
		return func(s string) bool {
			m := prompt.FindStringSubmatch(s)
			return m != nil && isAddress(m[1], a)
		}
	}
	text, err := c.enter("alter", at(addr))
	for i, w := range words {
		if err != nil {
			return err
		}
		// Never type a value unless it goes where it should.
		if !at(addr + uint32(2*i))(text) {
			return errNoAnswer
		}
		// The space after "=" may still be on its way.
		if err := c.settle(); err != nil {
			return err
		}
		text, err = c.enter(fmt.Sprintf("%x", w), at(addr+uint32(2*i+2)))
	}
	if err != nil {
		return err
	}
	if err := c.settle(); err != nil {
		return err
	}
	if err := c.p.Write([]byte{'\r'}); err != nil {
		return err
	}
	return c.settle()
}

// WriteMem implements amiga.Target. It reads everything back to verify it.
func (c *Client) WriteMem(addr uint32, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	start := addr &^ 1
	buf := append([]byte{}, data...)
	if start != addr {
		b, err := c.ReadMem(start, 1)
		if err != nil {
			return err
		}
		buf = append(b, buf...)
	}
	if len(buf)%2 != 0 {
		b, err := c.ReadMem(start+uint32(len(buf)), 1)
		if err != nil {
			return err
		}
		buf = append(buf, b...)
	}
	for off := 0; off < len(buf); off += blockSize {
		block := buf[off:min(off+blockSize, len(buf))]
		words := make([]uint16, len(block)/2)
		for i := range words {
			words[i] = be.Uint16(block[2*i:])
		}
		a := start + uint32(off)
		if err := c.retry(func() error { return c.alter(a, words) }); err != nil {
			return err
		}
		back, err := c.ReadMem(a, len(block))
		if err != nil {
			return err
		}
		if string(back) != string(block) {
			return fmt.Errorf("memory at $%08X did not keep what was written", a)
		}
	}
	return nil
}

// Peek implements amiga.Target. ROM-Wack only knows words, so a long takes two
// accesses, and a byte also reads its neighbour.
func (c *Client) Peek(addr uint32, width int) (uint32, error) {
	b, err := c.ReadMem(addr, width)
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
	switch width {
	case 2:
		return c.alter(addr, []uint16{uint16(v)})
	case 4:
		return c.alter(addr, []uint16{uint16(v >> 16), uint16(v)})
	}
	return fmt.Errorf("ROM-Wack cannot write single bytes: %w", amiga.ErrUnsupported)
}

// Call implements amiga.Target. ROM-Wack can only jump, not come back.
func (c *Client) Call(uint32) error {
	return fmt.Errorf("ROM-Wack cannot call subroutines: %w", amiga.ErrUnsupported)
}

var (
	regField = regexp.MustCompile(`(PC|SR|USP|SSP|TRAP|XCPT|TASK):\s*([0-9A-Fa-f]+)`)
	regRow   = regexp.MustCompile(`(DR|AR):((?:\s+[0-9A-Fa-f]{8})+)`)
)

func parseRegs(text string) *amiga.Regs {
	r := &amiga.Regs{}
	found := map[string]uint32{}
	for _, m := range regField.FindAllStringSubmatch(text, -1) {
		v, err := strconv.ParseUint(m[2], 16, 32)
		if err != nil {
			return nil
		}
		found[m[1]] = uint32(v)
	}
	for _, m := range regRow.FindAllStringSubmatch(text, -1) {
		dst := r.D[:]
		if m[1] == "AR" {
			dst = r.A[:]
		}
		f := strings.Fields(m[2])
		if len(f) != len(dst) {
			return nil
		}
		for i := range dst {
			v, _ := strconv.ParseUint(f[i], 16, 32)
			dst[i] = uint32(v)
		}
		found[m[1]] = 1
	}
	for _, k := range []string{"PC", "SR", "USP", "DR", "AR"} {
		if _, ok := found[k]; !ok {
			return nil
		}
	}
	r.PC, r.SR, r.USP, r.SSP = found["PC"], uint16(found["SR"]), found["USP"], found["SSP"]
	r.Reason = reason(found["TRAP"] | found["XCPT"])
	return r
}

func reason(trap uint32) string {
	names := map[uint32]string{
		0: "called through Debug()", 2: "bus error", 3: "address error", 4: "illegal instruction",
		5: "zero divide", 6: "CHK instruction", 7: "TRAPV instruction", 8: "privilege violation",
		9: "trace", 0xA: "line 1010 emulator", 0xB: "line 1111 emulator",
	}
	if n, ok := names[trap]; ok {
		return n
	}
	if trap >= 0x20 && trap <= 0x2F {
		return fmt.Sprintf("trap instruction %d", trap-0x20)
	}
	return fmt.Sprintf("exception $%X", trap)
}

// Regs implements amiga.Debugger. The manual only promises the register frame
// on entry, so what "regs" prints is optional.
func (c *Client) Regs() (*amiga.Regs, error) {
	text, err := c.enter("regs", nil)
	if err != nil && !errors.Is(err, errNoAnswer) {
		return nil, err
	}
	if r := parseRegs(text); r != nil {
		c.regs = r
	}
	if c.regs == nil {
		return nil, errors.New("ROM-Wack shows the registers when it is entered, and amirc was not connected yet")
	}
	return c.regs, nil
}

// Resume implements amiga.Debugger.
func (c *Client) Resume() error { return c.last("resume") }

// Reset implements amiga.Target.
func (c *Client) Reset() error { return c.last("boot") }

// last sends a command after which ROM-Wack is gone.
func (c *Client) last(cmd string) error {
	_, err := c.enter(cmd, nil)
	return err
}

// KeepAlive checks that ROM-Wack still answers. It would wait forever.
func (c *Client) KeepAlive() error {
	return c.retry(func() error { _, err := c.readBlock(4, 4); return err })
}

// Close leaves the Amiga in the debugger.
func (c *Client) Close() error { return c.p.Close() }
