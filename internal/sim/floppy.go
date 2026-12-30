package sim

import (
	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
)

type floppySim struct {
	open, write bool
	buf         uint32
}

const perTrack = 11

func (s *floppySim) handle(m *Machine, op byte, b []byte) (uint32, []byte) {
	const noDisk, protected, badReq, notOpen, verify, badSector, badUnit = 226, 214, 1001, 1003, 1008, 1125, 1132
	d := m.Floppy
	first := 0
	if len(b) >= 4 {
		first = int(be.Uint32(b))
	}
	switch op {
	case agent.OpWritePacked:
		var out []byte
		for p := b[6:]; len(p) > 1; {
			if n := int(p[0]); n < 128 {
				out = append(out, p[1:n+2]...)
				p = p[n+2:]
			} else {
				for range 257 - n {
					out = append(out, p[1])
				}
				p = p[2:]
			}
		}
		if len(out) != int(be.Uint16(b[4:])) {
			return badReq, nil
		}
		m.write(uint32(first), out)
		return 0, nil
	case agent.OpFloppyOpen:
		switch {
		case b[0] != 0:
			return badUnit, nil
		case d == nil:
			return noDisk, nil
		case b[1] == 1 && d.Protected:
			return protected, nil
		}
		if s.buf == 0 {
			s.buf = m.alloc(perTrack * agent.SectorSize)
		}
		s.open, s.write = true, b[1] == 1
		out := be.AppendUint32(nil, uint32(len(d.Data)/agent.SectorSize))
		return 0, be.AppendUint32(be.AppendUint16(out, perTrack), s.buf)
	case agent.OpFloppyClose:
		s.open = false
		return 0, nil
	}
	if !s.open || op == agent.OpFloppyWrite && !s.write {
		return notOpen, nil
	}
	if op == agent.OpFloppyRead {
		n := int(be.Uint16(b[4:]))
		for i := range n {
			if d.Bad[first+i] {
				return badSector, nil
			}
		}
		m.write(s.buf, d.Data[first*agent.SectorSize:(first+n)*agent.SectorSize])
		return 0, nil
	}
	if first%perTrack != 0 {
		return badReq, nil
	}
	if d.Weak[first] > 0 {
		d.Weak[first]--
		return verify, nil
	}
	copy(d.Data[first*agent.SectorSize:], m.read(s.buf, perTrack*agent.SectorSize))
	return 0, nil
}
