// Package agentbin carries the Amiga program inside the host program.
package agentbin

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"os"
	"path/filepath"
)

// Program is the amircd executable, built by amiga/build.sh.
//
//go:embed amircd
var Program []byte

// Version is the version of Program, such as "0.4".
func Version() string {
	_, v, _ := bytes.Cut(Program, []byte("$VER: amircd "))
	v, _, _ = bytes.Cut(v, []byte(" "))
	return string(v)
}

//go:embed amircd.adf.gz
var diskGz []byte

// Files returns what "save" writes, by file name.
func Files() (map[string][]byte, error) {
	disk, err := Disk()
	return map[string][]byte{"amircd": Program, "amircd.adf": disk}, err
}

// Save writes the program and the disk image to a directory of this computer,
// and returns the names of both files.
func Save(dir string) ([]string, error) {
	files, err := Files()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, n := range []string{"amircd", "amircd.adf"} {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, files[n], 0o644); err != nil {
			return names, err
		}
		names = append(names, p)
	}
	return names, nil
}

// Disk returns an 880 KB bootable floppy image that starts amircd.
func Disk() ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(diskGz))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}
