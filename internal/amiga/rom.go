package amiga

import (
	"context"
	"fmt"
	"io"
)

// romEnd is where every Kickstart ends, whatever its size.
const romEnd = 0x1000000

// ROM is the Kickstart that the Amiga runs from. It can be a copy in RAM that
// hardware shows in the place of the ROM.
type ROM struct {
	Size              int
	Version, Revision uint16 // of the ROM, not of exec
}

func (r *ROM) String() string {
	return fmt.Sprintf("Kickstart %s (%d.%d), %d KB", Version(r.Version), r.Version, r.Revision, r.Size/1024)
}

// FindROM looks at the ROM without reading all of it.
func FindROM(t Target) (*ROM, error) {
	b, err := t.ReadMem(romEnd-20, 4) // holds the size
	if err != nil {
		return nil, err
	}
	size := be.Uint32(b)
	if size != 256<<10 && size != 512<<10 {
		return nil, fmt.Errorf("the ROM gives its size as $%X, which no Kickstart has; savemem can copy any memory", size)
	}
	if b, err = t.ReadMem(romEnd-size+12, 4); err != nil {
		return nil, err
	}
	return &ROM{Size: int(size), Version: be.Uint16(b), Revision: be.Uint16(b[2:])}, nil
}

// Copy writes the ROM to w. The checksum in the ROM tells whether the copy is
// intact; a ROM that somebody patched can fail that too.
func (r *ROM) Copy(ctx context.Context, t Target, w io.Writer, prog func(done, total int64)) (intact bool, err error) {
	const step = 4096
	var sum uint32
	for done := 0; done < r.Size; {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		b, err := t.ReadMem(uint32(romEnd-r.Size+done), step)
		if err != nil {
			return false, err
		}
		if _, err := w.Write(b); err != nil {
			return false, err
		}
		done += len(b)
		// All longwords and every carry add up to a number with all bits set.
		for ; len(b) >= 4; b = b[4:] {
			v := be.Uint32(b)
			if sum += v; sum < v {
				sum++
			}
		}
		if prog != nil {
			prog(int64(done), int64(r.Size))
		}
	}
	return sum == 0xFFFFFFFF, nil
}
