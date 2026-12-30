// Package link provides the byte stream to the Amiga: a real serial port, a
// TCP socket (emulators and ser2net), or any net.Conn (tests).
package link

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"go.bug.st/serial"
)

// ErrTimeout is returned by Next when nothing arrived in time.
var ErrTimeout = errors.New("no answer from the Amiga")

// Port is a byte stream with timed reads.
type Port interface {
	Write(p []byte) error
	// Next waits up to timeout for one byte.
	Next(timeout time.Duration) (byte, error)
	// SetBaud changes the rate. Streams without one ignore it.
	SetBaud(baud int) error
	// Flush discards everything received so far.
	Flush() error
	Close() error
}

// Info describes a serial port of this computer.
type Info struct {
	Name, Description string
}

// Options configures Open.
type Options struct {
	Baud   int
	RTSCTS bool
}

// Open opens "COM3", "/dev/ttyUSB0" or "tcp://host:port".
func Open(name string, opt Options) (Port, error) {
	if addr, ok := strings.CutPrefix(name, "tcp://"); ok {
		c, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			return nil, err
		}
		return FromConn(c), nil
	}
	p, err := serial.Open(name, mode(opt.Baud))
	if err != nil {
		var pe *serial.PortError
		if errors.As(err, &pe) {
			switch pe.Code() {
			case serial.PortBusy:
				return nil, fmt.Errorf("%s is in use by another program", name)
			case serial.PortNotFound:
				return nil, fmt.Errorf("there is no serial port %s (try: amirc ports)", name)
			case serial.PermissionDenied:
				return nil, fmt.Errorf("no permission to open %s (on Linux, add your user to the dialout group)", name)
			}
		}
		return nil, fmt.Errorf("open %s: %w", name, err)
	}
	// Many Amiga cables loop these back to CTS/DSR/CD; keep them asserted.
	_ = p.SetDTR(true)
	_ = p.SetRTS(true)
	return &serialPort{p: p, rtscts: opt.RTSCTS}, nil
}

func mode(baud int) *serial.Mode {
	return &serial.Mode{BaudRate: baud, DataBits: 8, Parity: serial.NoParity, StopBits: serial.OneStopBit}
}

type serialPort struct {
	p      serial.Port
	buf    [4096]byte
	r, n   int
	rtscts bool
	last   time.Duration
}

func (s *serialPort) Write(b []byte) error {
	for len(b) > 0 {
		if s.rtscts {
			if err := s.waitCTS(); err != nil {
				return err
			}
		}
		n := len(b)
		if s.rtscts && n > 16 {
			n = 16
		}
		w, err := s.p.Write(b[:n])
		if err != nil {
			return err
		}
		b = b[w:]
	}
	return nil
}

func (s *serialPort) waitCTS() error {
	for end := time.Now().Add(3 * time.Second); ; {
		st, err := s.p.GetModemStatusBits()
		if err != nil {
			return err
		}
		if st.CTS {
			return nil
		}
		if time.Now().After(end) {
			return errors.New("the Amiga is not ready to receive (CTS is low; is this a 7-wire cable?)")
		}
		time.Sleep(time.Millisecond)
	}
}

func (s *serialPort) Next(timeout time.Duration) (byte, error) {
	end := time.Now().Add(timeout)
	for s.r == s.n {
		if timeout != s.last {
			if err := s.p.SetReadTimeout(timeout); err != nil {
				return 0, err
			}
			s.last = timeout
		}
		n, err := s.p.Read(s.buf[:])
		if err != nil {
			return 0, err
		}
		s.r, s.n = 0, n
		if n == 0 && !time.Now().Before(end) {
			return 0, ErrTimeout
		}
	}
	b := s.buf[s.r]
	s.r++
	return b, nil
}

func (s *serialPort) SetBaud(baud int) error {
	if err := s.p.Drain(); err != nil {
		return err
	}
	return s.p.SetMode(mode(baud))
}

func (s *serialPort) Flush() error {
	s.r, s.n = 0, 0
	return s.p.ResetInputBuffer()
}

func (s *serialPort) Close() error {
	_ = s.p.Drain()
	return s.p.Close()
}

type connPort struct {
	c    net.Conn
	buf  [4096]byte
	r, n int
}

// FromConn wraps a network connection.
func FromConn(c net.Conn) Port { return &connPort{c: c} }

func (s *connPort) Write(b []byte) error { _, err := s.c.Write(b); return err }

func (s *connPort) Next(timeout time.Duration) (byte, error) {
	if s.r == s.n {
		if err := s.c.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			return 0, err
		}
		n, err := s.c.Read(s.buf[:])
		if n == 0 {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				return 0, ErrTimeout
			}
			return 0, err
		}
		s.r, s.n = 0, n
	}
	b := s.buf[s.r]
	s.r++
	return b, nil
}

func (s *connPort) SetBaud(int) error { return nil }

func (s *connPort) Flush() error {
	for {
		s.r, s.n = 0, 0
		if _, err := s.Next(time.Millisecond); err == ErrTimeout {
			return nil
		} else if err != nil {
			return err
		}
	}
}

func (s *connPort) Close() error { return s.c.Close() }

// Logged wraps a port and reports all traffic, for troubleshooting.
func Logged(p Port, logf func(dir string, b []byte)) Port { return &logged{p, logf} }

type logged struct {
	Port
	logf func(string, []byte)
}

func (l *logged) Write(b []byte) error { l.logf(">", b); return l.Port.Write(b) }
func (l *logged) Next(t time.Duration) (byte, error) {
	b, err := l.Port.Next(t)
	if err == nil {
		l.logf("<", []byte{b})
	}
	return b, err
}
