package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
)

// SectorSize is the size of a sector on every Amiga floppy.
const SectorSize = 512

// ImageSize is the size of an ADF of a standard, double density floppy. High
// density floppies hold twice as much.
const ImageSize = 1760 * SectorSize

// FloppyProgress is called with the bytes copied so far and those of the disk.
type FloppyProgress func(done, total int64)

// Floppy describes the disk in a drive.
type Floppy struct {
	Drive      int
	Sectors    int
	PerTrack   int
	Name       string // of the volume; empty without an AmigaDOS file system
	Unreadable bool   // unformatted, or in a format of its own

	c   *Client
	buf uint32 // on the Amiga, one track
}

// Size is that of an image of the disk in bytes.
func (f *Floppy) Size() int { return f.Sectors * SectorSize }

// String says what is in the drive, for people.
func (f *Floppy) String() string {
	switch {
	case f.Unreadable:
		return "an unformatted disk, or one that is not in the Amiga's format"
	case f.Name == "":
		return "a disk without an AmigaDOS file system"
	}
	return fmt.Sprintf("the disk %q", f.Name)
}

// ParseDrive understands DF0: to DF3:, in any case and without the colon.
func ParseDrive(s string) (int, error) {
	d := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ":")
	if len(d) == 3 && d[:2] == "df" && d[2] >= '0' && d[2] <= '3' {
		return int(d[2] - '0'), nil
	}
	return 0, fmt.Errorf("%q is not a floppy drive (use DF0: to DF3:)", s)
}

// CheckImageSize refuses files that cannot be an ADF.
func CheckImageSize(n int64) error {
	if n == ImageSize || n == 2*ImageSize {
		return nil
	}
	return fmt.Errorf("this is not an ADF: it has %d bytes, and an ADF has %d, or %d for a high density disk (unpack compressed images first)", n, ImageSize, 2*ImageSize)
}

// openFloppy keeps AmigaOS away from the drive until close.
func (c *Client) openFloppy(drive int, write bool) (*Floppy, error) {
	mode := byte(0)
	if write {
		mode = 1
	}
	b, err := c.Do(OpFloppyOpen, []byte{byte(drive), mode})
	if errors.Is(err, Status(1005)) {
		return nil, fmt.Errorf("floppies need amircd 0.6 or later, and the Amiga runs %s; to update it: amirc agent update", c.Hello.Version)
	} else if err != nil {
		return nil, fmt.Errorf("DF%d: %w", drive, err)
	}
	if len(b) < 10 {
		return nil, errDamaged
	}
	f := &Floppy{Drive: drive, Sectors: int(be.Uint32(b)), PerTrack: int(be.Uint16(b[4:])), c: c, buf: be.Uint32(b[6:])}
	if f.Sectors == 0 || f.PerTrack == 0 || f.Sectors%f.PerTrack != 0 {
		_ = f.close()
		return nil, errors.New("amircd reports a floppy of an impossible size")
	}
	return f, nil
}

func (f *Floppy) close() error { _, err := f.c.Do(OpFloppyClose, nil); return err }

func (f *Floppy) read(first, count int) ([]byte, error) {
	if _, err := f.c.Do(OpFloppyRead, be.AppendUint16(args32(uint32(first)), uint16(count))); err != nil {
		return nil, err
	}
	return f.c.ReadMem(f.buf, count*SectorSize)
}

// onDisk tells errors of the magnetic surface from those that affect it all,
// like a disk that was taken out.
func onDisk(err error) bool {
	var s Status
	return errors.As(err, &s) && (s >= 1120 && s <= 1127 || s == 1008)
}

// Floppy looks at the disk in a drive.
func (c *Client) Floppy(drive int) (*Floppy, error) {
	f, err := c.openFloppy(drive, false)
	if err != nil {
		return nil, err
	}
	err = f.identify()
	if cerr := f.close(); err == nil {
		err = cerr
	}
	return f, err
}

func (f *Floppy) identify() error {
	boot, err := f.read(0, 1)
	if onDisk(err) {
		f.Unreadable = true
		return nil
	} else if err != nil {
		return err
	}
	if string(boot[:3]) != "DOS" {
		return nil
	}
	root, err := f.read(f.Sectors/2, 1)
	if onDisk(err) {
		return nil
	} else if err != nil {
		return err
	}
	if n := int(root[432]); be.Uint32(root) == 2 && be.Uint32(root[508:]) == 1 && n <= 30 {
		f.Name = amiga.Latin1(root[433 : 433+n])
	}
	return nil
}

// ReadFloppy copies a whole disk to w. Sectors that cannot be read become
// zeros and are listed in bad.
func (c *Client) ReadFloppy(ctx context.Context, drive int, w io.Writer, prog FloppyProgress) (bad []int, err error) {
	f, err := c.openFloppy(drive, false)
	if err != nil {
		return nil, err
	}
	defer func() {
		if cerr := f.close(); err == nil {
			err = cerr
		}
	}()
	for at := 0; at < f.Sectors; at += f.PerTrack {
		if ctx.Err() != nil {
			return bad, ErrInterrupted
		}
		track, err := f.read(at, f.PerTrack)
		if onDisk(err) {
			// Save the good sectors of the track one by one.
			track = make([]byte, f.PerTrack*SectorSize)
			for i := range f.PerTrack {
				if ctx.Err() != nil {
					return bad, ErrInterrupted
				}
				b, err := f.read(at+i, 1)
				if onDisk(err) {
					bad = append(bad, at+i)
				} else if err != nil {
					return bad, err
				}
				copy(track[i*SectorSize:], b)
			}
			if at == f.PerTrack && len(bad) == 2*f.PerTrack {
				return bad, errors.New("nothing on this disk can be read: it is unformatted, or in a format that an ADF cannot hold")
			}
		} else if err != nil {
			return bad, err
		}
		if _, err := w.Write(track); err != nil {
			return bad, err
		}
		if prog != nil {
			prog(int64((at+f.PerTrack)*SectorSize), int64(f.Size()))
		}
	}
	return bad, nil
}

// BadSectors explains the list that ReadFloppy returns.
func BadSectors(bad []int) string {
	var s []string
	for _, b := range bad[:min(len(bad), 20)] {
		s = append(s, fmt.Sprint(b))
	}
	if len(bad) > 20 {
		s = append(s, "...")
	}
	return fmt.Sprintf("%d damaged sectors could not be read and are zeros in the image: %s", len(bad), strings.Join(s, ", "))
}

// WriteFloppy replaces all of a disk, formatted or not. amircd reads every
// track back and compares it.
func (c *Client) WriteFloppy(ctx context.Context, drive int, image []byte, prog FloppyProgress) (err error) {
	if err := CheckImageSize(int64(len(image))); err != nil {
		return err
	}
	f, err := c.openFloppy(drive, true)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.close(); err == nil {
			err = cerr
		}
	}()
	if len(image) != f.Size() {
		return fmt.Errorf("the image has %d KB, but the disk in DF%d: holds %d KB", len(image)/1024, drive, f.Size()/1024)
	}
	size := f.PerTrack * SectorSize
	for at := 0; at < len(image); at += size {
		if ctx.Err() != nil {
			if at == 0 {
				return ErrInterrupted
			}
			return fmt.Errorf("%w; the floppy is only partly written", ErrInterrupted)
		}
		if err := c.writePacked(f.buf, image[at:at+size]); err != nil {
			return err
		}
		for try := 1; ; try++ {
			_, err := c.Do(OpFloppyWrite, args32(uint32(at/SectorSize)))
			if err == nil {
				break
			}
			if !onDisk(err) || try == 3 {
				return fmt.Errorf("cylinder %d, side %d: %w", at/size/2, at/size%2, err)
			}
		}
		if prog != nil {
			prog(int64(at+size), int64(len(image)))
		}
	}
	return nil
}

// writePacked is WriteMem for memory that is not hardware.
func (c *Client) writePacked(addr uint32, data []byte) error {
	for len(data) > 0 {
		packed, n := pack(data, c.Hello.MaxData)
		if _, err := c.Do(OpWritePacked, append(be.AppendUint16(args32(addr), uint16(n)), packed...)); err != nil {
			return err
		}
		addr += uint32(n)
		data = data[n:]
	}
	return nil
}

// pack compresses the first n bytes of data, as many as fit in limit.
func pack(data []byte, limit int) (out []byte, n int) {
	data = data[:min(len(data), 0xFFFE)]
	run := func(i int) int {
		k := 1
		for i+k < len(data) && k < 128 && data[i+k] == data[i] {
			k++
		}
		return k
	}
	for n < len(data) {
		if k := run(n); k >= 3 {
			if len(out)+2 > limit {
				break
			}
			out = append(out, byte(257-k), data[n])
			n += k
			continue
		}
		k := 1
		for n+k < len(data) && k < 128 && run(n+k) < 3 {
			k++
		}
		if k = min(k, limit-len(out)-1); k <= 0 {
			break
		}
		out = append(append(out, byte(k-1)), data[n:n+k]...)
		n += k
	}
	return out, n
}
