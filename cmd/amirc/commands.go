package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"image/png"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/agentbin"
	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/hexdump"
	"github.com/rlfmendes/amiga-remote-cli/internal/link"
	"github.com/rlfmendes/amiga-remote-cli/internal/session"
)

func init() {
	groups = []struct {
		title string
		cmds  []command
	}{
		{"Interfaces:", []command{
			{"tui", "", "full screen text interface", 0, 0, true, runTUI},
			{"gui", "[nobrowser]", "graphical interface in the web browser", 0, 1, true, runGUI},
			{"console", "", "run any of these commands over one lasting connection", 0, 0, true, console},
			{"term", "", "plain terminal, for example for a shell on AUX:", 0, 0, true, term},
			{"ports", "", "list the serial ports of this computer", 0, 0, true, ports},
		}},
		{"Machine (both methods):", []command{
			{"info", "", "Kickstart, processor and memory", 0, 0, false, info},
			{"tasks", "", "running tasks", 0, 0, false, list("tasks")},
			{"libs", "", "open libraries", 0, 0, false, list("libs")},
			{"devs", "", "open devices", 0, 0, false, list("devs")},
			{"resources", "", "system resources", 0, 0, false, list("resources")},
			{"msgports", "", "public message ports", 0, 0, false, list("ports")},
			{"screenshot", "FILE.png", "capture the front screen", 1, 1, false, screenshot},
			{"mem", "ADDR [LENGTH]", "show memory", 1, 2, false, mem},
			{"peek", "ADDR [b|w|l]", "read one byte, word or long", 1, 2, false, peek},
			{"poke", "ADDR VALUE [b|w|l]", "write one byte, word or long", 2, 3, false, poke},
			{"savemem", "ADDR LENGTH FILE", "copy memory to a file", 3, 3, false, saveMem},
			{"rom", "FILE", "copy the Kickstart ROM to a file", 1, 1, false, saveROM},
			{"loadmem", "ADDR FILE", "copy a file to memory", 2, 2, false, loadMem},
			{"call", "ADDR", "run a subroutine", 1, 1, false, call},
			{"reset", "", "reboot the Amiga", 0, 0, false, reset},
		}},
		{"Debugger in ROM:", []command{
			{"regs", "", "registers of the interrupted program", 0, 0, false, regs},
			{"resume", "", "leave the debugger and continue", 0, 0, false, resume},
			{"debug", "", "have amircd call the ROM debugger", 0, 0, false, enterDebug},
		}},
		{"Files and commands (agent):", []command{
			{"ls", "[DIR]", "list a directory", 0, 1, false, ls},
			{"vols", "", "volumes, assigns and devices", 0, 0, false, vols},
			{"get", "AMIGAFILE [LOCAL]", "copy a file from the Amiga (LOCAL - is the screen)", 1, 2, false, get},
			{"put", "LOCAL [AMIGAPATH]", "copy a file to the Amiga (default RAM:)", 1, 2, false, put},
			{"rm", "PATH...", "delete files or empty directories", 1, -1, false, rm},
			{"mv", "FROM TO", "rename", 2, 2, false, mv},
			{"mkdir", "DIR", "create a directory", 1, 1, false, mkdir},
			{"mount", "FOLDER [NAME] [readonly]", "show a folder of this computer as a disk on the Amiga", 1, 3, false, mount},
			{"unmount", "", "take that disk away (in the console)", 0, 0, false, unmount},
			{"adf", "read FILE.adf [DRIVE]|write FILE.adf [DRIVE] [yes]", "copy a floppy to an image file; write an image to a floppy, erasing it (default DF0:)", 2, 4, false, adf},
			{"run", "COMMAND...", "run an AmigaDOS command and show its output", 1, -1, false, runCmd},
			{"shell", "", "interactive AmigaDOS prompt", 0, 0, false, shell},
			{"type", "TEXT...", "type on the Amiga's keyboard (US keymap)", 1, -1, false, typeText},
			{"key", "KEY...", "press keys: return, f1, ctrl+c, amiga+m", 1, -1, false, pressKey},
			{"mouse", "X Y [left|right|middle]", "move the pointer, and click", 2, 3, false, mouse},
		}},
		{"amircd, the program for the Amiga:", []command{
			{"agent", "save [DIR]|install [AMIGAPATH]|update|quit", "write amircd and a boot disk here; put it on the Amiga; replace an old one; end it", 1, 2, true, agentCmd},
		}},
	}
}

func number(s string) (uint32, error) {
	t := strings.ToLower(s)
	var v uint64
	var err error
	switch {
	case strings.HasPrefix(t, "$"):
		v, err = strconv.ParseUint(t[1:], 16, 32)
	default:
		v, err = strconv.ParseUint(t, 0, 32)
	}
	if err != nil {
		return 0, fmt.Errorf("%q is not a number (use 1234, 0x4D2 or $4D2)", s)
	}
	return uint32(v), nil
}

// address is always hexadecimal, with or without a prefix.
func address(s string) (uint32, error) {
	t := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(s), "$"), "0x")
	v, err := strconv.ParseUint(t, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("%q is not a hexadecimal address", s)
	}
	return uint32(v), nil
}

func ports(a *app, _ []string) error {
	list, err := link.List()
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Fprintln(a.out, "No serial ports found.")
	}
	for _, p := range list {
		fmt.Fprintf(a.out, "%-24s %s\n", p.Name, p.Description)
	}
	return nil
}

func info(a *app, _ []string) error {
	s, err := amiga.ReadSystem(a.s)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.out, "Connected to  %s", a.s.Label)
	if a.s.Agent != nil {
		fmt.Fprintf(a.out, " at %d baud", a.s.Agent.Baud())
	}
	fmt.Fprintln(a.out)
	fmt.Fprintf(a.out, "Kickstart     %s (exec %d.%d)\n", s.Release, s.Version, s.Revision)
	fmt.Fprintf(a.out, "Processor     %s\n", s.CPU)
	fmt.Fprintf(a.out, "Video         %d Hz\n", s.VBlankHz)
	for _, m := range s.Memory {
		kind := "fast"
		if m.Chip {
			kind = "chip"
		}
		fmt.Fprintf(a.out, "Memory        $%08X-$%08X  %s  %6d KB free  %s\n", m.Lower, m.Upper, kind, m.Free/1024, m.Name)
	}
	return nil
}

func list(kind string) func(*app, []string) error {
	return func(a *app, _ []string) error {
		nodes, err := amiga.ReadList(a.s, kind)
		for _, n := range nodes {
			fmt.Fprintf(a.out, "$%08X  %4d  ", n.Addr, n.Pri)
			if kind == "tasks" {
				fmt.Fprintf(a.out, "%-18s ", n.State)
			}
			if kind == "libs" || kind == "devs" {
				fmt.Fprintf(a.out, "%4d.%-4d %3d users  ", n.Version, n.Revision, n.OpenCnt)
			}
			fmt.Fprintln(a.out, n.Name)
		}
		return err
	}
}

func screenshot(a *app, args []string) error {
	pic, title, err := a.s.Capture(func(f float64) { fmt.Fprintf(os.Stderr, "\r%3.0f%%", f*100) })
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return err
	}
	f, err := os.Create(args[0])
	if err != nil {
		return err
	}
	if err := png.Encode(f, pic.Image()); err != nil {
		f.Close()
		return err
	}
	fmt.Fprintf(a.out, "%s: %q, %d x %d, %d colours\n", args[0], title, pic.Width, pic.Height, 1<<pic.Depth)
	return f.Close()
}

func mem(a *app, args []string) error {
	addr, err := address(args[0])
	n := uint32(256)
	if err == nil && len(args) == 2 {
		n, err = number(args[1])
	}
	if err != nil {
		return err
	}
	b, err := a.s.ReadMem(addr, int(n))
	fmt.Fprint(a.out, hexdump.Dump(addr, b))
	return err
}

func width(args []string, i int) (int, error) {
	if len(args) <= i {
		return 2, nil
	}
	w := map[string]int{"b": 1, "w": 2, "l": 4}[strings.ToLower(args[i])]
	if w == 0 {
		return 0, fmt.Errorf("size must be b, w or l, not %q", args[i])
	}
	return w, nil
}

func peek(a *app, args []string) error {
	addr, err := address(args[0])
	if err != nil {
		return err
	}
	w, err := width(args, 1)
	if err != nil {
		return err
	}
	if w > 1 && addr&1 != 0 {
		return errors.New("words and longs need an even address")
	}
	v, err := a.s.Peek(addr, w)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.out, "$%0*X\n", 2*w, v)
	return nil
}

func poke(a *app, args []string) error {
	addr, err := address(args[0])
	if err != nil {
		return err
	}
	v, err := number(args[1])
	if err != nil {
		return err
	}
	w, err := width(args, 2)
	if err != nil {
		return err
	}
	if w > 1 && addr&1 != 0 {
		return errors.New("words and longs need an even address")
	}
	if uint64(v)>>(8*w) != 0 {
		return fmt.Errorf("%s does not fit in %d byte(s)", args[1], w)
	}
	return a.s.Poke(addr, w, v)
}

func saveMem(a *app, args []string) error {
	addr, err := address(args[0])
	if err != nil {
		return err
	}
	n, err := number(args[1])
	if err != nil {
		return err
	}
	f, err := os.Create(args[2])
	if err != nil {
		return err
	}
	defer f.Close()
	bar := progress(int64(n))
	for done := uint32(0); done < n; {
		k := min(n-done, 4096)
		b, err := a.s.ReadMem(addr+done, int(k))
		if err != nil {
			return err
		}
		if _, err := f.Write(b); err != nil {
			return err
		}
		done += k
		bar(int64(done))
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Fprintf(a.out, "%s: %d bytes from $%08X\n", args[2], n, addr)
	return nil
}

func saveROM(a *app, args []string) error {
	if _, err := os.Stat(args[0]); err == nil {
		return fmt.Errorf("%s already exists", args[0])
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var bar agent.Progress
	rom, intact, err := a.s.SaveROM(ctx, args[0], func(done, total int64) {
		if bar == nil {
			bar = progress(total)
		}
		bar(done)
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(a.out, "%s: %s\n", args[0], rom)
	if !intact {
		return errors.New(session.PatchedROM)
	}
	return nil
}

func loadMem(a *app, args []string) error {
	addr, err := address(args[0])
	if err != nil {
		return err
	}
	b, err := os.ReadFile(args[1])
	if err != nil {
		return err
	}
	bar := progress(int64(len(b)))
	for done := 0; done < len(b); {
		k := min(len(b)-done, 1024)
		if err := a.s.WriteMem(addr+uint32(done), b[done:done+k]); err != nil {
			return err
		}
		done += k
		bar(int64(done))
	}
	return nil
}

func call(a *app, args []string) error {
	addr, err := address(args[0])
	if err != nil {
		return err
	}
	if addr&1 != 0 {
		return errors.New("code needs an even address")
	}
	return a.s.Call(addr)
}

func reset(a *app, _ []string) error {
	err := a.s.Reset()
	a.gone = err == nil
	return err
}

func regs(a *app, _ []string) error {
	d, err := a.s.Debugger()
	if err != nil {
		return err
	}
	r, err := d.Regs()
	if err != nil {
		return err
	}
	fmt.Fprint(a.out, hexdump.Regs(r))
	return nil
}

func resume(a *app, _ []string) error {
	d, err := a.s.Debugger()
	if err != nil {
		return err
	}
	err = d.Resume()
	a.gone = err == nil
	return err
}

func enterDebug(a *app, _ []string) error {
	c, err := a.s.NeedAgent()
	if err != nil {
		return err
	}
	// Leave the port at the debugger's rate for whoever connects next.
	if err := c.SetBaud(c.Hello.BaseBaud); err != nil {
		return err
	}
	if err := c.EnterDebugger(); err != nil {
		return err
	}
	a.gone = true
	fmt.Fprintln(a.out, session.DebuggerNote(c))
	return nil
}

func ls(a *app, args []string) error {
	c, err := a.s.NeedAgent()
	if err != nil {
		return err
	}
	dir := "SYS:"
	if len(args) == 1 {
		dir = args[0]
	}
	list, err := c.List(dir)
	for _, e := range list {
		size := strconv.Itoa(int(e.Size))
		if e.Dir {
			size = "dir"
		}
		fmt.Fprintf(a.out, "%s %9s  %s  %s\n", e.ProtString(), size, e.Modified.Format("2006-01-02 15:04"), e.Name)
	}
	return err
}

func vols(a *app, _ []string) error {
	c, err := a.s.NeedAgent()
	if err != nil {
		return err
	}
	list, err := c.Volumes()
	if err != nil {
		return err
	}
	for _, v := range list {
		fmt.Fprintf(a.out, "%-20s %s", v.Name, v.Kind)
		if v.Kind == "volume" && v.Mounted {
			if total, used, err := c.DiskInfo(v.Name); err == nil && total > 0 {
				fmt.Fprintf(a.out, "  %d KB, %d%% used", total/1024, used*100/total)
			}
		}
		fmt.Fprintln(a.out)
	}
	return nil
}

func progress(total int64) agent.Progress {
	if st, err := os.Stderr.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return func(int64) {}
	}
	start := time.Now()
	return func(done int64) {
		rate := float64(done) / time.Since(start).Seconds() / 1024
		if total > 0 {
			fmt.Fprintf(os.Stderr, "\r%3d%%  %.1f KB/s ", done*100/total, rate)
		} else {
			fmt.Fprintf(os.Stderr, "\r%d bytes  %.1f KB/s ", done, rate)
		}
		if done == total {
			fmt.Fprintln(os.Stderr)
		}
	}
}

// baseName is the part of an Amiga path after the last ":" or "/".
func baseName(p string) string { return p[strings.LastIndexAny(p, ":/")+1:] }

func get(a *app, args []string) error {
	c, err := a.s.NeedAgent()
	if err != nil {
		return err
	}
	e, err := c.Stat(args[0])
	if err != nil {
		return err
	}
	if e.Dir {
		return fmt.Errorf("%s is a directory", args[0])
	}
	local := filepath.Base(baseName(args[0]))
	if len(args) == 2 {
		local = args[1]
		if st, err := os.Stat(local); err == nil && st.IsDir() {
			local = filepath.Join(local, filepath.Base(baseName(args[0])))
		}
	}
	if local == "-" {
		return c.ReadFile(args[0], a.out, nil)
	}
	return session.Download(c, args[0], local, progress(int64(e.Size)))
}

func put(a *app, args []string) error {
	c, err := a.s.NeedAgent()
	if err != nil {
		return err
	}
	f, err := os.Open(args[0])
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("%s is a directory", args[0])
	}
	dst := "RAM:"
	if len(args) == 2 {
		dst = args[1]
	}
	if e, err := c.Stat(dst); err == nil && e.Dir {
		dst = agent.Join(dst, filepath.Base(args[0]))
	}
	if err := c.WriteFile(dst, f, progress(st.Size())); err != nil {
		return err
	}
	fmt.Fprintln(a.out, dst)
	return nil
}

func adf(a *app, args []string) error {
	op, file, rest := args[0], args[1], args[2:]
	yes := op == "write" && len(rest) > 0 && strings.EqualFold(rest[len(rest)-1], "yes")
	if yes {
		rest = rest[:len(rest)-1]
	}
	if op != "read" && op != "write" || len(rest) > 1 {
		return errors.New("use: amirc adf read FILE.adf [DRIVE], or adf write FILE.adf [DRIVE] [yes]")
	}
	drive := 0
	var err error
	if len(rest) == 1 {
		if drive, err = agent.ParseDrive(rest[0]); err != nil {
			return err
		}
	}
	c, err := a.s.NeedAgent()
	if err != nil {
		return err
	}
	var bar agent.Progress
	prog := func(done, total int64) {
		if bar == nil {
			bar = progress(total)
		}
		bar(done)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if op == "read" {
		if _, err := os.Stat(file); err == nil {
			return fmt.Errorf("%s already exists", file)
		}
		f, err := c.Floppy(drive)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "DF%d: holds %s.\n", drive, f)
		bad, err := session.ReadFloppy(ctx, c, drive, file, prog)
		if err != nil {
			return err
		}
		fmt.Fprintf(a.out, "%s: %d KB from DF%d:\n", file, f.Size()/1024, drive)
		if len(bad) > 0 {
			return errors.New(agent.BadSectors(bad))
		}
		return nil
	}

	image, err := session.LoadImage(file)
	if err != nil {
		return err
	}
	if !yes {
		f, err := c.Floppy(drive)
		if err != nil {
			return err
		}
		if a.lineMode {
			return fmt.Errorf("DF%d: holds %s, which this erases; repeat the command with yes at the end", drive, f)
		}
		fmt.Fprintf(os.Stderr, "DF%d: holds %s. Writing %s erases it. Type yes to go on: ", drive, f, file)
		answer, err := a.ask()
		if err != nil {
			return err
		}
		if !strings.EqualFold(answer, "yes") {
			return errors.New("nothing was written")
		}
	}
	if err := c.WriteFloppy(ctx, drive, image, prog); err != nil {
		return err
	}
	fmt.Fprintf(a.out, "DF%d: now holds %s, read back and compared\n", drive, file)
	return nil
}

// ask reads one line, and keeps the link alive in the meantime.
func (a *app) ask() (string, error) {
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(a.in).ReadString('\n')
		line <- strings.TrimSpace(s)
	}()
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		select {
		case s := <-line:
			return s, nil
		case <-tick.C:
			if err := a.s.KeepAlive(); err != nil {
				return "", fmt.Errorf("lost the connection: %w", err)
			}
		}
	}
}

func rm(a *app, args []string) error {
	c, err := a.s.NeedAgent()
	for _, p := range args {
		if err != nil {
			return err
		}
		if err = c.Delete(p); err != nil {
			err = fmt.Errorf("%s: %w", p, err)
		}
	}
	return err
}

func mv(a *app, args []string) error {
	c, err := a.s.NeedAgent()
	if err != nil {
		return err
	}
	return c.Rename(args[0], args[1])
}

func mkdir(a *app, args []string) error {
	c, err := a.s.NeedAgent()
	if err != nil {
		return err
	}
	return c.Mkdir(args[0])
}

const stackSize = 16384

func runCmd(a *app, args []string) error {
	c, err := a.s.NeedAgent()
	if err != nil {
		return err
	}
	return a.amigaDOS(c, "SYS:", strings.Join(args, " "))
}

func (a *app) amigaDOS(c *agent.Client, dir, line string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	rc, err := c.Run(ctx, dir, line, stackSize, latin1Writer{a.out})
	if err != nil {
		return err
	}
	if rc != 0 {
		return exitCode(rc & 0xFF)
	}
	return nil
}

// latin1Writer converts what the Amiga prints to UTF-8.
type latin1Writer struct{ w io.Writer }

func (l latin1Writer) Write(b []byte) (int, error) {
	_, err := io.WriteString(l.w, amiga.Latin1(b))
	return len(b), err
}

// mount serves the disk until Ctrl-C, or in the console until its end.
func mount(a *app, args []string) error {
	readOnly := false
	if n := len(args) - 1; n > 0 && strings.EqualFold(args[n], "readonly") {
		readOnly, args = true, args[:n]
	}
	if len(args) > 2 {
		return errors.New("usage: amirc mount FOLDER [NAME] [readonly]")
	}
	volume := ""
	if len(args) == 2 {
		volume = args[1]
	}
	dir, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}
	share, err := a.s.Mount(dir, volume, readOnly)
	if err != nil {
		return err
	}
	access := "can read and change it"
	if readOnly {
		access = "can only read it"
	}
	fmt.Fprintf(a.out, "%s is now the disk %s: on the Amiga, which %s.\n", share.Dir, share.Volume, access)
	if a.lasting {
		return nil
	}
	fmt.Fprintln(a.out, "Leave this running. Ctrl-C takes the disk away.")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	for {
		a.s.Unlock()
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
		a.s.Lock()
		if err := a.s.ServeError(); err != nil {
			return fmt.Errorf("lost the connection: %w", err)
		}
		if ctx.Err() != nil {
			return a.s.Unmount()
		}
	}
}

func unmount(a *app, _ []string) error {
	if _, ok := a.s.Shared(); !ok {
		return errors.New("no folder is shown as a disk; use this in the console, after mount")
	}
	return a.s.Unmount()
}

func shell(a *app, _ []string) error {
	c, err := a.s.NeedAgent()
	if err != nil {
		return err
	}
	fmt.Fprintln(a.out, "AmigaDOS commands run one at a time and cannot ask for input. Type exit to leave.")
	dir := "SYS:"
	return a.lines(func() string { return dir + "> " }, func(line string) error {
		word, rest, _ := strings.Cut(line, " ")
		if strings.EqualFold(word, "cd") {
			next := agent.Join(dir, strings.Trim(strings.TrimSpace(rest), `"`))
			e, err := c.Stat(next)
			if err != nil {
				return err
			}
			if !e.Dir {
				return fmt.Errorf("%s is not a directory", next)
			}
			dir = next
			return nil
		}
		return a.amigaDOS(c, dir, line)
	}, true)
}

func console(a *app, _ []string) error {
	if err := a.connect(); err != nil {
		return err
	}
	a.lasting = true
	fmt.Fprintf(a.out, "Connected (%s). Type help for commands, exit to leave.\n", a.s.Method())
	return a.lines(func() string { return "amirc> " }, func(line string) error {
		args, err := splitLine(line)
		if err != nil {
			return err
		}
		switch args[0] {
		case "help":
			fmt.Fprint(a.out, commandHelp())
			return nil
		case "tui", "console", "term":
			return errors.New("leave the console first")
		}
		return a.dispatch(args)
	}, false)
}

// lines reads commands until exit or end of input, keeping the link alive.
//
// While it waits for a line, others may use the connection: locked says that
// the caller holds the session's lock.
func (a *app) lines(prompt func() string, do func(string) error, locked bool) error {
	a.lineMode = true
	in := make(chan string)
	go func() {
		defer close(in)
		sc := bufio.NewScanner(a.in)
		for sc.Scan() {
			in <- strings.TrimSpace(sc.Text())
		}
	}()
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		fmt.Fprint(a.out, prompt())
		if locked {
			a.s.Unlock()
		}
	wait:
		for {
			select {
			case line, ok := <-in:
				if locked {
					a.s.Lock()
				}
				if !ok || line == "exit" || line == "quit" {
					return nil
				}
				if line != "" {
					if err := do(line); err != nil {
						fmt.Fprintln(a.out, err)
					}
				}
				if a.gone {
					return nil
				}
				break wait
			case <-tick.C:
				a.s.Lock()
				err := a.s.KeepAlive()
				if err == nil || !locked {
					a.s.Unlock()
				}
				if err != nil {
					return fmt.Errorf("lost the connection: %w", err)
				}
			}
		}
	}
}

// splitLine splits at spaces, honouring double quotes.
func splitLine(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	quoted, any := false, false
	for _, r := range s {
		switch {
		case r == '"':
			quoted, any = !quoted, true
		case r == ' ' && !quoted:
			if any {
				out = append(out, cur.String())
			}
			cur.Reset()
			any = false
		default:
			cur.WriteRune(r)
			any = true
		}
	}
	if quoted {
		return nil, errors.New("a quote is not closed")
	}
	if any {
		out = append(out, cur.String())
	}
	if len(out) == 0 {
		return nil, errors.New("nothing to run")
	}
	return out, nil
}

func (a *app) input(evs []agent.InputEvent, err error) error {
	if err != nil {
		return err
	}
	c, err := a.s.NeedAgent()
	if err != nil {
		return err
	}
	return c.Input(evs...)
}

func typeText(a *app, args []string) error { return a.input(agent.TypeText(strings.Join(args, " "))) }

func pressKey(a *app, args []string) error {
	for _, k := range args {
		if err := a.input(agent.KeyCombo(k)); err != nil {
			return err
		}
	}
	return nil
}

func mouse(a *app, args []string) error {
	x, err := strconv.Atoi(args[0])
	if err != nil {
		return err
	}
	y, err := strconv.Atoi(args[1])
	if err != nil {
		return err
	}
	evs := []agent.InputEvent{agent.MoveTo(x, y)}
	if len(args) == 3 {
		for _, press := range []bool{true, false} {
			e, err := agent.Button(args[2], press)
			if err != nil {
				return err
			}
			evs = append(evs, e)
		}
	}
	return a.input(evs, nil)
}

func agentCmd(a *app, args []string) error {
	a.quiet = true
	switch args[0] {
	case "save":
		dir := "."
		if len(args) == 2 {
			dir = args[1]
		}
		names, err := agentbin.Save(dir)
		for _, n := range names {
			fmt.Fprintln(a.out, n)
		}
		return err
	case "install", "update":
		if args[0] == "update" && len(args) > 1 {
			return errors.New("update takes no file name; use: amirc agent install AMIGAPATH")
		}
		if err := a.connect(); err != nil {
			return err
		}
		a.s.Lock()
		defer a.s.Unlock()
		path := session.AgentPath
		if len(args) == 2 {
			path = args[1]
		}
		if a.s.Method() == "wack" && args[0] == "install" {
			fmt.Fprintln(os.Stderr, "Storing the loader through ROM-Wack; this takes half a minute.")
		}
		var bar agent.Progress
		show := func(done, total int) {
			if bar == nil {
				bar = progress(int64(total))
			}
			bar(int64(done))
		}
		var s *session.Session
		var err error
		if args[0] == "update" {
			there, here, outdated := a.s.Outdated()
			if a.s.Agent != nil && !outdated {
				if p := a.s.Agent.Hello.Path; p != "" {
					there += " (" + p + ")"
				}
				fmt.Fprintf(a.out, "amircd on the Amiga is version %s; this amirc carries %s. There is nothing to update.\n", there, here)
				return nil
			}
			s, err = a.s.UpdateAgent(show)
		} else {
			s, err = a.s.InstallAgent(path, show)
		}
		if err != nil {
			a.gone = !errors.Is(err, session.ErrNotInstalled)
			return err
		}
		a.s = s
		if s.Agent.Hello.Path != "" {
			path = s.Agent.Hello.Path
		}
		fmt.Fprintf(a.out, "%s is on the Amiga and running (version %s).\n", path, s.Agent.Hello.Version)
		return nil
	case "quit":
		if err := a.connect(); err != nil {
			return err
		}
		a.s.Lock()
		defer a.s.Unlock()
		c, err := a.s.NeedAgent()
		if err != nil {
			return err
		}
		if err := c.Quit(); err != nil {
			return err
		}
		a.gone = true
		return nil
	}
	return fmt.Errorf("use: amirc agent save [DIR], install [AMIGAPATH], update, or quit")
}

// term passes lines through unchanged. The local terminal does the editing, so
// it works the same on every system.
func term(a *app, _ []string) error {
	p, err := session.OpenPort(a.cfg)
	if err != nil {
		return err
	}
	defer p.Close()
	fmt.Fprintln(a.out, "Lines are sent when you press Return. End with Ctrl-C.")
	go func() {
		sc := bufio.NewScanner(a.in)
		for sc.Scan() {
			if p.Write(append(amiga.ToLatin1(sc.Text()), '\r')) != nil {
				return
			}
		}
	}()
	for {
		b, err := p.Next(time.Second)
		if err == link.ErrTimeout {
			continue
		} else if err != nil {
			return err
		}
		if b >= 0x20 && b < 0x7F || b == '\n' || b == '\t' || b >= 0xA0 {
			fmt.Fprint(a.out, amiga.Latin1([]byte{b}))
		} else if b != '\r' {
			fmt.Fprintf(a.out, "<%s>", hex.EncodeToString([]byte{b}))
		}
	}
}
