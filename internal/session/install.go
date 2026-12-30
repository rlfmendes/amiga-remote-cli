package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/agentbin"
	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/link"
	"github.com/rlfmendes/amiga-remote-cli/internal/wack"
)

// AgentPath is where InstallAgent puts amircd unless told otherwise. Workbench
// shows its icon there, and Shells find it because the drawer is on their path.
const AgentPath = "SYS:Utilities/amircd"

// ErrNotInstalled tells that nothing was changed on the Amiga and that the
// session goes on.
var ErrNotInstalled = errors.New("nothing was changed on the Amiga")

func withAgent(c *agent.Client, fast int) *Session {
	c.Speedup(fast)
	return &Session{Target: c, Agent: c, Label: "amircd " + c.Hello.Version, fast: fast}
}

// Outdated returns the version of the amircd on the Amiga and the one that this
// program carries, if that is newer.
func (s *Session) Outdated() (there, here string, outdated bool) {
	if s.Agent == nil {
		return "", "", false
	}
	there, here = s.Agent.Hello.Version, agentbin.Version()
	return there, here, older(there, here)
}

func older(a, b string) bool {
	var a1, a2, b1, b2 int
	if n, _ := fmt.Sscanf(a, "%d.%d", &a1, &a2); n != 2 {
		return false
	}
	if n, _ := fmt.Sscanf(b, "%d.%d", &b1, &b2); n != 2 {
		return false
	}
	return a1 < b1 || a1 == b1 && a2 < b2
}

// UpdateAgent replaces the running amircd where it is installed. See InstallAgent.
func (s *Session) UpdateAgent(progress func(done, total int)) (*Session, error) {
	if _, err := s.NeedAgent(); err != nil {
		return nil, fmt.Errorf("%w (%w)", err, ErrNotInstalled)
	}
	path, err := s.runningPath()
	if err != nil {
		return nil, fmt.Errorf("%w (%w)", err, ErrNotInstalled)
	}
	return s.InstallAgent(path, progress)
}

// runningPath finds the file of the running amircd.
func (s *Session) runningPath() (string, error) {
	if p := s.Agent.Hello.Path; p != "" {
		return p, nil
	}
	// Versions before 0.4 do not tell. Started by amirc, their CLI knows the full
	// name. The task that runs while amircd reads memory is amircd itself.
	if name, err := commandName(s); err == nil && strings.Contains(name, ":") {
		if _, err := s.Agent.Stat(name); err == nil {
			return name, nil
		}
	}
	var found []string
	for _, p := range []string{AgentPath, "C:amircd", "RAM:amircd"} {
		if e, err := s.Agent.Stat(p); err == nil && !e.Dir {
			found = append(found, p)
		}
	}
	if len(found) == 1 {
		return found[0], nil
	}
	return "", errors.New("this old amircd does not tell where its file is; name it: amirc agent install PATH")
}

func commandName(t amiga.Target) (string, error) {
	const (
		thisTask    = 0x114
		prCLI       = 0xAC
		commandName = 0x10
		ntProcess   = 13
	)
	exec, err := t.Peek(4, 4)
	if err != nil {
		return "", err
	}
	task, err := t.Peek(exec+thisTask, 4)
	if err != nil {
		return "", err
	}
	kind, err := t.Peek(task+8, 1)
	if err != nil {
		return "", err
	}
	if kind != ntProcess {
		return "", errors.New("not a process")
	}
	cli, err := t.Peek(task+prCLI, 4)
	if err != nil {
		return "", err
	}
	if cli == 0 {
		return "", errors.New("started from Workbench")
	}
	name, err := t.Peek(cli<<2+commandName, 4)
	if err != nil {
		return "", err
	}
	if name == 0 {
		return "", errors.New("no command name")
	}
	n, err := t.Peek(name<<2, 1)
	if err != nil {
		return "", err
	}
	b, err := t.ReadMem(name<<2+1, int(n))
	return amiga.Latin1(b), err
}

// InstallAgent copies amircd to the Amiga and starts it, through ROM-Wack or in
// place of a running amircd, and returns the session with the new one, which
// takes over the port. This session is over then, unless err wraps
// ErrNotInstalled.
func (s *Session) InstallAgent(path string, progress func(done, total int)) (*Session, error) {
	was, shared := s.Shared()
	next, err := s.installAgent(path, progress)
	if shared && err == nil {
		moveShare(was, next)
	}
	return next, err
}

func (s *Session) installAgent(path string, progress func(done, total int)) (*Session, error) {
	if path == "" {
		path = AgentPath
	}
	if strings.HasSuffix(path, ":") || strings.HasSuffix(path, "/") {
		path += "amircd"
	} else if s.Agent != nil {
		if e, err := s.Agent.Stat(path); err == nil && e.Dir {
			path += "/amircd"
		}
	}
	if strings.ContainsAny(path, "\"*\n") {
		return nil, fmt.Errorf("the name must not contain quotes or stars (%w)", ErrNotInstalled)
	}
	if progress == nil {
		progress = func(int, int) {}
	}
	// REPLACE makes it wait for a copy that is still running.
	command := func(baud int) string {
		return fmt.Sprintf("Run <NIL: >NIL: \"%s\" %d REPLACE", path, baud)
	}
	var p link.Port
	baud := wack.Baud
	if w, ok := s.Target.(*wack.Client); ok {
		p = w.Port()
		if err := w.Install(path, agentbin.Program, command(baud), progress); errors.Is(err, wack.ErrStillHere) {
			return nil, fmt.Errorf("%w (%w)", err, ErrNotInstalled)
		} else if err != nil {
			return nil, err
		}
	} else if s.Agent != nil {
		p, baud = s.Agent.Port(), s.Agent.Hello.BaseBaud
		if err := replace(s.Agent, path, command(baud), progress); err != nil {
			return nil, err
		}
	} else {
		return nil, fmt.Errorf("this works from ROM-Wack, the debugger of Kickstart 1.x and 2.x, or through a running amircd (%w)", ErrNotInstalled)
	}
	for end := time.Now().Add(30 * time.Second); ; {
		c, err := agent.Attach(p, baud)
		if err == nil {
			return withAgent(c, s.fast), nil
		}
		if !time.Now().Before(end) {
			return nil, fmt.Errorf("%s was written, but it does not answer; start it on the Amiga (%w)", path, err)
		}
	}
}

// replace writes the new program beside the old one and tries it there, so that
// a broken transfer leaves a working amircd behind.
func replace(c *agent.Client, path, command string, progress func(done, total int)) error {
	total := len(agentbin.Program)
	fresh := path + ".new"
	fail := func(err error) error {
		_ = c.Delete(fresh)
		return fmt.Errorf("%s: %w (%w)", path, err, ErrNotInstalled)
	}
	run := func(line string) (string, int, error) {
		var out bytes.Buffer
		rc, err := c.Run(context.Background(), "", line, 4096, &out)
		return strings.TrimSpace(amiga.Latin1(out.Bytes())), rc, err
	}
	if err := c.WriteFile(fresh, bytes.NewReader(agentbin.Program), func(done int64) {
		progress(int(done), total)
	}); err != nil {
		return fail(err)
	}
	var back bytes.Buffer
	if err := c.ReadFile(fresh, &back, nil); err != nil {
		return fail(err)
	} else if !bytes.Equal(back.Bytes(), agentbin.Program) {
		return fail(errors.New("the file arrived damaged"))
	}
	if text, _, err := run(fmt.Sprintf("\"%s\" ?", fresh)); err != nil {
		return fail(err)
	} else if !strings.Contains(text, "Usage: amircd") {
		return fail(fmt.Errorf("the new program does not run on this Amiga: %s", text))
	}
	if _, err := c.Stat(path); err == nil {
		if err := c.Delete(path); err != nil {
			return fail(err)
		}
	}
	if err := c.Rename(fresh, path); err != nil {
		return fmt.Errorf("the new program is on the Amiga as %s, but cannot be renamed: %w", fresh, err)
	}
	// The next program starts at the rate this one was started with.
	if err := c.SetBaud(c.Hello.BaseBaud); err != nil {
		return err
	}
	if text, rc, err := run(command); err != nil {
		return err
	} else if rc != 0 {
		return fmt.Errorf("%s is on the Amiga, but does not start: %s", path, text)
	}
	return c.Quit()
}
