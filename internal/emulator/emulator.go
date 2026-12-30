// Package emulator runs an emulated Amiga with amircd, for tests and for
// trying amirc without hardware.
package emulator

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/rlfmendes/amiga-remote-cli/internal/agentbin"
)

// Amiga is a running A1200, emulated by FS-UAE on a screen that nobody sees.
// FS-UAE brings the free AROS ROM, so it needs no Kickstart. AROS has neither
// SAD nor ROM-Wack.
type Amiga struct {
	dir           string
	screen, amiga *exec.Cmd
	log           log
	done          chan struct{}
}

// Start boots the disk image that is part of amirc. The serial port is at
// addr, a host and port for TCP, as soon as the emulator is up.
func Start(addr string) (*Amiga, error) {
	for _, tool := range []string{"fs-uae", "Xvfb"} {
		if _, err := exec.LookPath(tool); err != nil {
			return nil, fmt.Errorf("%s is missing; the dev container has all that this needs (see README.md)", tool)
		}
	}
	disk, err := agentbin.Disk()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "amirc-emulator-")
	if err != nil {
		return nil, err
	}
	a := &Amiga{dir: dir, done: make(chan struct{})}
	if err := a.start(addr, disk); err != nil {
		a.Stop()
		return nil, err
	}
	go func() {
		_ = a.amiga.Wait()
		close(a.done)
	}()
	return a, nil
}

func (a *Amiga) start(addr string, disk []byte) error {
	adf := filepath.Join(a.dir, "amircd.adf")
	if err := os.WriteFile(adf, disk, 0o644); err != nil {
		return err
	}
	// Xvfb picks a free display number and prints it.
	screen := exec.Command("Xvfb", "-displayfd", "1", "-screen", "0", "1024x768x24", "-nolisten", "tcp")
	out, err := screen.StdoutPipe()
	if err != nil {
		return err
	}
	if err := screen.Start(); err != nil {
		return err
	}
	a.screen = screen
	number, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		return fmt.Errorf("Xvfb did not start: %w", err)
	}

	// In its default, cycle-exact mode, FS-UAE 3.2.35 queues several events for
	// each byte sent at 9600 baud. When its ten places are taken, it drops one. If
	// that is the interrupt for the next byte, amircd's answer stops halfway.
	// Accuracy 0 does not use the queue for this, and still emulates a 68020.
	amiga := exec.Command("fs-uae",
		"--base-dir="+filepath.Join(a.dir, "fs-uae"), "--amiga-model=A1200", "--accuracy=0", "--kickstart-file=internal",
		"--floppy-drive-0="+adf, "--floppy-drive-volume=0", "--serial-port=tcp://"+addr)
	amiga.Env = append(os.Environ(), "DISPLAY=:"+strings.TrimSpace(number), "SDL_AUDIODRIVER=dummy")
	amiga.Stdout, amiga.Stderr = &a.log, &a.log
	if err := amiga.Start(); err != nil {
		return err
	}
	a.amiga = amiga
	return nil
}

// Done is closed when the emulator has ended.
func (a *Amiga) Done() <-chan struct{} { return a.done }

// Log returns the end of what the emulator printed.
func (a *Amiga) Log() string { return a.log.String() }

// Stop ends the emulator and deletes its files.
func (a *Amiga) Stop() {
	if a.amiga != nil {
		_ = a.amiga.Process.Kill()
		<-a.done
	}
	if a.screen != nil {
		_ = a.screen.Process.Kill()
		_ = a.screen.Wait()
	}
	_ = os.RemoveAll(a.dir)
}

// log keeps the last lines, since an emulator can run for days.
type log struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf.Write(p)
	if extra := l.buf.Len() - 2000; extra > 0 {
		l.buf.Next(extra)
	}
	return len(p), nil
}

func (l *log) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}
