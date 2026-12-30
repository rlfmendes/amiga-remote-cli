// Package session finds out how the Amiga can be reached and opens it.
package session

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/link"
	"github.com/rlfmendes/amiga-remote-cli/internal/sad"
	"github.com/rlfmendes/amiga-remote-cli/internal/sim"
	"github.com/rlfmendes/amiga-remote-cli/internal/wack"
)

// Config says where and how to connect.
type Config struct {
	Port   string
	Method string // auto, agent, sad, wack
	Baud   int    // base rate
	Fast   int    // highest rate to try with the agent, 0 to stay at Baud
	RTSCTS bool
	Wait   time.Duration // how long to wait for a debugger to appear
	Crash  bool          // offer a crashed machine the way into its debugger
	Log    func(dir string, b []byte)
}

// Session is an open connection. Its lock serialises multi-step operations.
type Session struct {
	sync.Mutex
	amiga.Target
	Agent *agent.Client // nil when a debugger is in use
	Label string        // what answered, for people
	fast  int

	share    Share // see Mount
	serving  bool
	serveErr error
}

// Debugger returns the target as a debugger, or an explanation.
func (s *Session) Debugger() (amiga.Debugger, error) {
	if d, ok := s.Target.(amiga.Debugger); ok {
		return d, nil
	}
	return nil, errors.New("this needs the ROM debugger, but the Amiga is running amircd (try: amirc debug enter)")
}

// NeedAgent returns the agent, or an explanation.
func (s *Session) NeedAgent() (*agent.Client, error) {
	if s.Agent == nil {
		return nil, errors.New("this needs amircd running on the Amiga; the ROM debugger cannot do it")
	}
	return s.Agent, nil
}

// OpenPort opens just the byte stream.
func OpenPort(cfg Config) (link.Port, error) {
	if cfg.Port == "" {
		return nil, errors.New("no serial port given; use -p or set AMIRC_PORT (amirc ports lists them)")
	}
	p, err := sim.Open(cfg.Port)
	if p == nil && err == nil {
		p, err = link.Open(cfg.Port, link.Options{Baud: cfg.Baud, RTSCTS: cfg.RTSCTS})
	}
	if err != nil {
		return nil, err
	}
	if cfg.Log != nil {
		p = link.Logged(p, cfg.Log)
	}
	return p, nil
}

// Open connects to the Amiga.
func Open(cfg Config) (*Session, error) {
	p, err := OpenPort(cfg)
	if err != nil {
		return nil, err
	}
	s, err := attach(p, cfg)
	if err != nil {
		p.Close()
		return nil, err
	}
	return s, nil
}

func attach(p link.Port, cfg Config) (*Session, error) {
	method := cfg.Method
	if method == "" {
		method = "auto"
	}
	var agentErr error
	switch method {
	case "auto", "agent":
		var c *agent.Client
		if c, agentErr = agent.Attach(p, cfg.Baud); agentErr == nil {
			return withAgent(c, cfg.Fast), nil
		}
		if method == "agent" {
			return nil, fmt.Errorf("amircd does not answer at %d baud: %w", cfg.Baud, agentErr)
		}
	case "sad", "wack":
	default:
		return nil, fmt.Errorf("unknown method %q (use auto, agent, sad or wack)", method)
	}
	if cfg.Baud != sad.Baud {
		if err := p.SetBaud(sad.Baud); err != nil {
			return nil, err
		}
	}
	wait := max(cfg.Wait, 5*time.Second)
	switch method {
	case "sad":
		return attachSAD(p, wait, cfg.Crash)
	case "wack":
		return attachWack(p, wait, cfg, cfg.Crash)
	}
	// SAD speaks up every two seconds and ROM-Wack has to be asked, so take
	// turns. Only listen first: SAD should not be sent stray keys.
	turn := sadTurn
	if cfg.Crash {
		turn = wait
	}
	for end := time.Now().Add(wait); ; {
		s, err := attachSAD(p, turn, cfg.Crash)
		if err != nil && !errors.Is(err, sad.ErrNoPrompt) {
			return nil, err
		} else if err == nil {
			return s, nil
		}
		if s, err := attachWack(p, 0, cfg, false); err == nil {
			return s, nil
		}
		if !time.Now().Before(end) {
			return nil, fmt.Errorf("nothing answers on %s: neither amircd nor a ROM debugger is active on the Amiga", cfg.Port)
		}
	}
}

const sadTurn = 2500 * time.Millisecond

func attachSAD(p link.Port, wait time.Duration, crash bool) (*Session, error) {
	c, err := sad.Attach(p, wait, crash)
	if err != nil {
		return nil, err
	}
	return &Session{Target: c, Label: c.Version() + " in ROM"}, nil
}

func attachWack(p link.Port, wait time.Duration, cfg Config, crash bool) (*Session, error) {
	c, err := wack.Attach(p, wait, crash)
	if err != nil {
		return nil, err
	}
	return &Session{Target: c, Label: "ROM-Wack in ROM", fast: cfg.Fast}, nil
}

// DebuggerNote tells what happens after the agent has called Debug().
func DebuggerNote(c *agent.Client) string {
	if c.Hello.Kick >= 39 {
		return "The Amiga is in its ROM debugger. It resumes by itself after about 20 seconds without contact."
	}
	return "The Amiga is in its ROM debugger, and stays there until you resume it."
}
