package sim

import (
	"strings"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
)

// diskSim is the Amiga's side of a disk that the host provides. A command that
// uses it runs in the background, as on an Amiga.
type diskSim struct {
	volume   string // empty while there is none
	requests chan []byte
	answers  chan []byte
	current  []byte // the request that the host has
	idle     bool   // the host believes there is nothing to do
	id       uint16
	running  chan uint32 // gives the return code of the command
}

func newDiskSim() *diskSim {
	return &diskSim{requests: make(chan []byte), answers: make(chan []byte)}
}

// attention is the message that announces a request.
var attention = agent.Frame(agent.OpAttention, 0, nil)

func (s *agentSim) handleDisk(op byte, b []byte) (uint32, []byte) {
	d := s.disk
	switch op {
	case agent.OpDiskMount:
		if s.files[key(amiga.Latin1(b)+":")] != nil {
			return exists, nil
		}
		d.volume, d.idle = amiga.Latin1(b), true
		return 0, nil
	case agent.OpDiskUnmount:
		d.volume = ""
		if d.current != nil {
			d.current = nil
			d.answers <- nil
		}
		return 0, nil
	}
	if d.volume == "" {
		return 218, nil
	}
	if len(b) > 0 && d.current != nil && be.Uint16(b) == be.Uint16(d.current) {
		d.current = nil
		d.answers <- append([]byte{}, b[2:]...)
	}
	if d.current == nil {
		select {
		case d.current = <-d.requests:
		case <-time.After(30 * time.Millisecond):
		}
	}
	d.idle = d.current == nil
	return 0, d.current
}

// ask has the host do something, from the command's goroutine.
func (d *diskSim) ask(op uint16, a, b, c uint32, rest []byte) (code, value uint32, data []byte) {
	d.id++
	r := be.AppendUint16(be.AppendUint16(nil, d.id), op)
	for _, v := range []uint32{a, b, c} {
		r = be.AppendUint32(r, v)
	}
	d.requests <- append(r, rest...)
	ans := <-d.answers
	if ans == nil {
		return 218, 0, nil
	}
	return be.Uint32(ans), be.Uint32(ans[4:]), ans[8:]
}

func (d *diskSim) owns(name string) bool {
	vol, _, ok := strings.Cut(name, ":")
	return ok && d.volume != "" && strings.EqualFold(vol, d.volume)
}

// typeFile reads a whole file from the host.
func (d *diskSim) typeFile(name string) ([]byte, uint32) {
	const open, read, closeFile, old = 8, 10, 9, 1005
	n := amiga.ToLatin1(name)
	code, file, _ := d.ask(open, 0, old, 0, append([]byte{byte(len(n))}, n...))
	if code != 0 {
		return nil, code
	}
	var out []byte
	for {
		code, _, data := d.ask(read, file, uint32(len(out)), 1024, nil)
		if code != 0 {
			return out, code
		}
		if len(data) == 0 {
			d.ask(closeFile, file, 0, 0, nil)
			return out, 0
		}
		out = append(out, data...)
	}
}
