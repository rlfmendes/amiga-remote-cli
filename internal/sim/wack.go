package sim

import (
	"fmt"
	"io"
	"math/bits"
	"net"
	"strconv"
	"strings"
)

// ServeWack behaves like the ROM-Wack chapter of the ROM Kernel Reference
// Manual describes. Being without an input buffer is not simulated.
func ServeWack(c net.Conn, m *Machine) {
	defer c.Close()
	var line string
	var addr uint32
	frameSize := uint32(16)
	altering := false
	say := func(f string, a ...any) { fmt.Fprintf(c, f, a...) }
	show := func() {
		for off := uint32(0); off < frameSize; off += 16 {
			n := min(16, frameSize-off)
			row := m.read(addr+off, n)
			say("%06X", (addr+off)&0xFFFFFF)
			for i := uint32(0); i+1 < n; i += 2 {
				say(" %04X", be.Uint16(row[i:]))
			}
			say(" ")
			for _, b := range row {
				if b > 0x20 && b < 0x7F {
					say(" %c", b)
				} else {
					say(" .")
				}
			}
			say("\r\n")
		}
	}
	ask := func() {
		if frameSize == 0 {
			say("%06X xxxx = ", addr&0xFFFFFF)
		} else {
			say("%06X %04X = ", addr&0xFFFFFF, be.Uint16(m.read(addr, 2)))
		}
	}
	regs := func() {
		say("PC: %06X SR: %04X USP: %06X SSP: 07FFE8 TRAP: 0000 TASK: 0008B8\r\nDR:", 0xF80C14, 0x0000, 0x1F000)
		for i := uint32(0); i < 8; i++ {
			say(" %08X", be.Uint32(m.Mem[frame+16+4*i:]))
		}
		say("\r\nAR:")
		for i := uint32(0); i < 7; i++ {
			say(" %08X", be.Uint32(m.Mem[frame+48+4*i:]))
		}
		say("\r\nSF: 0000 00F0 0AB4\r\n\r\n")
	}
	// The register frame of the entry went unseen: nobody was connected.
	buf := make([]byte, 64)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return
		}
		for _, k := range buf[:n] {
			switch {
			case k == 0x18:
				line = ""
				say("\r\n")
			case k == 0x08 && line != "":
				line = line[:len(line)-1]
				say("\b \b")
			case k == '\r':
				say("\r\n")
				cmd := strings.ToLower(line)
				line = ""
				v, numErr := strconv.ParseUint(strings.TrimPrefix(cmd, ":"), 16, 32)
				switch {
				case altering && cmd == "":
					altering = false
				case altering && numErr == nil:
					m.write(addr, be.AppendUint16(nil, uint16(v)))
					addr += 2
					ask()
				case cmd == "":
					show()
				case numErr == nil && cmd[0] == ':':
					frameSize = uint32(v+1) &^ 1
					show()
				case numErr == nil:
					addr = uint32(v)
					show()
				case cmd == "alter":
					altering = true
					ask()
				case cmd == "regs":
					regs()
				case cmd == "boot", cmd == "ig":
					m.Reset = true
					return
				case cmd == "resume":
					// A changed return address leads to amirc's loader.
					if be.Uint32(m.Mem[0x1F000:]) != 0x00FF6698 && m.load(c) {
						ServeAgent(c, m)
					}
					return
				default:
					say("unknown symbol\r\n")
				}
			case k > 0x20 && k < 0x7F:
				line += string(rune(k))
				say("%c", k)
			}
		}
	}
}

// load plays the part of the loader that amirc starts from ROM-Wack. It
// damages the first transfer.
func (m *Machine) load(c net.Conn) bool {
	long := func() uint32 {
		b := make([]byte, 4)
		_, _ = io.ReadFull(c, b)
		return be.Uint32(b)
	}
	say := func(b ...byte) { _, _ = c.Write(b) }
	say(0xC1)
	n := long()
	if n > ramSize {
		say(0xC3)
		return false
	}
	block := make([]byte, n)
	for try := 0; ; try++ {
		say(0xC2)
		if _, err := io.ReadFull(c, block); err != nil {
			return false
		}
		var sum uint32
		for _, b := range block {
			sum = bits.RotateLeft32(sum, 1) + uint32(b)
		}
		if long() == sum && try > 0 {
			break
		}
	}
	m.Loaded = block
	say(0xC4, 0xC7, 0xC8, 0, 0, 0, 0)
	return true
}
