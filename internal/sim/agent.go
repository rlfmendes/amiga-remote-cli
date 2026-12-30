package sim

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/agentbin"
	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/link"
)

type file struct {
	name string
	dir  bool
	data []byte
	prot uint32
}

type agentSim struct {
	m      *Machine
	files  map[string]*file // by lower-case path without a trailing slash
	open   *file
	list   []*file
	result uint32
	// minor is its version, 0.minor. From 4 on it reports its path. next is the
	// version that takes over when this one quits, or -1.
	minor, next int
	path        string
	shown       []byte // the host's copy of the screen, for OpView
	at          int    // where the next update starts
	disk        *diskSim
	floppy      floppySim
}

const agentPath = "SYS:Utilities/amircd"

// current is the minor version of the amircd that this program carries.
func current() (minor int) {
	fmt.Sscanf(agentbin.Version(), "0.%d", &minor)
	return minor
}

// ServeAgent answers like amircd, with an in-memory disk.
func ServeAgent(c net.Conn, m *Machine) { serveAgent(c, m, current()) }

func serveAgent(c net.Conn, m *Machine, minor int) {
	defer c.Close()
	s := &agentSim{m: m, files: map[string]*file{}, minor: minor, next: -1, path: agentPath, disk: newDiskSim()}
	for _, d := range []string{"SYS:", "RAM:", "SYS:S", "SYS:C", "SYS:Prefs", "SYS:Utilities"} {
		s.put(d, nil).dir = true
	}
	s.put("SYS:S/Startup-Sequence", []byte("; simulated Amiga\nLoadWB\nEndCLI >NIL:\n"))
	s.put("SYS:ReadMe", []byte("This disk only exists in the simulator.\n"))
	s.put(agentPath, []byte("old"))
	p := link.FromConn(c)
	var last []byte
	var lastOp, lastSeq byte
	for {
		op, seq, body, err := agent.ReadFrame(p, 5*time.Millisecond, time.Second)
		if err == link.ErrTimeout && s.disk.idle && s.disk.volume != "" {
			select {
			case s.disk.current = <-s.disk.requests:
				s.disk.idle = false
				if p.Write(attention) != nil {
					return
				}
			default:
			}
		}
		if err != nil {
			if err == link.ErrTimeout || err.Error() == "damaged reply" {
				continue
			}
			return
		}
		if last == nil || op == agent.OpHello || op != lastOp || seq != lastSeq {
			status, out := s.handle(op, body)
			last = agent.Frame(op|0x80, seq, append(be.AppendUint32(nil, status), out...))
			lastOp, lastSeq = op, seq
		}
		if p.Write(last) != nil {
			return
		}
		if op == agent.OpQuit && s.next >= 0 {
			s.minor, s.next = s.next, -1
			continue
		}
		if op == agent.OpQuit || op == agent.OpReboot {
			return
		}
	}
}

func key(p string) string { return strings.ToLower(strings.TrimSuffix(p, "/")) }

func (s *agentSim) put(p string, data []byte) *file {
	name := path.Base(strings.Replace(p, ":", "/", 1))
	if strings.HasSuffix(p, ":") {
		name = strings.TrimSuffix(p, ":")
	}
	f := &file{name: name, data: data}
	s.files[key(p)] = f
	return f
}

func parent(k string) string {
	if i := strings.LastIndexByte(k, '/'); i >= 0 {
		return k[:i]
	}
	return k[:strings.IndexByte(k, ':')+1]
}

func (s *agentSim) children(k string) []*file {
	var out []*file
	for c, f := range s.files {
		if c != k && parent(c) == k {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func entry(f *file) []byte {
	kind := uint32(0xFFFFFFFD)
	if f.dir {
		kind = 2
	}
	var b []byte
	for _, v := range []uint32{kind, uint32(len(f.data)), f.prot, 5479, 725, 0} {
		b = be.AppendUint32(b, v)
	}
	b = append(append(b, byte(len(f.name))), f.name...)
	return append(b, 0)
}

const notFound, exists, wrongType, notEmpty, badReq = 205, 203, 212, 216, 1001

func (s *agentSim) handle(op byte, b []byte) (uint32, []byte) {
	text := func(skip int) string { return amiga.Latin1(b[skip:]) }
	switch op {
	case agent.OpDiskMount, agent.OpDiskUnmount, agent.OpDiskNext:
		if s.minor < 6 {
			return 1005, nil
		}
		return s.handleDisk(op, b)
	case agent.OpHello:
		s.shown = nil
		out := []byte{1, 0, byte(s.minor), 50, 4, 0, 0, 40, 0, 68, 0, 3}
		for _, v := range []uint32{execBase, 1500000, 0, 9600} {
			out = be.AppendUint32(out, v)
		}
		if s.minor >= 4 {
			out = append(out, s.path...)
		}
		return 0, out
	case agent.OpPing:
		return 0, b
	case agent.OpSetBaud, agent.OpQuit, agent.OpReboot, agent.OpDebug:
		return 0, nil
	case agent.OpInput:
		for ; len(b) >= 10; b = b[10:] {
			if b[0] == 4 { // the pointer moves
				copy(s.m.Mem[s.m.front()+16:], []byte{b[8], b[9], b[6], b[7]})
			}
		}
		return 0, nil
	case agent.OpView:
		if s.minor < 6 {
			return 1005, nil
		}
		return s.view(b)
	case agent.OpReadMem:
		return 0, s.m.read(be.Uint32(b), uint32(be.Uint16(b[4:])))
	case agent.OpReadPacked:
		// Literal runs only; that is valid, if not small.
		n := min(uint32(be.Uint16(b[4:])), 960)
		data := s.m.read(be.Uint32(b), n)
		out := be.AppendUint16(nil, uint16(n))
		for len(data) > 0 {
			k := min(len(data), 128)
			out = append(append(out, byte(k-1)), data[:k]...)
			data = data[k:]
		}
		return 0, out
	case agent.OpWriteMem:
		s.m.write(be.Uint32(b), b[6:])
		return 0, nil
	case agent.OpAlloc:
		return 0, be.AppendUint32(nil, s.m.alloc(be.Uint32(b)))
	case agent.OpFree:
		return 0, nil
	case agent.OpCall:
		s.m.Calls = append(s.m.Calls, be.Uint32(b))
		return 0, make([]byte, 4)
	case agent.OpOpen:
		name := text(1)
		if b[0] == 1 {
			if d := s.files[parent(key(name))]; d == nil || !d.dir {
				return notFound, nil
			}
			s.open = s.put(name, nil)
			return 0, nil
		}
		f := s.files[key(name)]
		if f == nil {
			return notFound, nil
		}
		if f.dir {
			return wrongType, nil
		}
		s.open = f
		return 0, nil
	case agent.OpRead:
		off := min(int(be.Uint32(b)), len(s.open.data))
		return 0, s.open.data[off:min(off+int(be.Uint16(b[4:])), len(s.open.data))]
	case agent.OpWrite:
		s.open.data = append(s.open.data[:be.Uint32(b)], b[4:]...)
		return 0, nil
	case agent.OpClose:
		s.open = nil
		return 0, nil
	case agent.OpStat:
		if f := s.files[key(text(0))]; f != nil {
			return 0, entry(f)
		}
		return notFound, nil
	case agent.OpDirOpen:
		f := s.files[key(text(0))]
		if f == nil {
			return notFound, nil
		}
		if !f.dir {
			return wrongType, nil
		}
		s.list = s.children(key(text(0)))
		return 0, nil
	case agent.OpDirNext:
		var out []byte
		for len(s.list) > 0 && len(out) < 800 {
			out = append(out, entry(s.list[0])...)
			s.list = s.list[1:]
		}
		return 0, out
	case agent.OpDelete:
		k := key(text(0))
		if s.files[k] == nil {
			return notFound, nil
		}
		if len(s.children(k)) > 0 {
			return notEmpty, nil
		}
		delete(s.files, k)
		return 0, nil
	case agent.OpRename:
		from, to, _ := strings.Cut(text(0), "\x00")
		f := s.files[key(from)]
		if f == nil {
			return notFound, nil
		}
		if s.files[key(to)] != nil {
			return exists, nil
		}
		delete(s.files, key(from))
		n := s.put(to, f.data)
		n.dir, n.prot = f.dir, f.prot
		return 0, nil
	case agent.OpMkdir:
		if s.files[key(text(0))] != nil {
			return exists, nil
		}
		s.put(text(0), nil).dir = true
		return 0, nil
	case agent.OpProtect:
		f := s.files[key(text(4))]
		if f == nil {
			return notFound, nil
		}
		f.prot = be.Uint32(b)
		return 0, nil
	case agent.OpVolumes:
		out := []byte("\x00\x01\x03DF0\x02\x01\x03SYS\x02\x01\x03RAM")
		if v := amiga.ToLatin1(s.disk.volume); len(v) > 0 {
			out = append(append(out, 2, 1, byte(len(v))), v...)
		}
		return 0, out
	case agent.OpDiskInfo:
		var out []byte
		for _, v := range []uint32{1758, 400, 512, 82} {
			out = be.AppendUint32(out, v)
		}
		return 0, out
	case agent.OpFloppyOpen, agent.OpFloppyRead, agent.OpFloppyWrite, agent.OpFloppyClose, agent.OpWritePacked:
		if s.minor >= 6 {
			return s.floppy.handle(s.m, op, b)
		}
	case agent.OpExec:
		dir, cmd, _ := strings.Cut(text(4), "\x00")
		s.run(dir, strings.TrimSuffix(cmd, "\x00"))
		return 0, nil
	case agent.OpPoll:
		if s.disk.running != nil {
			select {
			case s.result = <-s.disk.running:
				s.disk.running = nil
			default:
				return 0, be.AppendUint32([]byte{1}, 0)
			}
		}
		return 0, be.AppendUint32([]byte{2}, s.result)
	case agent.OpBreak:
		return 0, nil
	}
	return 1005, nil
}

func (s *agentSim) run(dir, cmd string) {
	var out strings.Builder
	word, rest, _ := strings.Cut(cmd, " ")
	s.result = 0
	program := func(name string) bool {
		f := s.files[key(strings.Trim(name, `"`))]
		return f != nil && bytes.Equal(f.data, agentbin.Program)
	}
	switch strings.ToLower(word) {
	case "run":
		if f := strings.Fields(rest); len(f) == 5 && f[4] == "REPLACE" && program(f[2]) {
			s.next, s.path = current(), strings.Trim(f[2], `"`)
		} else {
			s.result = 20
		}
	case "echo":
		fmt.Fprintln(&out, strings.Trim(rest, `"`))
	case "version":
		fmt.Fprintln(&out, "Kickstart 40.68, Workbench 40.42")
	case "type":
		if name := agent.Join(dir, rest); s.disk.owns(name) {
			f, done := s.put(agent.OutputFile, nil), make(chan uint32, 1)
			s.disk.running = done
			go func() {
				data, code := s.disk.typeFile(name)
				f.data = data
				if code != 0 {
					f.data = fmt.Appendf(nil, "TYPE can't open %s\n", rest)
					code = 20
				}
				done <- code
			}()
			return
		} else if f := s.files[key(name)]; f != nil {
			io.WriteString(&out, amiga.Latin1(f.data))
		} else {
			s.result = 20
			fmt.Fprintf(&out, "TYPE can't open %s\n", rest)
		}
	default:
		if rest == "?" && program(word) {
			fmt.Fprintln(&out, "Usage: amircd")
			break
		}
		s.result = 10
		fmt.Fprintf(&out, "%s: Unknown command\n", word)
	}
	s.put(agent.OutputFile, amiga.ToLatin1(out.String()))
}
