package session

import (
	"bytes"
	"errors"
	"testing"

	"github.com/rlfmendes/amiga-remote-cli/internal/agentbin"
)

func open(t *testing.T, port string) *Session {
	t.Helper()
	s, err := Open(Config{Port: port, Baud: 9600})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.Lock()
		defer s.Unlock()
		s.Close()
	})
	return s
}

func TestOlder(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"0.3", "0.4", true}, {"0.4", "0.4", false}, {"0.5", "0.4", false}, {"0.9", "0.10", true}, {"1.0", "0.4", false}, {"0.4", "", false}} {
		if older(c.a, c.b) != c.want {
			t.Errorf("older(%q, %q) is not %v", c.a, c.b, c.want)
		}
	}
}

func TestUpdateAgent(t *testing.T) {
	if _, _, outdated := open(t, "sim:agent").Outdated(); outdated {
		t.Error("the current version counts as outdated")
	}
	s := open(t, "sim:agent-old")
	there, here, outdated := s.Outdated()
	if there != "0.3" || here != agentbin.Version() || !outdated {
		t.Fatal(there, here, outdated)
	}
	n, err := s.UpdateAgent(nil)
	if err != nil {
		t.Fatal(err)
	}
	if n.Agent.Hello.Version != here || n.Agent.Hello.Path != AgentPath {
		t.Errorf("now %+v", n.Agent.Hello)
	}
	var b bytes.Buffer
	if err := n.Agent.ReadFile(AgentPath, &b, nil); err != nil || !bytes.Equal(b.Bytes(), agentbin.Program) {
		t.Error("the file was not replaced", err)
	}
	if _, err := n.Agent.Stat(AgentPath + ".new"); err == nil {
		t.Error("the temporary file is still there")
	}
}

func TestUpdateAgentUnknownPlace(t *testing.T) {
	s := open(t, "sim:agent-old")
	if err := s.Agent.WriteFile("RAM:amircd", bytes.NewReader([]byte("another")), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateAgent(nil); !errors.Is(err, ErrNotInstalled) {
		t.Error("two candidates should stop the update:", err)
	}
}

func TestInstallAgentElsewhere(t *testing.T) {
	s := open(t, "sim:agent")
	for _, c := range [][2]string{{"RAM:", "RAM:amircd"}, {"SYS:C", "SYS:C/amircd"}, {"SYS:C/other", "SYS:C/other"}} {
		n, err := s.InstallAgent(c[0], nil)
		if err != nil {
			t.Fatal(c[0], err)
		}
		if got := n.Agent.Hello.Path; got != c[1] {
			t.Errorf("%s: runs from %s, want %s", c[0], got, c[1])
		}
		s = n
	}
}
