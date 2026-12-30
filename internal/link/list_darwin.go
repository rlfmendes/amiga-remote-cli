package link

import "path/filepath"

// List returns the serial ports of this computer. Descriptions would need cgo
// on macOS, and with it a Mac to build on. The matching /dev/tty.* names are
// left out because opening them blocks until carrier is raised.
func List() ([]Info, error) {
	names, err := filepath.Glob("/dev/cu.*")
	var out []Info
	for _, n := range names {
		out = append(out, Info{Name: n})
	}
	return out, err
}
