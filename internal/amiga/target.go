// Package amiga holds what is common to every way of reaching the machine, and
// the knowledge of exec's data structures that works through plain memory reads.
package amiga

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// ErrUnsupported marks an operation the active method cannot perform.
var ErrUnsupported = errors.New("not available with this connection method")

// Target is an Amiga whose memory can be reached, through any method.
type Target interface {
	// Method names the connection: "sad", "wack" or "agent".
	Method() string
	ReadMem(addr uint32, n int) ([]byte, error)
	WriteMem(addr uint32, data []byte) error
	// Peek and Poke use exactly one bus access of width 1, 2 or 4 bytes where
	// the method allows it, which matters for hardware registers.
	Peek(addr uint32, width int) (uint32, error)
	Poke(addr uint32, width int, v uint32) error
	Call(addr uint32) error
	Reset() error
	// KeepAlive must be called at least every few seconds on an idle link.
	KeepAlive() error
	Close() error
}

// Regs is the CPU state the debugger interrupted.
type Regs struct {
	D            [8]uint32
	A            [7]uint32
	USP, SSP, PC uint32
	SR           uint16
	VBR          uint32
	Reason       string
}

// Debugger is a Target that has stopped the machine.
type Debugger interface {
	Target
	Regs() (*Regs, error)
	// Resume leaves the debugger and lets AmigaOS continue.
	Resume() error
}

// Entry is a file or directory.
type Entry struct {
	Name     string    `json:"name"`
	Dir      bool      `json:"dir"`
	Size     uint32    `json:"size"`
	Prot     uint32    `json:"prot"`
	Modified time.Time `json:"modified"`
	Comment  string    `json:"comment"`
}

// ProtString renders protection bits the way the Amiga's List command does.
func (e Entry) ProtString() string {
	const names = "hsparwed"
	out := []byte(names)
	for i := range out {
		set := e.Prot&(1<<(7-i)) != 0
		if i >= 4 { // rwed are stored inverted
			set = !set
		}
		if !set {
			out[i] = '-'
		}
	}
	return string(out)
}

// Version splits exec's version numbers into a familiar release name.
func Version(kick uint16) string {
	names := map[uint16]string{
		33: "1.2", 34: "1.3", 36: "2.0", 37: "2.04/2.05", 39: "3.0", 40: "3.1",
		44: "3.5", 45: "3.9", 46: "3.1.4", 47: "3.2",
	}
	if n, ok := names[kick]; ok {
		return n
	}
	switch {
	case kick >= 50:
		return "4.x or AROS"
	case kick > 47:
		return "newer than 3.2"
	}
	return "unknown"
}

// CPU names the processor recorded in ExecBase.AttnFlags.
func CPU(attn uint16) string {
	name := "68000"
	switch {
	case attn&0x80 != 0:
		name = "68060"
	case attn&0x08 != 0:
		name = "68040"
	case attn&0x04 != 0:
		name = "68030"
	case attn&0x02 != 0:
		name = "68020"
	case attn&0x01 != 0:
		name = "68010"
	}
	switch {
	case attn&0x40 != 0 && attn&0x08 != 0:
		name += " with FPU"
	case attn&0x20 != 0:
		name += " + 68882"
	case attn&0x10 != 0:
		name += " + 68881"
	}
	return name
}

var be = binary.BigEndian

func plausible(addr uint32) error {
	if addr == 0 || addr&1 != 0 {
		return fmt.Errorf("invalid pointer $%08X", addr)
	}
	return nil
}
