package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
)

// Download copies an Amiga file to a local one, which only appears, or
// changes, once the copy is complete.
func Download(c *agent.Client, from, local string, prog agent.Progress) error {
	return create(local, func(f *os.File) error { return c.ReadFile(from, f, prog) })
}

// ReadFloppy copies the disk in a drive to a local ADF, which only appears
// once the copy is complete. See agent.Client.ReadFloppy for bad.
func ReadFloppy(ctx context.Context, c *agent.Client, drive int, local string, prog agent.FloppyProgress) (bad []int, err error) {
	err = create(local, func(f *os.File) (err error) {
		bad, err = c.ReadFloppy(ctx, drive, f, prog)
		return err
	})
	return bad, err
}

// SaveROM copies the Kickstart to a local file, which only appears once the
// copy is complete. See amiga.ROM.Copy for intact.
func (s *Session) SaveROM(ctx context.Context, local string, prog func(done, total int64)) (rom *amiga.ROM, intact bool, err error) {
	if rom, err = amiga.FindROM(s); err != nil {
		return nil, false, err
	}
	err = create(local, func(f *os.File) (err error) {
		intact, err = rom.Copy(ctx, s, f, prog)
		return err
	})
	return rom, intact, err
}

// PatchedROM warns about a ROM that is not intact.
const PatchedROM = "its checksum is wrong: it was patched, or the copy is damaged; copy it again and compare"

func create(local string, fill func(*os.File) error) error {
	f, err := os.CreateTemp(filepath.Dir(local), ".amirc-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := fill(f); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), local)
}

// LoadImage reads an ADF.
func LoadImage(local string) ([]byte, error) {
	st, err := os.Stat(local)
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%s is a directory", local)
	}
	if err := agent.CheckImageSize(st.Size()); err != nil {
		return nil, fmt.Errorf("%s: %w", local, err)
	}
	return os.ReadFile(local)
}
