package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/link"
)

// OutputFile is where amircd collects the output of commands.
const OutputFile = "RAM:amircd.out"

// Hello is what amircd reports about itself and the machine.
type Hello struct {
	Protocol             byte
	Version              string
	MaxData              int
	Kick, KickRev, Attn  uint16
	ExecBase, Chip, Fast uint32
	BaseBaud             int
	VBlankHz             int
	Path                 string // amircd's own file; empty before version 0.4 or when unknown
}

// Client is a connection to amircd.
type Client struct {
	p     link.Port
	seq   byte
	Hello Hello
	baud  int
	// Timeout is the wait before a request is repeated. Repeats are harmless while
	// the Amiga is busy with a slow disk, so this can be short; Timeout times Tries
	// is the longest operation tolerated.
	Timeout time.Duration
	Tries   int
	// watching is set while amircd keeps a copy of the screen for OpView.
	watching bool
	disk     *diskState // what Mount shows, or nil
}

var _ amiga.Target = (*Client)(nil)

// Attach connects to amircd at the port's current rate.
func Attach(p link.Port, baud int) (*Client, error) {
	c := &Client{p: p, baud: baud, Timeout: 700 * time.Millisecond, Tries: 4}
	_ = p.Flush()
	b, err := c.Do(OpHello, nil)
	if err != nil {
		return nil, err
	}
	if len(b) < 28 {
		return nil, errors.New("amircd sent a short greeting")
	}
	c.Hello = Hello{
		Protocol: b[0], Version: fmt.Sprintf("%d.%d", b[1], b[2]), VBlankHz: int(b[3]),
		MaxData: int(be.Uint16(b[4:])), Kick: be.Uint16(b[6:]), KickRev: be.Uint16(b[8:]),
		Attn: be.Uint16(b[10:]), ExecBase: be.Uint32(b[12:]), Chip: be.Uint32(b[16:]),
		Fast: be.Uint32(b[20:]), BaseBaud: int(be.Uint32(b[24:])),
		Path: amiga.Latin1(b[28:]),
	}
	if c.Hello.Protocol != 1 {
		return nil, fmt.Errorf("amircd on the Amiga speaks protocol %d, this program speaks 1; update both to the same release", c.Hello.Protocol)
	}
	c.Timeout, c.Tries = 2*time.Second, 12
	return c, nil
}

// do sends one request without a turn for the disk. The reply has at most size
// bytes. The first repeat follows after wait, and each later one after twice the
// time, up to Timeout.
func (c *Client) do(op byte, payload []byte, size int, wait time.Duration) ([]byte, error) {
	c.seq++
	msg := Frame(op, c.seq, payload)
	// Time on the wire for the request and the longest reply.
	wire := time.Duration(len(msg)+size+8) * 10 * time.Second / time.Duration(c.baud)
	var last error
	for try := 0; try < c.Tries; try++ {
		if err := c.p.Write(msg); err != nil {
			return nil, err
		}
		wait = min(wait, c.Timeout)
		end := time.Now().Add(wait + wire)
		wait *= 2
		for {
			rop, rseq, body, err := ReadFrame(c.p, time.Until(end), 500*time.Millisecond)
			if err != nil {
				if err != link.ErrTimeout && err != errDamaged {
					return nil, err
				}
				last = err
				if err == errDamaged {
					// Let the rest of the damaged message pass.
					_ = c.p.Flush()
				}
				break
			}
			if rop == OpAttention && c.disk != nil {
				c.disk.waiting = true
			}
			if rop != op|0x80 || rseq != c.seq || len(body) < 4 {
				continue // a late answer to an earlier try
			}
			if st := be.Uint32(body); st != 0 {
				return nil, Status(st)
			}
			return body[4:], nil
		}
	}
	return nil, last
}

func args32(vs ...uint32) []byte {
	var b []byte
	for _, v := range vs {
		b = be.AppendUint32(b, v)
	}
	return b
}

func str(s string) ([]byte, error) {
	b := amiga.ToLatin1(s)
	if bytes.IndexByte(b, 0) >= 0 || len(b) > 500 {
		return nil, fmt.Errorf("invalid name %q", s)
	}
	return b, nil
}

func (c *Client) doStr(op byte, prefix []byte, s string) ([]byte, error) {
	b, err := str(s)
	if err != nil {
		return nil, err
	}
	return c.Do(op, append(append([]byte{}, prefix...), b...))
}

// Method implements amiga.Target.
func (c *Client) Method() string { return "agent" }

// KeepAlive implements amiga.Target.
func (c *Client) KeepAlive() error { _, err := c.Do(OpPing, nil); return err }

// SetBaud moves both sides to another rate and checks that it is reliable. If
// not, both return to the base rate: amircd does so by itself when it hears
// nothing valid at a new rate for three seconds.
func (c *Client) SetBaud(baud int) error {
	if baud == c.baud {
		return nil
	}
	if err := c.switchBaud(baud); err != nil {
		return err
	}
	if baud == c.Hello.BaseBaud { // known to work
		return c.KeepAlive()
	}
	timeout, tries := c.Timeout, c.Tries
	defer func() { c.Timeout, c.Tries = timeout, tries }()
	c.Timeout, c.Tries = 300*time.Millisecond, 1
	probe := make([]byte, 256)
	for i := range probe {
		probe[i] = byte(i * 91)
	}
	good := true
	for i := 0; i < 4 && good; i++ {
		echo, err := c.Do(OpPing, probe)
		good = err == nil && bytes.Equal(echo, probe)
	}
	if good {
		return nil
	}
	// The link may still be good enough to ask.
	c.Tries = 2
	base := c.Hello.BaseBaud
	if c.switchBaud(base) != nil {
		if err := c.p.SetBaud(base); err != nil {
			return err
		}
		c.baud = base
		time.Sleep(4 * time.Second)
		_ = c.p.Flush()
	}
	c.Tries = tries
	if err := c.KeepAlive(); err != nil {
		return fmt.Errorf("lost contact while trying %d baud: %w", baud, err)
	}
	return fmt.Errorf("%d baud is not reliable on this link", baud)
}

func (c *Client) switchBaud(baud int) error {
	if _, err := c.do(OpSetBaud, args32(uint32(baud)), 4, c.Timeout); err != nil {
		return err
	}
	if err := c.p.SetBaud(baud); err != nil {
		return err
	}
	c.baud = baud
	time.Sleep(150 * time.Millisecond)
	return c.p.Flush()
}

// Port is the byte stream, for talking to what follows this amircd.
func (c *Client) Port() link.Port { return c.p }

// Speedup picks the fastest reliable rate, up to limit.
func (c *Client) Speedup(limit int) {
	for _, r := range []int{115200, 57600, 38400, 19200} {
		if r <= limit && r > c.baud && c.SetBaud(r) == nil {
			return
		}
	}
}

// Baud returns the rate in use.
func (c *Client) Baud() int { return c.baud }

// Close returns the link to the rate the next connection expects.
func (c *Client) Close() error {
	c.Tries, c.Timeout = 2, time.Second
	if c.watching {
		_ = c.StopView()
	}
	if c.disk != nil {
		_ = c.Unmount()
	}
	if c.baud != c.Hello.BaseBaud {
		_ = c.switchBaud(c.Hello.BaseBaud)
	}
	return c.p.Close()
}

// ReadMem implements amiga.Target.
func (c *Client) ReadMem(addr uint32, n int) ([]byte, error) {
	out := make([]byte, 0, n)
	for len(out) < n {
		k := min(n-len(out), 0xFFFE)
		b, err := c.Do(OpReadPacked, be.AppendUint16(args32(addr+uint32(len(out))), uint16(k)))
		if err != nil {
			return out, err
		}
		if len(b) < 2 {
			return out, errDamaged
		}
		covered := int(be.Uint16(b))
		data, err := unpack(b[2:])
		if err != nil || len(data) != covered || covered == 0 || covered > k {
			return out, errors.New("amircd sent an inconsistent memory block")
		}
		out = append(out, data...)
	}
	return out, nil
}

func unpack(b []byte) ([]byte, error) {
	var out []byte
	for i := 0; i < len(b); {
		n := int(b[i])
		i++
		if n < 128 {
			if i+n+1 > len(b) {
				return nil, errDamaged
			}
			out = append(out, b[i:i+n+1]...)
			i += n + 1
		} else {
			if i >= len(b) {
				return nil, errDamaged
			}
			out = append(out, bytes.Repeat(b[i:i+1], 257-n)...)
			i++
		}
	}
	return out, nil
}

// WriteMem implements amiga.Target.
func (c *Client) WriteMem(addr uint32, data []byte) error {
	for len(data) > 0 {
		k := min(len(data), c.Hello.MaxData)
		if _, err := c.Do(OpWriteMem, append(append(args32(addr), 1, 0), data[:k]...)); err != nil {
			return err
		}
		addr += uint32(k)
		data = data[k:]
	}
	return nil
}

// Peek implements amiga.Target.
func (c *Client) Peek(addr uint32, width int) (uint32, error) {
	b, err := c.Do(OpReadMem, append(args32(addr), 0, byte(width), byte(width)))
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
	if width != 1 && width != 2 && width != 4 {
		return errors.New("width must be 1, 2 or 4")
	}
	data := args32(v)[4-width:]
	_, err := c.Do(OpWriteMem, append(append(args32(addr), byte(width), 0), data...))
	return err
}

// Alloc obtains memory from AmigaOS.
func (c *Client) Alloc(size, flags uint32) (uint32, error) {
	b, err := c.Do(OpAlloc, args32(size, flags))
	if err != nil || len(b) < 4 {
		return 0, err
	}
	return be.Uint32(b), nil
}

// Call implements amiga.Target.
func (c *Client) Call(addr uint32) error { _, err := c.Do(OpCall, args32(addr)); return err }

// Reset implements amiga.Target.
func (c *Client) Reset() error {
	if err := c.Unmount(); err != nil {
		return err
	}
	_, err := c.Do(OpReboot, args32(0xFFFFFFFF))
	return err
}

// EnterDebugger makes amircd release the port and call exec's Debug().
func (c *Client) EnterDebugger() error {
	if err := c.Unmount(); err != nil {
		return err
	}
	_, err := c.Do(OpDebug, nil)
	return err
}

// Quit ends amircd.
func (c *Client) Quit() error {
	if err := c.Unmount(); err != nil {
		return err
	}
	_, err := c.Do(OpQuit, nil)
	if err == Status(202) {
		return errors.New("amircd cannot end, because a program on the Amiga still uses the disk; close it, or leave the disk in its Shell, and try again")
	}
	return err
}

// Progress is called with the bytes moved so far.
type Progress func(done int64)

// ReadFile copies a file from the Amiga.
func (c *Client) ReadFile(name string, w io.Writer, prog Progress) error {
	if _, err := c.doStr(OpOpen, []byte{0}, name); err != nil {
		return err
	}
	var off uint32
	for {
		b, err := c.Do(OpRead, be.AppendUint16(args32(off), uint16(c.Hello.MaxData)))
		if err == nil && len(b) > 0 {
			_, err = w.Write(b)
		}
		if err != nil {
			_, _ = c.Do(OpClose, nil)
			return err
		}
		if len(b) == 0 {
			_, err := c.Do(OpClose, nil)
			return err
		}
		off += uint32(len(b))
		if prog != nil {
			prog(int64(off))
		}
	}
}

// WriteFile creates or replaces a file on the Amiga. A failed transfer leaves
// no partial file behind.
func (c *Client) WriteFile(name string, r io.Reader, prog Progress) error {
	if _, err := c.doStr(OpOpen, []byte{1}, name); err != nil {
		return err
	}
	var off uint32
	buf := make([]byte, c.Hello.MaxData)
	for {
		n, rerr := io.ReadFull(r, buf)
		if n > 0 {
			if _, err := c.Do(OpWrite, append(args32(off), buf[:n]...)); err != nil {
				rerr = err
			}
			off += uint32(n)
			if prog != nil {
				prog(int64(off))
			}
		}
		if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
			_, err := c.Do(OpClose, nil)
			return err
		}
		if rerr != nil {
			_, _ = c.Do(OpClose, nil)
			_ = c.Delete(name)
			return rerr
		}
	}
}

func parseEntry(b []byte) (e amiga.Entry, rest []byte, err error) {
	if len(b) < 26 {
		return e, nil, errDamaged
	}
	e.Dir = int32(be.Uint32(b)) > 0
	e.Size, e.Prot = be.Uint32(b[4:]), be.Uint32(b[8:])
	days, mins, ticks := be.Uint32(b[12:]), be.Uint32(b[16:]), be.Uint32(b[20:])
	// The Amiga keeps local time without a zone.
	e.Modified = time.Date(1978, 1, 1, 0, 0, 0, 0, time.Local).AddDate(0, 0, int(days)).
		Add(time.Duration(mins)*time.Minute + time.Duration(ticks)*20*time.Millisecond)
	b = b[24:]
	for _, dst := range []*string{&e.Name, &e.Comment} {
		if len(b) == 0 || len(b) < 1+int(b[0]) {
			return e, nil, errDamaged
		}
		n := int(b[0])
		*dst = amiga.Latin1(b[1 : 1+n])
		b = b[1+n:]
	}
	return e, b, nil
}

// List returns the contents of a directory.
func (c *Client) List(dir string) ([]amiga.Entry, error) {
	if _, err := c.doStr(OpDirOpen, nil, dir); err != nil {
		return nil, err
	}
	var out []amiga.Entry
	for {
		b, err := c.Do(OpDirNext, nil)
		if err != nil {
			return out, err
		}
		if len(b) == 0 {
			return out, nil
		}
		for len(b) > 0 {
			var e amiga.Entry
			if e, b, err = parseEntry(b); err != nil {
				return out, err
			}
			out = append(out, e)
		}
	}
}

// Stat describes one file or directory.
func (c *Client) Stat(name string) (amiga.Entry, error) {
	b, err := c.doStr(OpStat, nil, name)
	if err != nil {
		return amiga.Entry{}, err
	}
	e, _, err := parseEntry(b)
	return e, err
}

// Delete removes a file or an empty directory.
func (c *Client) Delete(name string) error { _, err := c.doStr(OpDelete, nil, name); return err }

// Mkdir creates a directory.
func (c *Client) Mkdir(name string) error { _, err := c.doStr(OpMkdir, nil, name); return err }

// Protect sets the raw protection bits.
func (c *Client) Protect(name string, bits uint32) error {
	_, err := c.doStr(OpProtect, args32(bits), name)
	return err
}

// Rename moves a file within its volume.
func (c *Client) Rename(from, to string) error {
	a, err := str(from)
	if err != nil {
		return err
	}
	_, err = c.doStr(OpRename, append(a, 0), to)
	return err
}

// Volume is an entry of AmigaDOS's device list.
type Volume struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Mounted bool   `json:"mounted"`
}

// Volumes lists devices, volumes and assigns.
func (c *Client) Volumes() ([]Volume, error) {
	b, err := c.Do(OpVolumes, nil)
	if err != nil {
		return nil, err
	}
	kinds := []string{"device", "assign", "volume", "late assign", "non-binding assign"}
	var out []Volume
	for len(b) >= 3 && len(b) >= 3+int(b[2]) {
		v := Volume{Name: amiga.Latin1(b[3:3+int(b[2])]) + ":", Mounted: b[1] != 0, Kind: "other"}
		if int(b[0]) < len(kinds) {
			v.Kind = kinds[b[0]]
		}
		out = append(out, v)
		b = b[3+int(b[2]):]
	}
	return out, nil
}

// DiskInfo returns the size and use of a volume in bytes.
func (c *Client) DiskInfo(name string) (total, used uint64, err error) {
	b, err := c.doStr(OpDiskInfo, nil, name)
	if err != nil || len(b) < 16 {
		return 0, 0, err
	}
	bs := uint64(be.Uint32(b[8:]))
	return uint64(be.Uint32(b)) * bs, uint64(be.Uint32(b[4:])) * bs, nil
}

// ErrInterrupted reports that a command ended after Ctrl-C.
var ErrInterrupted = errors.New("interrupted")

// Run executes an AmigaDOS command in dir and copies its output to w once it
// has finished. Cancelling ctx sends the command a Ctrl-C.
func (c *Client) Run(ctx context.Context, dir, command string, stack uint32, w io.Writer) (int, error) {
	d, err := str(dir)
	if err != nil {
		return 0, err
	}
	cmd, err := str(command)
	if err != nil {
		return 0, err
	}
	req := append(append(args32(stack), d...), 0)
	if _, err := c.Do(OpExec, append(append(req, cmd...), 0)); err != nil {
		return 0, err
	}
	breaks := 0
	wait := 50 * time.Millisecond
	for {
		b, err := c.Do(OpPoll, nil)
		if err != nil {
			return 0, err
		}
		if len(b) < 5 {
			return 0, errDamaged
		}
		if b[0] != 1 {
			rc := int(int32(be.Uint32(b[1:])))
			err := c.ReadFile(OutputFile, w, nil)
			_ = c.Delete(OutputFile)
			if err == nil && breaks > 0 {
				err = ErrInterrupted
			}
			return rc, err
		}
		if ctx.Err() != nil {
			// Not every program checks for Ctrl-C at once, so repeat it.
			if breaks++; breaks > 20 {
				return 0, errors.New("the command ignores Ctrl-C and is still running on the Amiga")
			}
			if _, err := c.Do(OpBreak, nil); err != nil && !errors.Is(err, Status(1002)) {
				return 0, err
			}
			wait = 250 * time.Millisecond
		}
		c.pause(wait)
		wait = min(wait*2, 500*time.Millisecond)
	}
}

// InputEvent is one event for the Amiga's input.device.
type InputEvent struct {
	Class, SubClass byte
	Code, Qualifier uint16
	X, Y            int16
}

// InputBatch is how many events Input sends at once. A slow Amiga may take a
// tenth of a second for each, when programs react to them.
const InputBatch = 8

// Input injects keyboard and mouse events.
func (c *Client) Input(evs ...InputEvent) error {
	for len(evs) > 0 {
		k := min(len(evs), InputBatch)
		var b []byte
		for _, e := range evs[:k] {
			b = append(b, e.Class, e.SubClass)
			b = be.AppendUint16(b, e.Code)
			b = be.AppendUint16(b, e.Qualifier)
			b = be.AppendUint16(b, uint16(e.X))
			b = be.AppendUint16(b, uint16(e.Y))
		}
		if _, err := c.doTurn(OpInput, b, 4, quick+time.Duration(k)*50*time.Millisecond); err != nil {
			return err
		}
		evs = evs[k:]
	}
	return nil
}

// Join resolves a path the way AmigaDOS does: "x:y" is absolute, ":y" starts
// at the volume's root, and each leading "/" goes up one directory.
func Join(dir, name string) string {
	if name == "" {
		return dir
	}
	vol, rest, ok := strings.Cut(dir, ":")
	if !ok {
		vol, rest = dir, ""
	}
	if i := strings.IndexByte(name, ':'); i > 0 {
		return name
	} else if i == 0 {
		return vol + name
	}
	for strings.HasPrefix(name, "/") {
		name = name[1:]
		if rest = path.Dir(rest); rest == "." || rest == "/" {
			rest = ""
		}
	}
	if rest != "" && name != "" {
		rest += "/"
	}
	return vol + ":" + rest + strings.TrimSuffix(name, "/")
}
