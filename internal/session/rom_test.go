package session

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/sim"
)

func TestSaveROM(t *testing.T) {
	for port, kick := range map[string]uint16{"sim:agent": 40, "sim:sad": 40} {
		s := open(t, port)
		file := filepath.Join(t.TempDir(), "kick.rom")
		var last, total int64
		rom, intact, err := s.SaveROM(context.Background(), file, func(done, all int64) { last, total = done, all })
		if err != nil {
			t.Fatal(port, err)
		}
		if !intact || rom.Version != kick || rom.Revision != 68 {
			t.Errorf("%s: %s, intact: %v", port, rom, intact)
		}
		want := sim.NewMachine(kick).ROM
		if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: the copy differs %v", port, err)
		}
		if last != int64(len(want)) || last != total {
			t.Errorf("%s: progress ended at %d of %d", port, last, total)
		}
	}
}

func TestSaveROMInterrupted(t *testing.T) {
	s := open(t, "sim:agent")
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	_, _, err := s.SaveROM(ctx, filepath.Join(dir, "kick.rom"), func(int64, int64) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Error("a part of the ROM was left behind")
	}
}

// ROM-Wack is too slow to copy all of it here, also when simulated.
func TestFindROMWack(t *testing.T) {
	rom, err := amiga.FindROM(open(t, "sim:wack"))
	if err != nil {
		t.Fatal(err)
	}
	if rom.Size != 256<<10 || rom.String() != "Kickstart 1.3 (34.68), 256 KB" {
		t.Error(rom)
	}
}
