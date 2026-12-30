//go:build !darwin

package link

import (
	"fmt"
	"strings"

	"go.bug.st/serial"
	"go.bug.st/serial/enumerator"
)

// List returns the serial ports of this computer.
func List() ([]Info, error) {
	details, err := enumerator.GetDetailedPortsList()
	if err != nil {
		// Some systems only offer the plain list.
		names, err2 := serial.GetPortsList()
		if err2 != nil {
			return nil, err
		}
		var out []Info
		for _, n := range names {
			out = append(out, Info{Name: n})
		}
		return out, nil
	}
	var out []Info
	for _, d := range details {
		desc := d.Product
		if d.IsUSB {
			desc = strings.TrimSpace(fmt.Sprintf("%s USB %s:%s", desc, d.VID, d.PID))
		}
		out = append(out, Info{Name: d.Name, Description: desc})
	}
	return out, nil
}
