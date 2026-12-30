// Package tui is the full screen text interface.
package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/agentbin"
	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/hexdump"
	"github.com/rlfmendes/amiga-remote-cli/internal/session"
)

type tab int

const (
	tabMachine tab = iota
	tabSystem
	tabFiles
	tabShell
	tabMemory
	tabDebug
	tabFloppy
	tabCount
)

var tabNames = [tabCount]string{"Machine", "System", "Files", "Shell", "Memory", "Debugger", "Floppy"}

var kinds = []string{"tasks", "libs", "devs", "resources", "ports"}

var (
	active   = lipgloss.NewStyle().Bold(true).Reverse(true).Padding(0, 1)
	inactive = lipgloss.NewStyle().Padding(0, 1)
	faint    = lipgloss.NewStyle().Faint(true)
	failed   = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	cursor   = lipgloss.NewStyle().Reverse(true)
	heading  = lipgloss.NewStyle().Bold(true)
)

type model struct {
	s             *session.Session
	tab           tab
	width, height int
	busy          string
	cancel        context.CancelFunc
	note          string
	err           error
	ended         bool

	sys    *amiga.System
	kind   int
	nodes  []amiga.Node
	scroll int

	dir     string
	entries []amiga.Entry
	sel     int
	share   session.Share // the folder of this computer that is a disk there

	shellDir string
	output   []string
	history  []string
	histPos  int

	addr uint32
	data []byte
	regs *amiga.Regs

	drive       int
	floppy      *agent.Floppy // what is in the drive, once known
	done, total atomic.Int64  // of a floppy or ROM being copied
	image       string        // the ADF to write, while asking for consent

	input  textinput.Model
	asking string // what the input line is for; empty when closed
}

// Run shows the interface until the user leaves it.
func Run(s *session.Session) error {
	in := textinput.New()
	in.Prompt = ""
	s.Lock()
	share, _ := s.Shared()
	s.Unlock()
	m := &model{s: s, dir: "SYS:", shellDir: "SYS:", share: share, input: in, width: 80, height: 24}
	_, err := tea.NewProgram(m, tea.WithAltScreen()).Run()
	return err
}

type (
	tickMsg    struct{}
	errMsg     struct{ err error }
	noteMsg    string
	sysMsg     struct{ sys *amiga.System }
	nodesMsg   struct{ nodes []amiga.Node }
	entriesMsg struct {
		dir  string
		list []amiga.Entry
	}
	outputMsg struct {
		text string
		rc   int
		err  error
	}
	cdMsg   string
	dataMsg struct {
		addr uint32
		data []byte
	}
	sessionMsg struct{ s *session.Session }
	regsMsg    struct{ regs *amiga.Regs }
	shareMsg   struct{ share session.Share }
	floppyMsg  struct{ floppy *agent.Floppy }
	eraseMsg   struct {
		image  string
		floppy *agent.Floppy
	}
	redrawMsg struct{}
	endMsg    string
)

func tick() tea.Cmd { return tea.Tick(3*time.Second, func(time.Time) tea.Msg { return tickMsg{} }) }

func (m *model) Init() tea.Cmd { return tea.Batch(tick(), m.load()) }

// do runs one operation at a time in the background.
func (m *model) do(what string, f func(ctx context.Context) tea.Msg) tea.Cmd {
	if m.busy != "" || m.ended {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.busy, m.cancel, m.err, m.note = what, cancel, nil, ""
	return func() tea.Msg {
		m.s.Lock()
		defer m.s.Unlock()
		return f(ctx)
	}
}

// load fetches what the current tab shows.
func (m *model) load() tea.Cmd {
	switch m.tab {
	case tabMachine:
		return m.do("reading ExecBase", func(context.Context) tea.Msg {
			sys, err := amiga.ReadSystem(m.s)
			if err != nil {
				return errMsg{err}
			}
			return sysMsg{sys}
		})
	case tabSystem:
		kind := kinds[m.kind]
		return m.do("reading "+kind, func(context.Context) tea.Msg {
			nodes, err := amiga.ReadList(m.s, kind)
			if err != nil {
				return errMsg{err}
			}
			return nodesMsg{nodes}
		})
	case tabFiles:
		return m.openDir(m.dir)
	case tabMemory:
		return m.readMem(m.addr)
	case tabDebug:
		if d, err := m.s.Debugger(); err == nil {
			return m.do("reading registers", func(context.Context) tea.Msg {
				r, err := d.Regs()
				if err != nil {
					return errMsg{err}
				}
				return regsMsg{r}
			})
		}
	}
	return nil
}

func (m *model) openDir(dir string) tea.Cmd {
	c := m.s.Agent
	if c == nil {
		return nil
	}
	return m.do("listing "+dir, func(context.Context) tea.Msg {
		list, err := c.List(dir)
		if err != nil {
			return errMsg{err}
		}
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].Dir != list[j].Dir {
				return list[i].Dir
			}
			return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
		})
		return entriesMsg{dir, list}
	})
}

func (m *model) rows() int { return max(m.height-5, 1) }

func (m *model) readMem(addr uint32) tea.Cmd {
	addr &^= 15
	n := m.rows() * 16
	return m.do(fmt.Sprintf("reading $%08X", addr), func(context.Context) tea.Msg {
		b, err := m.s.ReadMem(addr, n)
		if err != nil {
			return errMsg{err}
		}
		return dataMsg{addr, b}
	})
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.input.Width = max(msg.Width-24, 10)
		return m, nil
	case tickMsg:
		if m.busy != "" || m.ended {
			return m, tick()
		}
		return m, tea.Batch(tick(), func() tea.Msg {
			// An operation that just started keeps the link alive by itself.
			if !m.s.TryLock() {
				return nil
			}
			defer m.s.Unlock()
			if err := m.s.KeepAlive(); err != nil {
				return errMsg{fmt.Errorf("the Amiga stopped answering: %w", err)}
			}
			return nil
		})
	case redrawMsg:
		if m.total.Load() == 0 || m.busy == "" {
			return m, nil
		}
		return m, redraw()
	case nil:
		return m, nil
	case tea.KeyMsg:
		return m.key(msg)
	case errMsg, noteMsg, sysMsg, nodesMsg, entriesMsg, outputMsg, cdMsg, dataMsg, shareMsg, regsMsg,
		floppyMsg, eraseMsg, sessionMsg, endMsg:
		// The result of an operation.
	default:
		// Such as the input line's blinking cursor, which must not end one.
		return m, nil
	}

	m.busy = ""
	m.total.Store(0)
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	switch msg := msg.(type) {
	case errMsg:
		m.err = msg.err
	case noteMsg:
		m.note = string(msg)
		if m.tab == tabFiles {
			note := m.note
			cmd := m.load()
			m.note = note
			return m, cmd
		}
	case sysMsg:
		m.sys = msg.sys
	case nodesMsg:
		m.nodes, m.scroll = msg.nodes, 0
	case entriesMsg:
		if msg.dir != m.dir {
			m.sel = 0
		}
		m.dir, m.entries = msg.dir, msg.list
		m.sel = min(m.sel, max(len(m.entries)-1, 0))
	case outputMsg:
		text := strings.TrimRight(strings.ReplaceAll(msg.text, "\r", ""), "\n")
		if text != "" {
			m.output = append(m.output, strings.Split(text, "\n")...)
		}
		if msg.err != nil {
			m.err = msg.err
		} else if msg.rc != 0 {
			m.output = append(m.output, fmt.Sprintf("(return code %d)", msg.rc))
		}
		m.output = m.output[max(0, len(m.output)-5000):]
		m.scroll = 0
	case cdMsg:
		m.shellDir = string(msg)
	case dataMsg:
		m.addr, m.data = msg.addr, msg.data
	case shareMsg:
		m.share = msg.share
	case regsMsg:
		m.regs = msg.regs
	case floppyMsg:
		m.floppy = msg.floppy
	case eraseMsg:
		m.floppy, m.image = msg.floppy, msg.image
		return m, m.ask("erase", "")
	case sessionMsg:
		m.s = msg.s
		cmd := m.switchTo(tabMachine)
		m.note = m.s.Label + " is running on the Amiga"
		return m, cmd
	case endMsg:
		m.ended, m.note = true, string(msg)
	}
	return m, nil
}

func (m *model) switchTo(t tab) tea.Cmd {
	if m.busy != "" {
		return nil
	}
	m.tab, m.scroll, m.err, m.note = (t+tabCount)%tabCount, 0, nil, ""
	m.asking = ""
	m.input.Blur()
	if m.tab == tabShell && m.s.Agent != nil {
		return m.ask("shell", "")
	}
	return m.load()
}

func (m *model) ask(what, value string) tea.Cmd {
	m.asking = what
	m.input.SetValue(value)
	m.input.CursorEnd()
	return m.input.Focus()
}

func (m *model) key(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "ctrl+c":
		if m.busy != "" && m.cancel != nil && (m.tab == tabShell || m.total.Load() > 0) {
			m.cancel()
			return m, nil
		}
		return m, tea.Quit
	case "tab":
		return m, m.switchTo(m.tab + 1)
	case "shift+tab":
		return m, m.switchTo(m.tab - 1)
	}
	if m.asking != "" {
		return m.keyInput(k)
	}
	switch s := k.String(); s {
	case "q", "esc":
		return m, tea.Quit
	case "1", "2", "3", "4", "5", "6", "7":
		return m, m.switchTo(tab(s[0] - '1'))
	case "r":
		return m, m.load()
	case "R":
		return m, m.ask("reboot", "")
	}
	switch m.tab {
	case tabMachine:
		return m, m.keyMachine(k)
	case tabSystem:
		return m, m.keySystem(k)
	case tabFiles:
		return m, m.keyFiles(k)
	case tabMemory:
		return m, m.keyMemory(k)
	case tabDebug:
		return m, m.keyDebug(k)
	case tabFloppy:
		return m, m.keyFloppy(k)
	}
	return m, nil
}

func (m *model) keyInput(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	what := m.asking
	switch k.String() {
	case "esc":
		if what == "shell" {
			return m, tea.Quit
		}
		m.asking = ""
		return m, nil
	case "enter":
		v := strings.TrimSpace(m.input.Value())
		if m.busy != "" {
			return m, nil
		}
		m.input.SetValue("")
		if what != "shell" {
			m.asking = ""
			m.input.Blur()
		}
		if v == "" {
			return m, nil
		}
		return m, m.answer(what, v)
	}
	if what == "shell" {
		switch k.String() {
		case "up", "down":
			step := map[string]int{"up": -1, "down": 1}[k.String()]
			if p := m.histPos + step; p >= 0 && p <= len(m.history) {
				m.histPos = p
				v := ""
				if p < len(m.history) {
					v = m.history[p]
				}
				m.input.SetValue(v)
				m.input.CursorEnd()
			}
			return m, nil
		case "pgup":
			m.scroll = min(m.scroll+m.rows()/2, max(0, len(m.output)-m.rows()))
			return m, nil
		case "pgdown":
			m.scroll = max(m.scroll-m.rows()/2, 0)
			return m, nil
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	return m, cmd
}

// answer acts on a finished input line.
func (m *model) answer(what, v string) tea.Cmd {
	c := m.s.Agent
	switch what {
	case "shell":
		m.history = append(m.history, v)
		m.histPos = len(m.history)
		m.output = append(m.output, m.shellDir+"> "+v)
		m.scroll = 0
		dir := m.shellDir
		word, rest, _ := strings.Cut(v, " ")
		if strings.EqualFold(word, "cd") {
			next := agent.Join(dir, strings.Trim(strings.TrimSpace(rest), `"`))
			return m.do("changing directory", func(context.Context) tea.Msg {
				e, err := c.Stat(next)
				if err == nil && !e.Dir {
					err = fmt.Errorf("%s is not a directory", next)
				}
				if err != nil {
					return errMsg{err}
				}
				return cdMsg(next)
			})
		}
		return m.do("running, Ctrl-C interrupts", func(ctx context.Context) tea.Msg {
			var out bytes.Buffer
			rc, err := c.Run(ctx, dir, v, 16384, &out)
			return outputMsg{amiga.Latin1(out.Bytes()), rc, err}
		})
	case "address":
		a, err := strconv.ParseUint(strings.TrimPrefix(v, "$"), 16, 32)
		if err != nil {
			m.err = fmt.Errorf("%q is not a hexadecimal address", v)
			return nil
		}
		return m.readMem(uint32(a))
	case "write":
		// "ADDR BYTES", for example "C00000 4E71 4E75"
		f := strings.Fields(v)
		a, err := strconv.ParseUint(strings.TrimPrefix(f[0], "$"), 16, 32)
		digits := strings.Join(f[1:], "")
		if err != nil || len(digits) == 0 || len(digits)%2 != 0 {
			m.err = errors.New("give an address and whole bytes, for example C00000 4E71 4E75")
			return nil
		}
		b := make([]byte, len(digits)/2)
		for i := range b {
			x, err := strconv.ParseUint(digits[2*i:2*i+2], 16, 8)
			if err != nil {
				m.err = fmt.Errorf("%q is not hexadecimal", digits[2*i:2*i+2])
				return nil
			}
			b[i] = byte(x)
		}
		show, n := m.addr, m.rows()*16
		return m.do("writing", func(context.Context) tea.Msg {
			if err := m.s.WriteMem(uint32(a), b); err != nil {
				return errMsg{err}
			}
			data, err := m.s.ReadMem(show, n)
			if err != nil {
				return errMsg{err}
			}
			return dataMsg{show, data}
		})
	case "install":
		return m.do("installing amircd, up to a minute", func(context.Context) tea.Msg {
			return renewed(m.s.InstallAgent(v, nil))
		})
	case "quit":
		if !strings.EqualFold(v, "yes") {
			return nil
		}
		return m.do("ending amircd", func(context.Context) tea.Msg {
			if err := c.Quit(); err != nil {
				return errMsg{err}
			}
			return endMsg("amircd has ended on the Amiga. Press q to leave.")
		})
	case "save":
		names, err := agentbin.Save(v)
		if err != nil {
			m.err = err
		} else {
			m.err, m.note = nil, "saved "+strings.Join(names, " and ")
		}
		return nil
	case "update":
		if !strings.EqualFold(v, "yes") {
			return nil
		}
		return m.do("updating amircd, about half a minute", func(context.Context) tea.Msg {
			return renewed(m.s.UpdateAgent(nil))
		})
	case "reboot":
		if !strings.EqualFold(v, "yes") {
			return nil
		}
		return m.do("rebooting", func(context.Context) tea.Msg {
			if err := m.s.Reset(); err != nil {
				return errMsg{err}
			}
			return endMsg("The Amiga is rebooting. Press q to leave.")
		})
	case "upload":
		dst := agent.Join(m.dir, filepath.Base(v))
		return m.do("sending "+v, func(context.Context) tea.Msg {
			f, err := os.Open(v)
			if err != nil {
				return errMsg{err}
			}
			defer f.Close()
			if err := c.WriteFile(dst, f, nil); err != nil {
				return errMsg{err}
			}
			return noteMsg("sent " + dst)
		})
	case "mkdir":
		dst := agent.Join(m.dir, v)
		return m.do("creating "+dst, func(context.Context) tea.Msg {
			if err := c.Mkdir(dst); err != nil {
				return errMsg{err}
			}
			return noteMsg("created " + dst)
		})
	case "rename":
		from := m.selected()
		to := agent.Join(m.dir, v)
		return m.do("renaming", func(context.Context) tea.Msg {
			if err := c.Rename(from, to); err != nil {
				return errMsg{err}
			}
			return noteMsg("renamed to " + to)
		})
	case "delete":
		if !strings.EqualFold(v, "yes") {
			return nil
		}
		path := m.selected()
		return m.do("deleting "+path, func(context.Context) tea.Msg {
			if err := c.Delete(path); err != nil {
				return errMsg{err}
			}
			return noteMsg("deleted " + path)
		})
	case "share", "share-ro":
		if v == "~" || strings.HasPrefix(v, "~/") || strings.HasPrefix(v, `~\`) {
			if home, err := os.UserHomeDir(); err == nil {
				v = home + v[1:]
			}
		}
		return m.do("showing "+v+" on the Amiga", func(context.Context) tea.Msg {
			dir, err := filepath.Abs(v)
			if err != nil {
				return errMsg{err}
			}
			share, err := m.s.Mount(dir, "", what == "share-ro")
			if err != nil {
				return errMsg{err}
			}
			return shareMsg{share}
		})
	case "goto":
		return m.openDir(agent.Join(m.dir, v))
	case "read-rom":
		return m.readROM(v)
	case "read-adf":
		return m.readFloppy(v)
	case "write-adf":
		drive := m.drive
		return m.do("looking at the floppy", func(context.Context) tea.Msg {
			if _, err := session.LoadImage(v); err != nil {
				return errMsg{err}
			}
			f, err := c.Floppy(drive)
			if err != nil {
				return errMsg{err}
			}
			return eraseMsg{v, f}
		})
	case "erase":
		if !strings.EqualFold(v, "yes") {
			return nil
		}
		return m.writeFloppy(m.image)
	}
	return nil
}

func (m *model) selected() string {
	if m.sel >= len(m.entries) {
		return ""
	}
	return agent.Join(m.dir, m.entries[m.sel].Name)
}

func (m *model) keySystem(k tea.KeyMsg) tea.Cmd {
	switch k.String() {
	case "left", "right":
		if m.busy != "" {
			return nil
		}
		m.kind = (m.kind + map[string]int{"left": len(kinds) - 1, "right": 1}[k.String()]) % len(kinds)
		return m.load()
	case "up":
		m.scroll = max(m.scroll-1, 0)
	case "down":
		m.scroll = min(m.scroll+1, max(len(m.nodes)-m.rows()+2, 0))
	}
	return nil
}

func (m *model) keyFiles(k tea.KeyMsg) tea.Cmd {
	c := m.s.Agent
	if c == nil || m.busy != "" {
		return nil
	}
	page := m.rows() - 2
	switch k.String() {
	case "up", "k":
		m.sel = max(m.sel-1, 0)
	case "down", "j":
		m.sel = min(m.sel+1, max(len(m.entries)-1, 0))
	case "pgup":
		m.sel = max(m.sel-page, 0)
	case "pgdown":
		m.sel = min(m.sel+page, max(len(m.entries)-1, 0))
	case "backspace", "left":
		return m.openDir(agent.Join(m.dir, "/"))
	case "g":
		return m.ask("goto", "")
	case "u":
		return m.ask("upload", "")
	case "n":
		return m.ask("mkdir", "")
	case "s", "S":
		if m.share.Dir != "" {
			return m.do("taking the disk away", func(context.Context) tea.Msg {
				if err := m.s.Unmount(); err != nil {
					return errMsg{err}
				}
				return shareMsg{}
			})
		}
		return m.ask(map[string]string{"s": "share", "S": "share-ro"}[k.String()], "")
	}
	if m.sel >= len(m.entries) {
		return nil
	}
	e, path := m.entries[m.sel], m.selected()
	switch k.String() {
	case "enter", "right":
		if e.Dir {
			return m.openDir(path)
		}
	case "d":
		if e.Dir {
			m.err = errors.New("only files can be downloaded")
			return nil
		}
		return m.do(fmt.Sprintf("receiving %s, %d bytes", e.Name, e.Size), func(context.Context) tea.Msg {
			local := filepath.Base(e.Name)
			if _, err := os.Stat(local); err == nil {
				return errMsg{fmt.Errorf("%s already exists in the current directory of this computer", local)}
			}
			if err := session.Download(c, path, local, nil); err != nil {
				return errMsg{err}
			}
			return noteMsg("saved as " + local)
		})
	case "x", "delete":
		return m.ask("delete", "")
	case "m":
		return m.ask("rename", e.Name)
	}
	return nil
}

func (m *model) keyMemory(k tea.KeyMsg) tea.Cmd {
	page := uint32(m.rows() * 16)
	switch k.String() {
	case "up":
		return m.readMem(m.addr - 16)
	case "down":
		return m.readMem(m.addr + 16)
	case "pgup":
		return m.readMem(m.addr - page)
	case "pgdown", " ":
		return m.readMem(m.addr + page)
	case "g":
		return m.ask("address", "")
	case "w":
		return m.ask("write", fmt.Sprintf("%X ", m.addr))
	}
	return nil
}

func (m *model) keyMachine(k tea.KeyMsg) tea.Cmd {
	switch k.String() {
	case "i":
		if m.s.Agent != nil || m.s.Method() == "wack" {
			return m.ask("install", session.AgentPath)
		}
	case "u":
		if _, _, outdated := m.s.Outdated(); outdated {
			return m.ask("update", "")
		}
	case "x":
		if m.s.Agent != nil {
			return m.ask("quit", "")
		}
	case "s":
		return m.ask("save", ".")
	case "k":
		return m.ask("read-rom", "kick.rom")
	}
	return nil
}

func (m *model) keyDebug(k tea.KeyMsg) tea.Cmd {
	switch k.String() {
	case "c":
		d, err := m.s.Debugger()
		if err != nil {
			return nil
		}
		return m.do("resuming", func(context.Context) tea.Msg {
			if err := d.Resume(); err != nil {
				return errMsg{err}
			}
			return endMsg("The Amiga is running again. Press q to leave.")
		})
	case "i":
		if m.s.Method() != "wack" {
			return nil
		}
		return m.ask("install", session.AgentPath)
	case "e":
		c := m.s.Agent
		if c == nil {
			return nil
		}
		return m.do("entering the debugger", func(context.Context) tea.Msg {
			if err := c.SetBaud(c.Hello.BaseBaud); err != nil {
				return errMsg{err}
			}
			if err := c.EnterDebugger(); err != nil {
				return errMsg{err}
			}
			return endMsg(session.DebuggerNote(c) + " Press q, then start amirc tui again.")
		})
	}
	return nil
}

func redraw() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg { return redrawMsg{} })
}

func (m *model) progress(done, total int64) {
	m.done.Store(done)
	m.total.Store(total)
}

// copying is do for operations that report their progress.
func (m *model) copying(what string, f func(ctx context.Context) tea.Msg) tea.Cmd {
	cmd := m.do(what+", Ctrl-C stops", f)
	if cmd == nil {
		return nil
	}
	m.progress(0, agent.ImageSize)
	return tea.Batch(cmd, redraw())
}

func (m *model) readFloppy(local string) tea.Cmd {
	c, drive := m.s.Agent, m.drive
	return m.copying(fmt.Sprintf("reading DF%d:", drive), func(ctx context.Context) tea.Msg {
		if _, err := os.Stat(local); err == nil {
			return errMsg{fmt.Errorf("%s already exists", local)}
		}
		bad, err := session.ReadFloppy(ctx, c, drive, local, m.progress)
		if err != nil {
			return errMsg{err}
		}
		if len(bad) > 0 {
			return errMsg{fmt.Errorf("saved as %s, but %s", local, agent.BadSectors(bad))}
		}
		return noteMsg("saved as " + local)
	})
}

func (m *model) readROM(local string) tea.Cmd {
	return m.copying("copying the ROM", func(ctx context.Context) tea.Msg {
		if _, err := os.Stat(local); err == nil {
			return errMsg{fmt.Errorf("%s already exists", local)}
		}
		rom, intact, err := m.s.SaveROM(ctx, local, m.progress)
		if err != nil {
			return errMsg{err}
		}
		if !intact {
			return errMsg{fmt.Errorf("saved as %s, but %s", local, session.PatchedROM)}
		}
		return noteMsg(fmt.Sprintf("%s, saved as %s", rom, local))
	})
}

func (m *model) writeFloppy(local string) tea.Cmd {
	c, drive := m.s.Agent, m.drive
	m.floppy = nil
	return m.copying(fmt.Sprintf("writing DF%d:", drive), func(ctx context.Context) tea.Msg {
		image, err := session.LoadImage(local)
		if err == nil {
			err = c.WriteFloppy(ctx, drive, image, m.progress)
		}
		if err != nil {
			return errMsg{err}
		}
		return noteMsg(fmt.Sprintf("DF%d: now holds %s, read back and compared", drive, filepath.Base(local)))
	})
}

func (m *model) keyFloppy(k tea.KeyMsg) tea.Cmd {
	c := m.s.Agent
	if c == nil || m.busy != "" {
		return nil
	}
	switch k.String() {
	case "left", "right":
		m.drive = (m.drive + map[string]int{"left": 3, "right": 1}[k.String()]) % 4
		m.floppy = nil
	case "i":
		drive := m.drive
		m.floppy = nil
		return m.do("looking at the floppy", func(context.Context) tea.Msg {
			f, err := c.Floppy(drive)
			if err != nil {
				return errMsg{err}
			}
			return floppyMsg{f}
		})
	case "d":
		return m.ask("read-adf", "disk.adf")
	case "w":
		return m.ask("write-adf", "")
	}
	return nil
}

func (m *model) bar() string {
	done, total := m.done.Load(), max(m.total.Load(), 1)
	n := int(done * 40 / total)
	return fmt.Sprintf("[%s%s] %3d%%  %d of %d KB", strings.Repeat("#", n), strings.Repeat(".", 40-n), done*100/total, done/1024, total/1024)
}

func (m *model) viewFloppy() string {
	var drives []string
	for i := range 4 {
		d := fmt.Sprintf("DF%d:", i)
		if i == m.drive {
			d = heading.Render("[" + d + "]")
		}
		drives = append(drives, d)
	}
	s := strings.Join(drives, "  ") + "\n\n"
	if m.floppy != nil {
		s += "In the drive: " + m.floppy.String() + "\n\n"
	}
	if m.total.Load() > 0 {
		return s + m.bar()
	}
	return s + "Press d to copy the floppy to an ADF file on this computer, or w to write an\nADF file to the floppy, which erases it. A full disk takes some minutes."
}

const needAgent = "This needs amircd running on the Amiga; the ROM debugger cannot do it.\n\nFrom ROM-Wack, press i on the Machine page to install it. Or press s there to save the program and a boot disk image on this computer."

func (m *model) View() string {
	var tabs []string
	for i, n := range tabNames {
		st := inactive
		if tab(i) == m.tab {
			st = active
		}
		tabs = append(tabs, st.Render(fmt.Sprintf("%d %s", i+1, n)))
	}
	head := lipgloss.JoinHorizontal(lipgloss.Top, tabs...)

	var body, keys string
	switch m.tab {
	case tabMachine:
		body, keys = m.viewMachine(), "s save amircd  k ROM  r refresh  R reboot"
		if m.s.Agent != nil {
			keys = "i install  x end  " + keys
		} else if m.s.Method() == "wack" {
			keys = "i install  " + keys
		}
		if _, _, outdated := m.s.Outdated(); outdated {
			keys = "u update amircd  " + keys
		}
	case tabSystem:
		body, keys = m.viewSystem(), "←→ list  ↑↓ scroll  r refresh"
	case tabFiles:
		body, keys = m.viewFiles(), "enter open  ← up  d download  u upload  n new dir  m rename  x delete  g go to  s "+
			map[bool]string{true: "show a folder of this computer as a disk (S: read only)", false: "take the disk away"}[m.share.Dir == ""]
	case tabShell:
		body, keys = m.viewShell(), "enter run  ↑↓ history  pgup/pgdn scroll  esc quit"
	case tabMemory:
		body, keys = strings.TrimSuffix(hexdump.Dump(m.addr, m.data), "\n"), "↑↓ pgup/pgdn move  g address  w write  r refresh"
	case tabDebug:
		body, keys = m.viewDebug()
	case tabFloppy:
		body, keys = m.viewFloppy(), "←→ drive  i what is in it  d read to ADF  w write ADF"
	}
	if m.s.Agent == nil && (m.tab == tabFiles || m.tab == tabShell || m.tab == tabFloppy) {
		body, keys = needAgent, ""
	}
	lines := strings.Split(body, "\n")
	for len(lines) < m.rows() {
		lines = append(lines, "")
	}
	for i, l := range lines {
		lines[i] = lipgloss.NewStyle().MaxWidth(m.width).Render(l)
	}
	body = strings.Join(lines[:m.rows()], "\n")

	status := m.s.Method()
	switch {
	case m.asking != "" && m.busy == "":
		prompts := map[string]string{
			"shell": m.shellDir + "> ", "address": "Address (hex): ", "write": "Address and bytes (hex): ",
			"install": "Write amircd to this file on the Amiga (Esc cancels): ", "save": "Save amircd and a boot disk image in: ",
			"quit":   "End amircd? You have to start it on the Amiga to connect again. Type yes: ",
			"update": "Replace amircd on the Amiga? Type yes: ", "reboot": "Reboot the Amiga? Type yes: ", "delete": "Delete " + m.selected() + "? Type yes: ",
			"upload": "File on this computer: ", "mkdir": "New directory: ", "rename": "New name: ", "goto": "Directory: ",
			"share": "Folder of this computer: ", "share-ro": "Folder of this computer, read only: ",
			"read-rom": "Save the ROM as: ", "read-adf": "Save as: ", "write-adf": "ADF file on this computer: ",
			"erase": fmt.Sprintf("DF%d: holds %s. Erase it? Type yes: ", m.drive, m.floppy),
		}
		status = prompts[m.asking] + m.input.View()
		if m.err != nil {
			status = failed.Render(m.err.Error()) + "  " + status
		}
	case m.busy != "":
		status += "  " + m.busy + "..."
	case m.err != nil:
		status = failed.Render(m.err.Error())
	case m.note != "":
		status = m.note
	}
	cut := lipgloss.NewStyle().MaxWidth(m.width)
	return cut.Render(head) + "\n\n" + body + "\n" + cut.Render(status) + "\n" + cut.Render(faint.Render(keys+"  tab next  q quit"))
}

// renewed turns the outcome of putting a new amircd on the Amiga into a message.
func renewed(s *session.Session, err error) tea.Msg {
	if errors.Is(err, session.ErrNotInstalled) {
		return errMsg{err}
	} else if err != nil {
		return endMsg(err.Error() + ". Press q to leave.")
	}
	return sessionMsg{s}
}

func (m *model) viewMachine() string {
	if m.sys == nil {
		return ""
	}
	s := m.sys
	var sb strings.Builder
	link, place := m.s.Label, ""
	if c := m.s.Agent; c != nil {
		link += fmt.Sprintf(" at %d baud", c.Baud())
		if p := c.Hello.Path; p != "" {
			place = "runs from " + p
			if v := strings.ToLower(p); strings.HasPrefix(v, "ram disk:") || strings.HasPrefix(v, "ram:") {
				place += ", which is gone after a reboot"
			}
		}
	}
	for _, l := range [][2]string{
		{"Connected to", link},
		{"amircd", place},
		{"Kickstart", fmt.Sprintf("%s (exec %d.%d)", s.Release, s.Version, s.Revision)},
		{"Processor", s.CPU},
		{"Video", fmt.Sprintf("%d Hz", s.VBlankHz)},
		{"ExecBase", fmt.Sprintf("$%08X", s.ExecBase)},
	} {
		if l[1] == "" {
			continue
		}
		fmt.Fprintf(&sb, "%s %s\n", heading.Render(fmt.Sprintf("%-14s", l[0])), l[1])
	}
	if there, here, outdated := m.s.Outdated(); outdated {
		fmt.Fprintf(&sb, "\namircd %s on the Amiga is outdated; this program carries %s. Press u to update it.\n", there, here)
	}
	if m.total.Load() > 0 {
		sb.WriteString("\nROM " + m.bar() + "\n")
	}
	sb.WriteString("\n" + heading.Render("Memory") + "\n")
	for _, r := range s.Memory {
		size := r.Upper - r.Lower
		used := 0
		if size > 0 && r.Free <= size {
			used = int(uint64(size-r.Free) * 20 / uint64(size))
		}
		fmt.Fprintf(&sb, "$%08X-$%08X  [%s%s]  %6d KB free  %s\n", r.Lower, r.Upper,
			strings.Repeat("#", used), strings.Repeat(".", 20-used), r.Free/1024, r.Name)
	}
	return sb.String()
}

func (m *model) viewSystem() string {
	var names []string
	for i, k := range kinds {
		if i == m.kind {
			k = heading.Render("[" + k + "]")
		}
		names = append(names, k)
	}
	lines := []string{strings.Join(names, "  "), ""}
	for _, n := range m.nodes[min(m.scroll, len(m.nodes)):] {
		extra := n.State
		if n.Version != 0 {
			extra = fmt.Sprintf("%d.%d, %d users", n.Version, n.Revision, n.OpenCnt)
		}
		lines = append(lines, fmt.Sprintf("$%08X %5d  %-20s %s", n.Addr, n.Pri, extra, n.Name))
	}
	return strings.Join(lines, "\n")
}

func (m *model) viewFiles() string {
	lines := []string{heading.Render(m.dir), ""}
	if m.share.Dir != "" {
		lines[0] += faint.Render(fmt.Sprintf("   %s is the disk %s: on the Amiga", m.share.Dir, m.share.Volume))
	}
	page := max(m.rows()-2, 1)
	first := max(0, min(m.sel-page/2, len(m.entries)-page))
	for i := first; i < min(first+page, len(m.entries)); i++ {
		e := m.entries[i]
		size := strconv.Itoa(int(e.Size))
		if e.Dir {
			size = "dir"
		}
		l := fmt.Sprintf("%-32s %9s  %s  %s", e.Name, size, e.ProtString(), e.Modified.Format("2006-01-02 15:04"))
		if i == m.sel {
			l = cursor.Render(l)
		}
		lines = append(lines, l)
	}
	if len(m.entries) == 0 && m.busy == "" {
		lines = append(lines, faint.Render("empty"))
	}
	return strings.Join(lines, "\n")
}

func (m *model) viewShell() string {
	end := len(m.output) - m.scroll
	return strings.Join(m.output[max(0, end-m.rows()):end], "\n")
}

func (m *model) viewDebug() (string, string) {
	if m.s.Agent != nil {
		return "The Amiga is running normally, through amircd.\n\nPress e to stop it in the debugger that is built into its ROM.", "e enter debugger"
	}
	if m.regs == nil {
		return "", "c continue"
	}
	keys := "c continue AmigaOS  r refresh"
	if m.s.Method() == "wack" {
		keys += "  i install amircd"
	}
	return hexdump.Regs(m.regs), keys
}
