package sim

import (
	"net"
	"time"
)

// ServeSAD behaves like the SAD autodoc describes, including the shifted
// command numbers of V39.
func ServeSAD(c net.Conn, m *Machine, v39 bool) {
	defer c.Close()
	in := make(chan byte, 4096)
	go func() {
		defer close(in)
		buf := make([]byte, 512)
		for {
			n, err := c.Read(buf)
			for _, b := range buf[:n] {
				in <- b
			}
			if err != nil {
				return
			}
		}
	}()
	get := func(d time.Duration) (byte, bool, bool) { // byte, ok, open
		select {
		case b, open := <-in:
			return b, open, open
		case <-time.After(d):
			return 0, false, true
		}
	}
	prompts := 0
	for {
		if _, err := c.Write([]byte{'S', 'A', 'D', 0x3F}); err != nil {
			return
		}
		if prompts++; prompts > 10 {
			return
		}
	commands:
		for {
			b, ok, open := get(2 * time.Second)
			if !open {
				return
			}
			if !ok {
				break
			}
			if b != 0xAF {
				continue
			}
			prompts = 0
			args := func(n int) ([]byte, bool) {
				out := make([]byte, n)
				for i := range out {
					b, ok, _ := get(2 * time.Second)
					if !ok {
						return nil, false
					}
					out[i] = b
				}
				return out, true
			}
			w, ok := args(1)
			if !ok {
				break
			}
			cmd := w[0]
			if v39 && cmd > 0 {
				cmd++
			}
			sizes := map[byte]int{1: 5, 2: 6, 3: 8, 4: 4, 5: 4, 6: 4, 7: 4, 8: 4, 0x0A: 8, 0x0B: 4, 0x0E: 8, 0x0F: 8, 0x10: 4}
			a, ok := args(sizes[cmd])
			if !ok || cmd > 0x10 {
				break commands
			}
			c.Write([]byte{0, cmd})
			var out []byte
			var addr uint32
			if len(a) >= 4 {
				addr = be.Uint32(a)
			}
			switch cmd {
			case 1, 2, 3:
				m.write(addr, a[4:])
			case 4:
				out = m.read(addr, 1)
			case 5:
				out = m.read(addr, 2)
				if v39 {
					out = []byte{0xDE, 0xAD}
				}
			case 6:
				out = m.read(addr, 4)
			case 7:
				m.Calls = append(m.Calls, addr)
			case 8:
				return
			case 9:
				out = be.AppendUint32(nil, frame)
			case 0x0A:
				out = be.AppendUint32(nil, m.alloc(be.Uint32(a)))
			case 0x0E:
				data, ok := args(int(be.Uint32(a[4:])))
				if !ok {
					break commands
				}
				m.write(addr, data)
			case 0x0F:
				out = m.read(addr, be.Uint32(a[4:]))
			case 0x10:
				m.Reset = addr == 0xFFFFFFFF
				return
			}
			c.Write(append([]byte{0x1F, cmd}, out...))
		}
	}
}
