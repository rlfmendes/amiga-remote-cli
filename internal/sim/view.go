package sim

import "bytes"

// view answers OpView like amiga/view.c, with a simpler encoder.
func (s *agentSim) view(b []byte) (uint32, []byte) {
	if b[0]&3 != 0 {
		s.shown = nil
	}
	if b[0]&2 != 0 {
		return 0, nil
	}
	mem := s.m.Mem
	scr := s.m.front()
	bm := scr + 184
	width, height, depth := int(be.Uint16(mem[scr+12:])), int(be.Uint16(mem[scr+14:])), int(mem[bm+5])
	row := (width + 15) / 16 * 2
	line := row * depth
	out := []byte{0, 0, mem[scr+18], mem[scr+19], mem[scr+16], mem[scr+17]}
	fresh := len(s.shown) != line*height
	if fresh {
		s.shown, s.at = make([]byte, line*height), 0
	}
	out = append(be.AppendUint32(out, uint32(s.at)), 0, 0, 0, 0)
	if fresh {
		out[0] = 3
		out = append(append(out, mem[scr+12:scr+16]...), mem[scr+76], mem[scr+77], byte(depth), 4)
		out = append(out, "Test"...)
		table := be.Uint32(mem[be.Uint32(mem[scr+48:])+4:])
		out = be.AppendUint16(out, uint16(1<<depth))
		for i := uint32(0); i < 1<<depth; i++ {
			c := be.Uint16(mem[table+2*i:])
			out = append(out, byte(c>>8&15)*17, byte(c>>4&15)*17, byte(c&15)*17)
		}
	}
	size := int(be.Uint16(b[2:]))
	skipped := 0
	for ; s.at < len(s.shown) && len(out)+row+8 < size; s.at += row {
		plane := be.Uint32(mem[int(bm)+8+4*(s.at/row%depth):])
		now := mem[int(plane)+s.at/line*int(be.Uint16(mem[bm:])):][:row]
		old := s.shown[s.at:][:row]
		if bytes.Equal(now, old) {
			skipped += row
			continue
		}
		if skipped > 0 {
			out = be.AppendUint16(append(out, 0x7F), uint16(skipped))
			skipped = 0
		}
		copy(old, now)
		switch {
		case s.at >= line && bytes.Equal(now, s.shown[s.at-line:][:row]):
			out = be.AppendUint16(append(out, 0xBF), uint16(row))
		default:
			for len(now) > 0 {
				n := min(len(now), 64)
				if same := bytes.Count(now[:n], now[:1]) == n; same {
					out = append(out, 0xC0|byte(n-1), now[0])
				} else {
					out = append(append(out, byte(n-1)), now[:n]...)
				}
				now = now[n:]
			}
		}
	}
	be.PutUint32(out[10:], uint32(s.at))
	if s.at == len(s.shown) {
		s.at = 0
	}
	return 0, out
}
