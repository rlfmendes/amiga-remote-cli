// Package sim contains software Amigas for tests and for trying the program
// without hardware: open the port "sim:agent", "sim:agent-old",
// "sim:sad", "sim:sad39" or "sim:wack".
package sim

import (
	"encoding/binary"
	"fmt"
	"net"
	"strings"

	"github.com/rlfmendes/amiga-remote-cli/internal/agentbin"
	"github.com/rlfmendes/amiga-remote-cli/internal/link"
)

var be = binary.BigEndian

// Open returns a simulated machine, or nil when name is no simulator.
func Open(name string) (link.Port, error) {
	kind, ok := strings.CutPrefix(name, "sim:")
	if !ok {
		return nil, nil
	}
	host, amiga := net.Pipe()
	switch kind {
	case "sad":
		go ServeSAD(amiga, NewMachine(40), false)
	case "sad39":
		go ServeSAD(amiga, NewMachine(39), true)
	case "wack":
		go ServeWack(amiga, NewMachine(34))
	case "agent":
		go ServeAgent(amiga, NewMachine(40))
	case "agent-old":
		go serveAgent(amiga, NewMachine(40), 3)
	default:
		return nil, fmt.Errorf("unknown simulator %q (use sim:agent, sim:agent-old, sim:sad, sim:sad39 or sim:wack)", name)
	}
	return link.FromConn(host), nil
}

// Machine is 2 MB of chip memory holding a small but consistent exec.
type Machine struct {
	Mem  []byte
	next uint32
	// intuition is the address of IntuitionBase.
	intuition uint32
	// Calls records the addresses run with "call subroutine".
	Calls []uint32
	Reset bool
	// Floppy is the disk in DF0:, or nil.
	Floppy *Floppy
	// Loaded is what the ROM-Wack loader received.
	Loaded []byte
	// ROM is the Kickstart, which ends at $1000000.
	ROM []byte
}

// Floppy is a disk with a known set of damaged sectors.
type Floppy struct {
	Data      []byte
	Protected bool
	Bad       map[int]bool // cannot be read
	Weak      map[int]int  // how many writes to the track of this sector fail
}

const (
	ramSize  = 2 << 20
	execBase = 0x1000
	frame    = 0x800
)

// NewMachine builds a machine with the given Kickstart version.
func NewMachine(kick uint16) *Machine {
	m := &Machine{Mem: make([]byte, ramSize), next: 0x4000}
	m.put32(4, execBase)
	m.put16(execBase+20, kick)
	m.put16(execBase+22, 68)
	m.put32(execBase+38, ^uint32(execBase))
	m.put16(execBase+296, 0x0003)
	m.Mem[execBase+530], m.Mem[execBase+531] = 50, 50
	for _, off := range []uint32{322, 336, 350, 378, 392, 406, 420} {
		m.newList(execBase + off)
	}
	chip := m.node(execBase+322, "chip memory", 10, 0, 32)
	m.put16(chip+14, 0x0303)
	m.put32(chip+20, 0x4000)
	m.put32(chip+24, ramSize)
	m.put32(chip+28, 1500000)
	m.library(execBase+378, "exec.library", kick)
	m.library(execBase+378, "dos.library", kick)
	intuition := m.library(execBase+378, "intuition.library", kick)
	m.library(execBase+350, "timer.device", kick)
	m.library(execBase+350, "trackdisk.device", kick)
	m.node(execBase+336, "ciaa.resource", 0, 8, 34)
	m.node(execBase+392, "IDCMP", 0, 4, 34)
	m.put32(execBase+276, m.task(0, "Shell Process", 2))
	m.task(execBase+406, "input.device", 3)
	m.task(execBase+420, "trackdisk.device", 4)
	m.intuition = intuition
	m.screen(intuition)
	// ROM-Wack is entered from a process that called Debug().
	m.put32(be.Uint32(m.Mem[execBase+276:])+0x3A, 0x1E000)
	m.put32(0x1F000, 0x00FF6698)
	// The context a debugger would show.
	m.put32(frame+8, execBase)
	m.put32(frame+12, 0x1F000)
	for i := uint32(0); i < 8; i++ {
		m.put32(frame+16+4*i, 0xD0000000+i)
	}
	for i := uint32(0); i < 7; i++ {
		m.put32(frame+48+4*i, 0xA0000000+i)
	}
	m.put16(frame+80, 0x2000)
	m.put32(frame+82, 0x00F80C14)
	m.ROM = newROM(kick)
	if disk, err := agentbin.Disk(); err == nil {
		m.Floppy = &Floppy{Data: disk}
	}
	return m
}

func (m *Machine) put16(a uint32, v uint16) { be.PutUint16(m.Mem[a:], v) }
func (m *Machine) put32(a uint32, v uint32) { be.PutUint32(m.Mem[a:], v) }

func (m *Machine) alloc(n uint32) uint32 {
	a := m.next
	m.next += (n + 7) &^ 7
	return a
}

func (m *Machine) str(s string) uint32 {
	a := m.alloc(uint32(len(s)) + 1)
	copy(m.Mem[a:], s)
	return a
}

func (m *Machine) newList(l uint32) {
	m.put32(l, l+4)
	m.put32(l+8, l)
}

func (m *Machine) node(list uint32, name string, pri int8, typ byte, size uint32) uint32 {
	n := m.alloc(size)
	m.Mem[n+8], m.Mem[n+9] = typ, byte(pri)
	m.put32(n+10, m.str(name))
	if list != 0 {
		tail := list + 4
		prev := be.Uint32(m.Mem[list+8:])
		m.put32(n, tail)
		m.put32(n+4, prev)
		m.put32(prev, n)
		m.put32(list+8, n)
	}
	return n
}

func (m *Machine) library(list uint32, name string, ver uint16) uint32 {
	n := m.node(list, name, 0, 9, 256)
	m.put16(n+20, ver)
	m.put16(n+22, 10)
	m.put16(n+32, 1)
	return n
}

func (m *Machine) task(list uint32, name string, state byte) uint32 {
	n := m.node(list, name, 0, 13, 92)
	m.Mem[n+15] = state
	return n
}

// screen draws a 320x200, 2 plane screen with a title bar and a box.
func (m *Machine) screen(intuition uint32) {
	const bpr, rows = 40, 200
	scr := m.alloc(346)
	m.put32(intuition+60, scr)
	m.put16(scr+12, bpr*8)
	m.put16(scr+14, rows)
	m.put32(scr+22, m.str("Workbench Screen"))
	bm := scr + 184
	m.put32(scr+84+4, bm)
	m.put16(bm, bpr)
	m.put16(bm+2, rows)
	m.Mem[bm+5] = 2
	for p := uint32(0); p < 2; p++ {
		plane := m.alloc(bpr * rows)
		m.put32(bm+8+4*p, plane)
		for y := uint32(0); y < rows; y++ {
			for x := uint32(0); x < bpr; x++ {
				if p == 0 && y < 11 || p == 1 && y > 60 && y < 140 && x > 9 && x < 30 {
					m.Mem[plane+y*bpr+x] = 0xFF
				}
			}
		}
	}
	cm, table := m.alloc(16), m.alloc(64)
	m.put32(scr+48, cm)
	m.put16(cm+2, 32)
	m.put32(cm+4, table)
	for i, c := range []uint16{0x05A, 0xFFF, 0xF80, 0x002} {
		m.put16(table+uint32(2*i), c)
	}
}

func (m *Machine) front() uint32 { return be.Uint32(m.Mem[m.intuition+60:]) }

// read returns zeros outside memory, like an open bus.
func (m *Machine) read(a, n uint32) []byte {
	out := make([]byte, n)
	if a < ramSize {
		copy(out, m.Mem[a:])
	} else if a >= romEnd-512<<10 && a < romEnd {
		// A ROM of 256 KB shows up twice.
		copy(out, m.ROM[a%uint32(len(m.ROM)):])
	}
	return out
}

const romEnd = 0x1000000

// newROM is as good as a real one for everything but running it.
func newROM(kick uint16) []byte {
	size := uint32(512 << 10)
	if kick < 36 {
		size = 256 << 10
	}
	rom := make([]byte, size)
	copy(rom, []byte{0x11, 0x11, 0x4E, 0xF9})
	if size == 512<<10 {
		rom[1] = 0x14
	}
	be.PutUint16(rom[12:], kick)
	be.PutUint16(rom[14:], 68)
	copy(rom[0xC14:], []byte{0x4E, 0x75}) // the end of Debug()
	be.PutUint32(rom[size-20:], size)
	var sum uint32
	for i := uint32(0); i < size; i += 4 {
		v := be.Uint32(rom[i:])
		if sum += v; sum < v {
			sum++
		}
	}
	be.PutUint32(rom[size-24:], ^sum)
	return rom
}

func (m *Machine) write(a uint32, b []byte) {
	if a < ramSize {
		copy(m.Mem[a:], b)
	}
}
