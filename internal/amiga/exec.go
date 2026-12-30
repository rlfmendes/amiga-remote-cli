package amiga

import (
	"fmt"
	"strings"
)

// Offsets into struct ExecBase, unchanged since Kickstart 1.2.
const (
	ebVersion    = 20
	ebRevision   = 22
	ebChkBase    = 38
	ebThisTask   = 276
	ebAttnFlags  = 296
	ebMemList    = 322
	ebResources  = 336
	ebDevices    = 350
	ebLibraries  = 378
	ebPorts      = 392
	ebTaskReady  = 406
	ebTaskWait   = 420
	ebVBlankFreq = 530
	ebPowerFreq  = 531
	ebSize       = 532
)

// System is a snapshot of ExecBase.
type System struct {
	ExecBase uint32      `json:"execBase"`
	Version  uint16      `json:"version"`
	Revision uint16      `json:"revision"`
	Release  string      `json:"release"`
	CPU      string      `json:"cpu"`
	VBlankHz int         `json:"vblankHz"`
	PowerHz  int         `json:"powerHz"`
	Memory   []MemRegion `json:"memory"`
	Method   string      `json:"method"`
	ThisTask uint32      `json:"-"`
	attn     uint16
}

// MemRegion is one MemHeader.
type MemRegion struct {
	Name  string `json:"name"`
	Lower uint32 `json:"lower"`
	Upper uint32 `json:"upper"`
	Free  uint32 `json:"free"`
	Chip  bool   `json:"chip"`
	Pri   int8   `json:"pri"`
}

// Node is a named element of one of exec's lists.
type Node struct {
	Addr     uint32 `json:"addr"`
	Name     string `json:"name"`
	Pri      int8   `json:"pri"`
	State    string `json:"state,omitempty"`
	Version  uint16 `json:"version,omitempty"`
	Revision uint16 `json:"revision,omitempty"`
	OpenCnt  uint16 `json:"openCount,omitempty"`
}

// ExecBase finds and validates exec's base pointer.
func ExecBase(t Target) (uint32, []byte, error) {
	p, err := t.ReadMem(4, 4)
	if err != nil {
		return 0, nil, err
	}
	base := be.Uint32(p)
	if err := plausible(base); err != nil {
		return 0, nil, fmt.Errorf("ExecBase: %w", err)
	}
	eb, err := t.ReadMem(base, ebSize)
	if err != nil {
		return 0, nil, err
	}
	if be.Uint32(eb[ebChkBase:]) != ^base {
		return 0, nil, fmt.Errorf("ExecBase at $%08X fails its check value: memory is damaged or was misread", base)
	}
	return base, eb, nil
}

// ReadSystem gathers the machine description.
func ReadSystem(t Target) (*System, error) {
	base, eb, err := ExecBase(t)
	if err != nil {
		return nil, err
	}
	s := &System{
		ExecBase: base,
		Version:  be.Uint16(eb[ebVersion:]),
		Revision: be.Uint16(eb[ebRevision:]),
		VBlankHz: int(eb[ebVBlankFreq]),
		PowerHz:  int(eb[ebPowerFreq]),
		Method:   t.Method(),
		ThisTask: be.Uint32(eb[ebThisTask:]),
		attn:     be.Uint16(eb[ebAttnFlags:]),
	}
	s.Release = Version(s.Version)
	s.CPU = CPU(s.attn)
	err = walk(t, be.Uint32(eb[ebMemList:]), 32, func(addr uint32, n []byte) error {
		name, err := cstr(t, be.Uint32(n[10:]))
		if err != nil {
			return err
		}
		s.Memory = append(s.Memory, MemRegion{
			Name: name, Pri: int8(n[9]),
			Chip:  be.Uint16(n[14:])&2 != 0,
			Lower: be.Uint32(n[20:]), Upper: be.Uint32(n[24:]), Free: be.Uint32(n[28:]),
		})
		return nil
	})
	return s, err
}

// walk visits an exec list from its first node, reading size bytes of each.
func walk(t Target, node uint32, size int, visit func(uint32, []byte) error) error {
	seen := map[uint32]bool{}
	for len(seen) < 1000 {
		if err := plausible(node); err != nil {
			return err
		}
		if seen[node] {
			return fmt.Errorf("list loops at $%08X", node)
		}
		seen[node] = true
		// The tail is only a null pointer inside the list header.
		link, err := t.ReadMem(node, 4)
		if err != nil {
			return err
		}
		next := be.Uint32(link)
		if next == 0 {
			return nil
		}
		n, err := t.ReadMem(node, size)
		if err != nil {
			return err
		}
		if err := visit(node, n); err != nil {
			return err
		}
		node = next
	}
	return fmt.Errorf("list is too long")
}

func cstr(t Target, addr uint32) (string, error) {
	if addr == 0 {
		return "", nil
	}
	var sb strings.Builder
	for sb.Len() < 96 {
		// Even address and length, because ROMWack only reads words.
		start := addr &^ 1
		b, err := t.ReadMem(start, 32)
		if err != nil {
			return "", err
		}
		b = b[addr-start:]
		for _, c := range b {
			if c == 0 {
				return sb.String(), nil
			}
			sb.WriteString(Latin1([]byte{c}))
		}
		addr += uint32(len(b))
	}
	return sb.String(), nil
}

// Latin1 decodes the Amiga's character set.
func Latin1(b []byte) string {
	r := make([]rune, len(b))
	for i, c := range b {
		r[i] = rune(c)
	}
	return string(r)
}

// ToLatin1 encodes text for the Amiga; other characters become '?'.
func ToLatin1(s string) []byte {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		if r > 255 {
			r = '?'
		}
		out = append(out, byte(r))
	}
	return out
}

// Lists that ReadList understands.
var listOffsets = map[string]int{
	"libs": ebLibraries, "devs": ebDevices, "resources": ebResources, "ports": ebPorts,
}

// ReadList returns "tasks", "libs", "devs", "resources" or "ports".
func ReadList(t Target, kind string) ([]Node, error) {
	_, eb, err := ExecBase(t)
	if err != nil {
		return nil, err
	}
	var out []Node
	if kind == "tasks" {
		if this := be.Uint32(eb[ebThisTask:]); this != 0 {
			n, err := t.ReadMem(this, 16)
			if err != nil {
				return nil, err
			}
			node, err := taskNode(t, this, n)
			if err != nil {
				return nil, err
			}
			out = append(out, node)
		}
		for _, off := range []int{ebTaskReady, ebTaskWait} {
			err := walk(t, be.Uint32(eb[off:]), 16, func(addr uint32, n []byte) error {
				node, err := taskNode(t, addr, n)
				out = append(out, node)
				return err
			})
			if err != nil {
				return out, err
			}
		}
		return out, nil
	}
	off, ok := listOffsets[kind]
	if !ok {
		return nil, fmt.Errorf("unknown list %q", kind)
	}
	err = walk(t, be.Uint32(eb[off:]), 34, func(addr uint32, n []byte) error {
		name, err := cstr(t, be.Uint32(n[10:]))
		node := Node{Addr: addr, Name: name, Pri: int8(n[9])}
		if kind == "libs" || kind == "devs" {
			node.Version, node.Revision, node.OpenCnt = be.Uint16(n[20:]), be.Uint16(n[22:]), be.Uint16(n[32:])
		}
		out = append(out, node)
		return err
	})
	return out, err
}

func taskNode(t Target, addr uint32, n []byte) (Node, error) {
	states := []string{"invalid", "added", "running", "ready", "waiting", "exception", "removed"}
	node := Node{Addr: addr, Pri: int8(n[9]), State: "?"}
	if s := int(n[15]); s < len(states) {
		node.State = states[s]
	}
	name, err := cstr(t, be.Uint32(n[10:]))
	node.Name = name
	if n[8] == 13 {
		node.State += ", process"
	}
	return node, err
}

// findLibrary returns the base of an open library.
func findLibrary(t Target, name string) (uint32, uint16, error) {
	libs, err := ReadList(t, "libs")
	if err != nil {
		return 0, 0, err
	}
	for _, l := range libs {
		if l.Name == name {
			return l.Addr, l.Version, nil
		}
	}
	return 0, 0, fmt.Errorf("%s is not open", name)
}
