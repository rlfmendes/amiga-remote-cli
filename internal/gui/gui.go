// Package gui serves the graphical interface to a browser on this computer.
package gui

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/agentbin"
	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/hexdump"
	"github.com/rlfmendes/amiga-remote-cli/internal/link"
	"github.com/rlfmendes/amiga-remote-cli/internal/session"
)

//go:embed web
var web embed.FS

// Server holds the one connection all browser windows share.
type Server struct {
	token string

	mu        sync.Mutex // guards the fields below, not the connection
	cfg       session.Config
	s         *session.Session
	lost      string
	desk      *desk // the live screen of s, once somebody has looked
	interrupt context.CancelFunc
	copy      *floppyCopy // the last one, running or not
}

// Run serves the interface until ctx ends.
func Run(ctx context.Context, cfg session.Config, openBrowser bool, out io.Writer) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	raw := make([]byte, 18)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	srv := &Server{token: base64.RawURLEncoding.EncodeToString(raw), cfg: cfg}
	addr := "http://" + ln.Addr().String() + "/#" + srv.token
	fmt.Fprintf(out, "The interface is at %s\nEnd it with Ctrl-C.\n", addr)
	if openBrowser {
		if err := browse(addr); err != nil {
			fmt.Fprintln(out, "Could not start a browser; open the address yourself.")
		}
	}
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go srv.keepAlive(ctx)
	go func() { <-ctx.Done(); hs.Close() }()
	err = hs.Serve(ln)
	srv.disconnect()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func browse(addr string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", addr).Start()
	case "darwin":
		return exec.Command("open", addr).Start()
	}
	// VS Code's terminal sets this in a container, to open the browser outside.
	if b := os.Getenv("BROWSER"); b != "" && exec.Command(b, addr).Start() == nil {
		return nil
	}
	return exec.Command("xdg-open", addr).Start()
}

func (s *Server) keepAlive(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
		s.mu.Lock()
		c := s.s
		s.mu.Unlock()
		if c == nil || !c.TryLock() {
			continue
		}
		if err := c.KeepAlive(); err != nil {
			s.drop(c, "The Amiga stopped answering.")
		}
		c.Unlock()
	}
}

// drop forgets a connection that has ended. The caller holds its lock.
func (s *Server) drop(c *session.Session, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.s == c {
		s.s, s.lost = nil, why
		c.Close()
	}
}

// renew puts the session that install returns in the place of c.
func (s *Server) renew(c *session.Session, install func() (*session.Session, error)) error {
	next, err := install()
	if err != nil {
		if !errors.Is(err, session.ErrNotInstalled) {
			s.drop(c, err.Error())
		}
		return err
	}
	s.mu.Lock()
	current := s.s == c
	if current {
		s.s = next
	}
	s.mu.Unlock()
	if !current { // disconnected in the meantime
		next.Close()
		return errNotConnected
	}
	return nil
}

func (s *Server) disconnect() {
	s.mu.Lock()
	c, d := s.s, s.desk
	s.s = nil
	if s.interrupt != nil {
		s.interrupt()
	}
	s.mu.Unlock()
	if c != nil {
		c.Lock()
		defer c.Unlock()
		if d != nil && d.c == c {
			d.letGo()
		}
		c.Close()
	}
}

// Handler serves the page and its API.
func (s *Server) Handler() http.Handler {
	files, _ := fs.Sub(web, "web")
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	api := func(pattern string, f func(w http.ResponseWriter, r *http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			// Other web sites must not reach the Amiga through the browser.
			given := r.Header.Get("X-Token")
			if given == "" && r.Method == http.MethodGet {
				given = r.URL.Query().Get("token")
			}
			if subtle.ConstantTimeCompare([]byte(given), []byte(s.token)) != 1 {
				http.Error(w, "open the address that amirc printed", http.StatusForbidden)
				return
			}
			v, err := f(w, r)
			w.Header().Set("Cache-Control", "no-store")
			if err != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			} else if v != nil {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(v)
			}
		})
	}
	api("GET /api/state", s.state)
	api("GET /api/ports", func(http.ResponseWriter, *http.Request) (any, error) {
		p, err := link.List()
		return map[string]any{"ports": p}, err
	})
	api("POST /api/connect", s.connect)
	api("POST /api/disconnect", func(http.ResponseWriter, *http.Request) (any, error) { s.disconnect(); return ok, nil })
	api("GET /api/agent", saveAgent)
	api("GET /api/system", locked(s, func(c *session.Session, _ http.ResponseWriter, _ *http.Request) (any, error) {
		return amiga.ReadSystem(c)
	}))
	api("GET /api/list", locked(s, func(c *session.Session, _ http.ResponseWriter, r *http.Request) (any, error) {
		return amiga.ReadList(c, r.URL.Query().Get("kind"))
	}))
	api("GET /api/mem", locked(s, readMem))
	api("POST /api/mem", locked(s, writeMem))
	api("GET /api/screen", locked(s, screen))
	api("GET /api/rom", locked(s, rom))
	api("GET /api/live", s.live)
	api("POST /api/input", s.input)
	api("GET /api/files", locked(s, listFiles))
	api("GET /api/download", locked(s, download))
	api("POST /api/upload", locked(s, upload))
	api("POST /api/file", locked(s, fileOp))
	api("GET /api/mount", locked(s, mounted))
	api("POST /api/mount", locked(s, mount))
	api("POST /api/run", s.run)
	api("POST /api/interrupt", func(http.ResponseWriter, *http.Request) (any, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.interrupt != nil {
			s.interrupt()
		}
		return ok, nil
	})
	api("GET /api/regs", locked(s, func(c *session.Session, _ http.ResponseWriter, _ *http.Request) (any, error) {
		d, err := c.Debugger()
		if err != nil {
			return nil, err
		}
		r, err := d.Regs()
		if err != nil {
			return nil, err
		}
		return map[string]string{"text": hexdump.Regs(r)}, nil
	}))
	api("POST /api/machine", s.machine)
	api("GET /api/floppy", locked(s, floppyInfo))
	api("POST /api/floppy", s.startCopy)
	api("GET /api/floppy/progress", s.copyProgress)
	api("GET /api/floppy/image", s.copiedImage)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Refuse foreign host names that resolve to this computer. The port may
		// differ: VS Code forwards it from a container under another one.
		if !isLocal(r.Host) {
			http.Error(w, "unknown host", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob:; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

func isLocal(host string) bool {
	u := url.URL{Host: host}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

var ok = map[string]bool{"ok": true}

var errNotConnected = errors.New("not connected to an Amiga")

func (s *Server) current() (*session.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.s == nil {
		return nil, errNotConnected
	}
	return s.s, nil
}

type handler func(c *session.Session, w http.ResponseWriter, r *http.Request) (any, error)

func locked(s *Server, f handler) func(http.ResponseWriter, *http.Request) (any, error) {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		c, err := s.current()
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		copying := s.copy != nil && !s.copy.Ended
		s.mu.Unlock()
		if copying { // for minutes, which is too long to wait
			return nil, errors.New("a floppy is being copied; wait for it, or stop it on the Floppy page")
		}
		c.Lock()
		defer c.Unlock()
		// The connection may have ended while this request was waiting.
		if now, err := s.current(); err != nil || now != c {
			return nil, errNotConnected
		}
		return f(c, w, r)
	}
}

func (s *Server) state(http.ResponseWriter, *http.Request) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := map[string]any{"connected": s.s != nil, "port": s.cfg.Port, "method": s.cfg.Method, "baud": s.cfg.Baud, "fast": s.cfg.Fast, "lost": s.lost,
		"newest": agentbin.Version(), "place": session.AgentPath}
	if s.s != nil {
		st["active"] = s.s.Method()
		st["detail"] = s.s.Label
		if a := s.s.Agent; a != nil {
			st["version"], st["path"] = a.Hello.Version, a.Hello.Path
		}
		if there, _, outdated := s.s.Outdated(); outdated {
			st["outdated"] = there
		}
	}
	return st, nil
}

func decode(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

func (s *Server) connect(_ http.ResponseWriter, r *http.Request) (any, error) {
	var q struct {
		Port, Method string
		Baud, Fast   int
		Crash        bool
	}
	if err := decode(r, &q); err != nil {
		return nil, err
	}
	s.disconnect()
	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	cfg.Port, cfg.Method, cfg.Baud, cfg.Fast, cfg.Crash = q.Port, q.Method, q.Baud, q.Fast, q.Crash
	if cfg.Baud < 300 {
		return nil, errors.New("the rate must be at least 300 baud")
	}
	c, err := session.Open(cfg)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	old := s.s
	s.s, s.cfg, s.lost = c, cfg, ""
	s.mu.Unlock()
	if old != nil { // two windows connected at once
		old.Lock()
		defer old.Unlock()
		old.Close()
	}
	return ok, nil
}

func parseAddr(v string) (uint32, error) {
	a, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(v), "$"), "0x"), 16, 32)
	if err != nil {
		return 0, fmt.Errorf("%q is not a hexadecimal address", v)
	}
	return uint32(a), nil
}

func readMem(c *session.Session, _ http.ResponseWriter, r *http.Request) (any, error) {
	a, err := parseAddr(r.URL.Query().Get("addr"))
	if err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(r.URL.Query().Get("len"))
	if err != nil || n < 1 || n > 65536 {
		return nil, errors.New("the length must be from 1 to 65536")
	}
	a &^= 15
	b, err := c.ReadMem(a, n)
	if err != nil {
		return nil, err
	}
	return map[string]any{"addr": a, "text": hexdump.Dump(a, b)}, nil
}

func writeMem(c *session.Session, _ http.ResponseWriter, r *http.Request) (any, error) {
	var q struct{ Addr, Hex string }
	if err := decode(r, &q); err != nil {
		return nil, err
	}
	a, err := parseAddr(q.Addr)
	if err != nil {
		return nil, err
	}
	b, err := hex.DecodeString(strings.Join(strings.Fields(q.Hex), ""))
	if err != nil || len(b) == 0 {
		return nil, errors.New("give whole bytes in hexadecimal, for example 4E71 4E75")
	}
	return ok, c.WriteMem(a, b)
}

func screen(c *session.Session, w http.ResponseWriter, _ *http.Request) (any, error) {
	pic, title, err := c.Capture(nil)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, pic.Image()); err != nil {
		return nil, err
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Screen", url.PathEscape(fmt.Sprintf("%s, %d x %d, %d colours", title, pic.Width, pic.Height, 1<<pic.Depth)))
	sx, sy := amiga.PixelScale(pic.Modes)
	w.Header().Set("X-Pixel-Scale", fmt.Sprintf("%d %d", sx, sy))
	_, err = w.Write(buf.Bytes())
	return nil, err
}

// rom sends the ROM as it arrives from the Amiga, which takes minutes, so that
// the browser shows the progress of a download.
func rom(c *session.Session, w http.ResponseWriter, r *http.Request) (any, error) {
	k, err := amiga.FindROM(c)
	if err != nil {
		return nil, err
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(k.Size))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"kickstart-%d.%d.rom\"", k.Version, k.Revision))
	w.Header().Set("Cache-Control", "no-store")
	flush := http.NewResponseController(w)
	if _, err := k.Copy(r.Context(), c, w, func(int64, int64) { _ = flush.Flush() }); err != nil {
		panic(http.ErrAbortHandler) // so that the browser reports a failed download
	}
	return nil, nil
}

func listFiles(c *session.Session, _ http.ResponseWriter, r *http.Request) (any, error) {
	a, err := c.NeedAgent()
	if err != nil {
		return nil, err
	}
	dir := r.URL.Query().Get("dir")
	if dir == "" {
		v, err := a.Volumes()
		return map[string]any{"volumes": v}, err
	}
	dir = agent.Join(dir, r.URL.Query().Get("open"))
	list, err := a.List(dir)
	if list == nil {
		list = []amiga.Entry{}
	}
	return map[string]any{"dir": dir, "entries": list}, err
}

// saveAgent hands out amircd or its boot disk. It needs no Amiga.
func saveAgent(w http.ResponseWriter, r *http.Request) (any, error) {
	files, err := agentbin.Files()
	if err != nil {
		return nil, err
	}
	name := r.URL.Query().Get("name")
	data := files[name]
	if data == nil {
		return nil, errors.New("there is no such file")
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	_, err = w.Write(data)
	return nil, err
}

func download(c *session.Session, w http.ResponseWriter, r *http.Request) (any, error) {
	a, err := c.NeedAgent()
	if err != nil {
		return nil, err
	}
	p := r.URL.Query().Get("path")
	var buf bytes.Buffer
	if err := a.ReadFile(p, &buf, nil); err != nil {
		return nil, err
	}
	name := p[strings.LastIndexAny(p, ":/")+1:]
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
	_, err = w.Write(buf.Bytes())
	return nil, err
}

func upload(c *session.Session, _ http.ResponseWriter, r *http.Request) (any, error) {
	a, err := c.NeedAgent()
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	return ok, a.WriteFile(agent.Join(q.Get("dir"), filepath.Base(q.Get("name"))), r.Body, nil)
}

func fileOp(c *session.Session, _ http.ResponseWriter, r *http.Request) (any, error) {
	a, err := c.NeedAgent()
	if err != nil {
		return nil, err
	}
	var q struct{ Op, Dir, Name, To string }
	if err := decode(r, &q); err != nil {
		return nil, err
	}
	if q.Name == "" {
		return nil, errors.New("a name is needed")
	}
	p := agent.Join(q.Dir, q.Name)
	switch q.Op {
	case "delete":
		return ok, a.Delete(p)
	case "mkdir":
		return ok, a.Mkdir(p)
	case "rename":
		if q.To == "" {
			return nil, errors.New("a new name is needed")
		}
		return ok, a.Rename(p, agent.Join(q.Dir, q.To))
	}
	return nil, errors.New("unknown operation")
}

// mounted tells which folder of this computer the Amiga sees as a disk.
func mounted(c *session.Session, _ http.ResponseWriter, _ *http.Request) (any, error) {
	if share, ok := c.Shared(); ok {
		return share, nil
	}
	return session.Share{}, nil
}

// mount shows a folder, or none when the name of the folder is empty.
func mount(c *session.Session, _ http.ResponseWriter, r *http.Request) (any, error) {
	var q struct {
		Dir, Name string
		ReadOnly  bool
	}
	if err := decode(r, &q); err != nil {
		return nil, err
	}
	if q.Dir == "" {
		return session.Share{}, c.Unmount()
	}
	if !filepath.IsAbs(q.Dir) {
		return nil, errors.New("give the full path of the folder")
	}
	return c.Mount(filepath.Clean(q.Dir), q.Name, q.ReadOnly)
}

func (s *Server) run(w http.ResponseWriter, r *http.Request) (any, error) {
	var q struct{ Dir, Command string }
	if err := decode(r, &q); err != nil {
		return nil, err
	}
	return locked(s, func(c *session.Session, _ http.ResponseWriter, _ *http.Request) (any, error) {
		a, err := c.NeedAgent()
		if err != nil {
			return nil, err
		}
		if word, rest, _ := strings.Cut(strings.TrimSpace(q.Command), " "); strings.EqualFold(word, "cd") {
			dir := agent.Join(q.Dir, strings.Trim(strings.TrimSpace(rest), `"`))
			e, err := a.Stat(dir)
			if err == nil && !e.Dir {
				err = fmt.Errorf("%s is not a directory", dir)
			}
			return map[string]any{"dir": dir}, err
		}
		ctx, cancel := context.WithCancel(context.Background())
		s.mu.Lock()
		s.interrupt = cancel
		s.mu.Unlock()
		defer func() {
			cancel()
			s.mu.Lock()
			s.interrupt = nil
			s.mu.Unlock()
		}()
		var out bytes.Buffer
		rc, err := a.Run(ctx, q.Dir, q.Command, 16384, &out)
		if err != nil && !errors.Is(err, agent.ErrInterrupted) {
			return nil, err
		}
		return map[string]any{"dir": q.Dir, "output": amiga.Latin1(out.Bytes()), "rc": rc, "interrupted": err != nil}, nil
	})(w, r)
}

func (s *Server) machine(w http.ResponseWriter, r *http.Request) (any, error) {
	var q struct{ Op, Path string }
	if err := decode(r, &q); err != nil {
		return nil, err
	}
	return locked(s, func(c *session.Session, _ http.ResponseWriter, _ *http.Request) (any, error) {
		var err error
		var why string
		switch q.Op {
		case "reboot":
			err, why = c.Reset(), "The Amiga is rebooting."
		case "resume":
			var d amiga.Debugger
			if d, err = c.Debugger(); err == nil {
				err, why = d.Resume(), "The Amiga is running again."
			}
		case "install":
			err = s.renew(c, func() (*session.Session, error) { return c.InstallAgent(strings.TrimSpace(q.Path), nil) })
			return ok, err
		case "update":
			err = s.renew(c, func() (*session.Session, error) { return c.UpdateAgent(nil) })
			return ok, err
		case "quit":
			var a *agent.Client
			if a, err = c.NeedAgent(); err == nil {
				err, why = a.Quit(), "amircd has ended. Start it on the Amiga to connect again."
			}
		case "debug":
			var a *agent.Client
			if a, err = c.NeedAgent(); err == nil {
				if err = a.SetBaud(a.Hello.BaseBaud); err == nil {
					err, why = a.EnterDebugger(), session.DebuggerNote(a)+" Connect again to reach it."
				}
			}
		default:
			err = errors.New("unknown operation")
		}
		if err == nil {
			s.drop(c, why)
		}
		return ok, err
	})(w, r)
}
