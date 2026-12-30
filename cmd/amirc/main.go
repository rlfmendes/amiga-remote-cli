// amirc controls a Commodore Amiga over its serial port.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/gui"
	"github.com/rlfmendes/amiga-remote-cli/internal/session"
	"github.com/rlfmendes/amiga-remote-cli/internal/tui"
)

const usage = `amirc controls a Commodore Amiga over its serial port.

Usage: amirc [options] command [arguments]

It reaches the Amiga in one of two ways, and finds out which by itself:
  agent  the small program amircd is running on the Amiga (see: amirc agent)
  sad    the Amiga is stopped in SAD, the debugger in ROM of Kickstart 3.0+
  wack   the Amiga is stopped in ROM-Wack, the debugger of Kickstart 1.x and 2.x

`

func main() {
	os.Exit(run(os.Args[1:]))
}

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

func run(args []string) int {
	var cfg session.Config
	var verbose bool
	fs := flag.NewFlagSet("amirc", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&cfg.Port, "p", os.Getenv("AMIRC_PORT"), "serial `port`: COM3, /dev/ttyUSB0, tcp://host:port, or sim:agent, sim:sad, sim:wack to try without an Amiga (or set AMIRC_PORT)")
	fs.StringVar(&cfg.Method, "m", "auto", "connection `method`: auto, agent, sad or wack")
	fs.IntVar(&cfg.Baud, "b", envInt("AMIRC_BAUD", 9600), "`rate` amircd was started with")
	fs.IntVar(&cfg.Fast, "fast", envInt("AMIRC_FAST", 38400), "highest `rate` to switch amircd to; 0 keeps -b")
	fs.BoolVar(&cfg.RTSCTS, "rtscts", false, "wait for CTS before sending (needs a 7-wire cable)")
	fs.DurationVar(&cfg.Wait, "wait", 5*time.Second, "`time` to wait for the debugger to appear")
	fs.BoolVar(&cfg.Crash, "crash", false, "catch an Amiga that is blinking its power LED after a crash")
	fs.BoolVar(&verbose, "v", false, "show all serial traffic")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, usage, commandHelp(), "\nOptions:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if verbose {
		cfg.Log = func(dir string, b []byte) { fmt.Fprintf(os.Stderr, "%s % X\n", dir, b) }
	}
	args = fs.Args()
	if len(args) == 0 {
		fs.Usage()
		return 2
	}
	app := &app{cfg: cfg, out: os.Stdout, in: os.Stdin}
	err := app.dispatch(args)
	if app.s != nil && !app.gone {
		app.s.Lock()
		if cerr := app.s.Close(); err == nil {
			err = cerr
		}
	}
	var code exitCode
	switch {
	case errors.As(err, &code):
		return int(code)
	case err != nil:
		fmt.Fprintln(os.Stderr, "amirc:", err)
		return 1
	}
	return 0
}

// exitCode passes on the return code of an Amiga command.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("the command returned %d", int(e)) }

type app struct {
	cfg   session.Config
	s     *session.Session
	quiet bool // no note about an old amircd
	// lasting tells that the connection outlives the command.
	lasting bool
	// lineMode is set while lines from in are commands, so nothing else can be asked.
	lineMode bool
	gone     bool // the Amiga stopped listening on request
	out      io.Writer
	in       io.Reader
}

type command struct {
	name, args, help string
	min, max         int  // argument count; max -1 is unlimited
	local            bool // works without an Amiga
	run              func(a *app, args []string) error
}

var groups []struct {
	title string
	cmds  []command
}

func find(name string) *command {
	for g := range groups {
		for i := range groups[g].cmds {
			if groups[g].cmds[i].name == name {
				return &groups[g].cmds[i]
			}
		}
	}
	return nil
}

func commandHelp() string {
	var sb strings.Builder
	for _, g := range groups {
		fmt.Fprintf(&sb, "%s\n", g.title)
		for _, c := range g.cmds {
			fmt.Fprintf(&sb, "  %-32s %s\n", strings.TrimSpace(c.name+" "+c.args), c.help)
		}
	}
	return sb.String()
}

func (a *app) dispatch(args []string) error {
	c := find(args[0])
	if c == nil {
		return fmt.Errorf("unknown command %q (amirc -h lists them)", args[0])
	}
	rest := args[1:]
	if len(rest) < c.min || c.max >= 0 && len(rest) > c.max {
		return fmt.Errorf("usage: amirc %s %s", c.name, c.args)
	}
	if !c.local {
		if err := a.connect(); err != nil {
			return err
		}
		a.s.Lock()
		defer a.s.Unlock()
	}
	return c.run(a, rest)
}

func (a *app) connect() error {
	if a.gone {
		return errors.New("the connection has ended")
	}
	if a.s != nil {
		return nil
	}
	s, err := session.Open(a.cfg)
	a.s = s
	if err == nil {
		if there, here, outdated := s.Outdated(); outdated && !a.quiet {
			fmt.Fprintf(os.Stderr, "Note: amircd on the Amiga is version %s, and this amirc carries %s. To update it: amirc agent update\n", there, here)
		}
	}
	return err
}

func runTUI(a *app, _ []string) error {
	a.quiet = true // it offers the update itself
	if err := a.connect(); err != nil {
		return err
	}
	return tui.Run(a.s)
}

func runGUI(a *app, args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return gui.Run(ctx, a.cfg, len(args) == 0, a.out)
}
