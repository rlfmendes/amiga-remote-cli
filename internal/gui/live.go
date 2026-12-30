package gui

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
	"github.com/rlfmendes/amiga-remote-cli/internal/session"
)

// desk is the live screen of one connection, shared by all windows showing it.
type desk struct {
	c    *session.Session
	wake chan struct{} // input is waiting

	mu       sync.Mutex // guards the fields below
	view     agent.View
	problem  string // why there is no picture
	viewers  map[*viewer]bool
	controls agent.Controls
	events   []agent.InputEvent
	touched  time.Time // when the last input came
	running  bool      // run is at work
	ended    bool      // the connection is gone

	known, able bool // whether amircd can do this; guarded by the session's lock
	fresh       bool // start again from an empty picture; only for run
}

// viewer is one browser window. It remembers what changed since it was last
// sent something, so a slow one skips states instead of falling behind.
type viewer struct {
	dirty []bool // by row
	news  chan struct{}
}

func (v *viewer) poke() {
	select {
	case v.news <- struct{}{}:
	default:
	}
}

// deskOf returns the live screen of c, which must be the current connection.
func (s *Server) deskOf(c *session.Session) *desk {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.desk == nil || s.desk.c != c {
		s.desk = &desk{c: c, wake: make(chan struct{}, 1), viewers: map[*viewer]bool{}}
	}
	return s.desk
}

// Replies are kept short while somebody works, because input has to wait for
// the reply under way: 384 bytes take a tenth of a second at 38400 baud.
const longReply, shortReply = 1024, 384

func (d *desk) start(s *Server) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.running && !d.ended {
		d.running = true
		go d.run(s)
	}
}

// run follows the screen while somebody watches. In between, amircd and the view
// both keep the last picture, so that only what changed is sent later on.
func (d *desk) run(s *Server) {
	var quiet time.Time // since when nothing has changed
	changed := false
	for {
		d.mu.Lock()
		watched := len(d.viewers) > 0
		if !watched {
			d.events = append(d.events, d.controls.Release()...)
		}
		// Look at the screen in between when much is waiting.
		evs := d.events[:min(len(d.events), agent.InputBatch)]
		d.events = d.events[len(evs):]
		busy := time.Since(d.touched) < 1500*time.Millisecond
		if !watched && len(evs) == 0 {
			d.running = false
			d.mu.Unlock()
			return
		}
		d.mu.Unlock()

		size := longReply
		if busy {
			size = shortReply
		}
		d.c.Lock()
		if now, err := s.current(); err != nil || now != d.c {
			d.c.Unlock()
			d.end()
			return
		}
		start := time.Now()
		var err error
		var b []byte
		if len(evs) > 0 {
			err = d.c.Agent.Input(evs...)
		}
		if err == nil && watched {
			b, err = d.c.Agent.ReadView(d.fresh, size)
		}
		took := time.Since(start)
		var status agent.Status
		lost := err != nil && !errors.As(err, &status)
		if lost {
			s.drop(d.c, "The Amiga stopped answering.")
		}
		d.c.Unlock()
		if lost {
			d.end()
			return
		}
		if !watched && err == nil {
			continue
		}

		var ch agent.ViewChange
		if err == nil {
			ch, err = d.apply(b)
		}
		d.fresh = err != nil
		if err != nil {
			d.fail(err.Error())
			d.pause(time.Second)
			continue
		}
		if ch.From < ch.To || ch.Layout || ch.Colors {
			changed = true
		}
		if ch.Share < 1 || changed {
			if ch.Share == 1 {
				changed = false
			}
			quiet = time.Now()
			continue
		}
		// Looking for changes costs a 68000 some 50 ms, so leave it most of its
		// time when there are none.
		switch idle := time.Since(quiet); {
		case busy:
			d.pause(max(took, 20*time.Millisecond))
		case idle < 15*time.Second:
			d.pause(min(max(3*took, 80*time.Millisecond), time.Second))
		default:
			d.pause(min(max(6*took, 300*time.Millisecond), time.Second))
		}
	}
}

// letGo sends the last input and releases what is held down, so that the Amiga
// is not left with a pressed button. The session must be locked.
func (d *desk) letGo() {
	d.mu.Lock()
	evs := append(d.events, d.controls.Release()...)
	d.events = nil
	d.mu.Unlock()
	if len(evs) > 0 {
		_ = d.c.Agent.Input(evs...)
	}
}

// pause waits, but not when there is input to send.
func (d *desk) pause(t time.Duration) {
	select {
	case <-d.wake:
	case <-time.After(t):
	}
}

func (d *desk) apply(b []byte) (agent.ViewChange, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	x, y := d.view.PointerX, d.view.PointerY
	ch, err := d.view.Apply(b)
	if err != nil {
		return ch, err
	}
	from, to := ch.From, ch.To
	if ch.Layout || ch.Colors {
		from, to = 0, d.view.Height
	}
	news := from < to || d.problem != "" || x != d.view.PointerX || y != d.view.PointerY
	d.problem = ""
	for v := range d.viewers {
		if len(v.dirty) != d.view.Height {
			v.dirty = make([]bool, d.view.Height)
		}
		for i := from; i < to; i++ {
			v.dirty[i] = true
		}
		if news {
			v.poke()
		}
	}
	return ch, nil
}

func (d *desk) fail(why string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.problem = why
	for v := range d.viewers {
		v.poke()
	}
}

func (d *desk) end() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ended = true
	for v := range d.viewers {
		v.poke()
	}
}

// update is the head of what the browser receives; the pixels of the rows follow.
type update struct {
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	ScaleX  int    `json:"scaleX"`
	ScaleY  int    `json:"scaleY"`
	Colours int    `json:"colours"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
	Problem string `json:"problem,omitempty"`
	// Rows holds the first row and the number of rows of each changed band.
	Rows [][2]int `json:"rows"`
}

// next collects what v has not seen yet. ok is false after the last update.
func (d *desk) next(v *viewer) (head update, pixels []byte, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p := &d.view
	head = update{Width: p.Width, Height: p.Height, X: p.PointerX, Y: p.PointerY, Problem: d.problem, Rows: [][2]int{}}
	head.ScaleX, head.ScaleY = amiga.PixelScale(p.Modes)
	head.Colours = 1 << p.Depth
	for y, dirty := range v.dirty {
		if !dirty || y >= p.Height {
			continue
		}
		v.dirty[y] = false
		if n := len(head.Rows); n > 0 && head.Rows[n-1][0]+head.Rows[n-1][1] == y {
			head.Rows[n-1][1]++
		} else {
			head.Rows = append(head.Rows, [2]int{y, 1})
		}
		pixels = p.AppendRow(pixels, y)
	}
	return head, pixels, !d.ended
}

// live streams the screen until the browser goes away: per update the length of
// the head, the head as JSON, the length of the pixels, and the pixels.
func (s *Server) live(w http.ResponseWriter, r *http.Request) (any, error) {
	var d *desk
	if _, err := locked(s, func(c *session.Session, _ http.ResponseWriter, _ *http.Request) (any, error) {
		a, err := c.NeedAgent()
		if err != nil {
			return nil, err
		}
		d = s.deskOf(c)
		if !d.known {
			d.known, d.able = true, a.CanView()
		}
		if !d.able {
			w.Header().Set("X-Too-Old", "1") // the page then shows single pictures
			return nil, errors.New("this version of amircd cannot show the screen live; update it first")
		}
		return nil, nil
	})(w, r); err != nil {
		return nil, err
	}

	v := &viewer{news: make(chan struct{}, 1)}
	d.mu.Lock()
	d.viewers[v] = true
	v.dirty = slices.Repeat([]bool{true}, d.view.Height)
	v.poke()
	d.mu.Unlock()
	d.start(s)
	defer func() {
		d.mu.Lock()
		delete(d.viewers, v)
		d.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	out := http.NewResponseController(w)
	for {
		select {
		case <-r.Context().Done():
			return nil, nil
		case <-v.news:
		}
		head, pixels, more := d.next(v)
		if !more {
			return nil, nil
		}
		j, err := json.Marshal(head)
		if err != nil {
			return nil, err
		}
		msg := binary.BigEndian.AppendUint32(nil, uint32(len(j)))
		msg = append(msg, j...)
		msg = binary.BigEndian.AppendUint32(msg, uint32(len(pixels)))
		if _, err := w.Write(append(msg, pixels...)); err != nil {
			return nil, nil
		}
		if err := out.Flush(); err != nil {
			return nil, nil
		}
	}
}

// input takes what the user did with keyboard and mouse.
func (s *Server) input(_ http.ResponseWriter, r *http.Request) (any, error) {
	var q struct {
		Events []struct {
			Kind string // move, button, key or release
			X, Y int
			Name string // of the button, or the place of the key
			Down bool
			Caps bool // Caps Lock is on
		}
	}
	if err := decode(r, &q); err != nil {
		return nil, err
	}
	c, err := s.current()
	if err != nil {
		return nil, err
	}
	if _, err := c.NeedAgent(); err != nil {
		return nil, err
	}
	d := s.deskOf(c)
	d.mu.Lock()
	for _, e := range q.Events {
		var evs []agent.InputEvent
		switch e.Kind {
		case "move":
			evs = []agent.InputEvent{d.controls.Move(e.X, e.Y)}
			// Only the latest of several moves in a row matters.
			if n := len(d.events); n > 0 && d.events[n-1].Class == evs[0].Class {
				d.events = d.events[:n-1]
			}
		case "button":
			evs, err = d.controls.Button(e.Name, e.Down)
		case "key":
			evs = d.controls.Key(e.Name, e.Down, e.Caps)
		case "release":
			evs = d.controls.Release()
		default:
			err = errors.New("unknown kind of input")
		}
		if err != nil {
			break
		}
		d.events = append(d.events, evs...)
	}
	d.touched = time.Now()
	d.mu.Unlock()
	if err != nil {
		return nil, err
	}
	d.start(s)
	select {
	case d.wake <- struct{}{}:
	default:
	}
	return ok, nil
}
