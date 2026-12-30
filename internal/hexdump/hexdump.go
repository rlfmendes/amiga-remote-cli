// Package hexdump formats memory and registers the same way everywhere.
package hexdump

import (
	"fmt"
	"strings"

	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
)

// Dump shows 16 bytes per line as hex and text.
func Dump(addr uint32, b []byte) string {
	var sb strings.Builder
	for i := 0; i < len(b); i += 16 {
		row := b[i:min(i+16, len(b))]
		fmt.Fprintf(&sb, "%08X  ", addr+uint32(i))
		for j := 0; j < 16; j++ {
			if j < len(row) {
				fmt.Fprintf(&sb, "%02X", row[j])
			} else {
				sb.WriteString("  ")
			}
			if j%2 == 1 {
				sb.WriteByte(' ')
			}
		}
		sb.WriteByte(' ')
		for _, c := range row {
			if c >= 0x20 && c < 0x7F || c >= 0xA1 && c != 0xAD {
				sb.WriteRune(rune(c))
			} else {
				sb.WriteByte('.')
			}
		}
		sb.WriteByte('\n')
	}
	return sb.String()
}

// Regs shows the processor state.
func Regs(r *amiga.Regs) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "PC %08X  SR %04X  USP %08X", r.PC, r.SR, r.USP)
	if r.SSP != 0 { // SAD does not report it
		fmt.Fprintf(&sb, "  SSP %08X", r.SSP)
	}
	fmt.Fprintf(&sb, "  VBR %08X  %s\n", r.VBR, r.Reason)
	row := func(name string, v []uint32) {
		for i := 0; i < len(v); i += 4 {
			fmt.Fprintf(&sb, "%s%d", name, i)
			for _, x := range v[i:min(i+4, len(v))] {
				fmt.Fprintf(&sb, " %08X", x)
			}
			sb.WriteByte('\n')
		}
	}
	row("D", r.D[:])
	row("A", r.A[:])
	return sb.String()
}
