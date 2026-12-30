package wack

import (
	_ "embed"
	"errors"
	"fmt"
	"math/bits"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/link"
)

// The loader's sources are amiga/loader1.asm and amiga/loader2.asm.
var (
	//go:embed loader1.bin
	loader1 []byte
	//go:embed loader2.bin
	loader2 []byte
)

const (
	ldReady     = 0xC1
	ldSend      = 0xC2
	ldNoMemory  = 0xC3
	ldGood      = 0xC4
	ldBusy      = 0xC5
	ldNoProcess = 0xC6
	ldWriting   = 0xC7
	ldDone      = 0xC8

	pathSize    = 256
	commandSize = 384

	stackBelow = 1024 // left free for the loader's own calls
	stackSpare = 512  // never touched at the lower end

	rts         = 0x4E75
	ntProcess   = 13
	thisTask    = 0x114
	taskSPLower = 0x3A
)

// Port is the byte stream, for talking to what follows ROM-Wack.
func (c *Client) Port() link.Port { return c.p }

// FileError is an AmigaDOS error from writing the file.
type FileError struct {
	Path string
	Code uint32
}

func (e *FileError) Error() string {
	why := map[uint32]string{
		103: "not enough memory", 202: "the file is in use", 203: "there is a directory with that name",
		204: "directory not found", 205: "directory not found", 210: "invalid name", 213: "the disk is not validated",
		214: "the disk is write-protected", 218: "that disk is not in a drive", 221: "the disk is full",
		223: "the file is protected from writing", 225: "not an AmigaDOS disk", 226: "no disk in the drive",
	}[e.Code]
	if why == "" {
		why = "AmigaDOS error"
	}
	return fmt.Sprintf("cannot write %s: %s (%d). AmigaOS is running again", e.Path, why, e.Code)
}

// Install resumes AmigaOS, writes data to a file there, and then runs command
// if there is one. ROM-Wack itself is far too slow for that, so it only stores
// a small loader. ROM-Wack is gone afterwards, unless err wraps ErrStillHere.
func (c *Client) Install(path string, data []byte, command string, progress func(done, total int)) error {
	if path == "" || len(path) >= pathSize || len(command) >= commandSize {
		return stillHere(errors.New("the name is empty or too long"))
	}
	usp, back, at, err := c.findRoom()
	if err != nil {
		return stillHere(err)
	}
	stub := append([]byte{}, loader1...)
	be.PutUint32(stub[len(stub)-4:], back)
	if err := c.WriteMem(at, stub); err != nil {
		return stillHere(err)
	}
	if err := c.WriteMem(usp, be.AppendUint32(nil, at)); err != nil {
		// Half a return address would crash the program on resume.
		if uerr := c.WriteMem(usp, be.AppendUint32(nil, back)); uerr != nil {
			return stillHere(fmt.Errorf("%w; the stopped program's return address may be damaged, so reboot instead of resuming", err))
		}
		return stillHere(err)
	}
	if err := c.send("resume"); err != nil {
		return err
	}
	return upload(c.p, payload(path, data, command), path, progress)
}

// ErrStillHere tells that Install failed before it left ROM-Wack.
var ErrStillHere = errors.New("nothing was sent; the Amiga is still in ROM-Wack")

func stillHere(err error) error { return fmt.Errorf("%w (%w)", err, ErrStillHere) }

// findRoom checks that the machine stopped where the loader can take over, and
// returns the user stack pointer, the return address there and a free place.
func (c *Client) findRoom() (usp, back, at uint32, err error) {
	fail := func(e error) (uint32, uint32, uint32, error) { return 0, 0, 0, e }
	r, err := c.Regs()
	if err != nil {
		return fail(err)
	}
	const supervisor = 0x2000
	code, err := c.Peek(r.PC, 2)
	if err != nil {
		return fail(err)
	}
	if r.Reason != reason(0) || r.SR&supervisor != 0 || code != rts {
		return fail(errors.New("this only works when a program called Debug(), not after a crash"))
	}
	exec, err := c.Peek(4, 4)
	if err != nil {
		return fail(err)
	}
	task, err := c.Peek(exec+thisTask, 4)
	if err != nil {
		return fail(err)
	}
	b, err := c.ReadMem(task, taskSPLower+4)
	if err != nil {
		return fail(err)
	}
	if b[8] != ntProcess {
		return fail(errors.New("the program that was stopped is not a process, so it cannot use AmigaDOS"))
	}
	size := uint32(len(loader1))
	low := be.Uint32(b[taskSPLower:])
	usp = r.USP
	if usp < low || usp-low < size+stackBelow+stackSpare {
		return fail(errors.New("the program that was stopped has too little stack left"))
	}
	if back, err = c.Peek(usp, 4); err != nil {
		return fail(err)
	}
	return usp, back, (usp - stackBelow - size) &^ 3, nil
}

// payload is the second stage followed by its arguments.
func payload(path string, data []byte, command string) []byte {
	b := append([]byte{}, loader2...)
	b = be.AppendUint32(b, uint32(len(data)))
	b = append(append(b, path...), make([]byte, pathSize-len(path))...)
	b = append(append(b, command...), make([]byte, commandSize-len(command))...)
	return append(b, data...)
}

func checksum(b []byte) uint32 {
	var sum uint32
	for _, x := range b {
		sum = bits.RotateLeft32(sum, 1) + uint32(x)
	}
	return sum
}

func upload(p link.Port, block []byte, path string, progress func(done, total int)) error {
	const answer = 5 * time.Second
	k, err := expect(p, answer, ldReady, ldBusy)
	if err != nil {
		return fmt.Errorf("the loader did not start: %w", err)
	}
	if k == ldBusy {
		return errors.New("the stopped program has multitasking switched off; AmigaOS is running again")
	}
	if err := p.Write(be.AppendUint32(nil, uint32(len(block)))); err != nil {
		return err
	}
	if k, err = expect(p, answer, ldSend, ldNoMemory); err != nil {
		return err
	}
	if k == ldNoMemory {
		return errors.New("the Amiga has not enough free memory; AmigaOS is running again")
	}
	for try := 0; k == ldSend; try++ {
		if try == 3 {
			return errors.New("the transfer keeps getting damaged; AmigaOS continues in a few seconds")
		}
		start := time.Now()
		for off := 0; off < len(block); off += 256 {
			if err := p.Write(block[off:min(off+256, len(block))]); err != nil {
				return err
			}
			// The port buffers, so follow the line's pace: ten bits a byte.
			due := time.Duration(off) * 10 * time.Second / Baud
			time.Sleep(due - time.Since(start))
			if progress != nil {
				progress(off, len(block))
			}
		}
		if err := p.Write(be.AppendUint32(nil, checksum(block))); err != nil {
			return err
		}
		if k, err = expect(p, answer, ldGood, ldSend); err != nil {
			return err
		}
	}
	if progress != nil {
		progress(len(block), len(block))
	}
	if k, err = expect(p, answer, ldWriting, ldNoProcess); err != nil {
		return err
	}
	if k == ldNoProcess {
		return errors.New("AmigaDOS could not start the loader's process; AmigaOS is running again")
	}
	// Floppies are slow.
	if _, err = expect(p, time.Minute, ldDone); err != nil {
		return fmt.Errorf("the Amiga did not finish writing %s: %w", path, err)
	}
	var code uint32
	for i := 0; i < 4; i++ {
		b, err := p.Next(answer)
		if err != nil {
			return err
		}
		code = code<<8 | uint32(b)
	}
	if code != 0 {
		return &FileError{path, code}
	}
	return nil
}

// expect waits for one of the wanted bytes and skips others, such as the last
// text from ROM-Wack.
func expect(p link.Port, wait time.Duration, want ...byte) (byte, error) {
	for end := time.Now().Add(wait); time.Now().Before(end); {
		b, err := p.Next(time.Until(end))
		if err != nil {
			return 0, err
		}
		for _, w := range want {
			if b == w {
				return b, nil
			}
		}
	}
	return 0, link.ErrTimeout
}
