package gui

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/session"
)

func start(t *testing.T, port string) (*Server, func(method, path, body string) *http.Response) {
	t.Helper()
	c, err := session.Open(session.Config{Port: port, Baud: 9600})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{token: "secret", s: c}
	h := httptest.NewServer(s.Handler())
	t.Cleanup(func() { s.disconnect(); h.CloseClientConnections(); h.Close() })
	return s, func(method, path, body string) *http.Response {
		t.Helper()
		r, _ := http.NewRequest(method, h.URL+path, strings.NewReader(body))
		r.Header.Set("X-Token", "secret")
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
}

func readUpdate(t *testing.T, r io.Reader) (update, []byte) {
	t.Helper()
	var u update
	block := func() []byte {
		var n uint32
		if err := binary.Read(r, binary.BigEndian, &n); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(r, b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	if err := json.Unmarshal(block(), &u); err != nil {
		t.Fatal(err)
	}
	return u, block()
}

func TestLive(t *testing.T) {
	s, call := start(t, "sim:agent")
	r := call("GET", "/api/live", "")
	defer r.Body.Close()
	rows := 0
	for rows < 200 {
		u, pixels := readUpdate(t, r.Body)
		n := 0
		for _, band := range u.Rows {
			n += band[1]
		}
		if len(pixels) != 4*n*u.Width {
			t.Fatalf("%d bytes for %d rows of %d pixels", len(pixels), n, u.Width)
		}
		rows += n
	}
	if in := call("POST", "/api/input", `{"Events":[{"Kind":"button","Name":"left","Down":true},{"Kind":"move","X":1,"Y":1},{"Kind":"move","X":70,"Y":80}]}`); in.StatusCode != 200 {
		t.Fatal(in.Status)
	}
	for u := (update{}); u.X != 70 || u.Y != 80; {
		u, _ = readUpdate(t, r.Body)
	}
	// Leaving lets go of the button and ends the polling.
	r.Body.Close()
	for i := 0; ; i++ {
		s.desk.mu.Lock()
		running, held := s.desk.running, len(s.desk.controls.Release())
		s.desk.mu.Unlock()
		if !running && held == 0 {
			break
		}
		if i == 100 {
			t.Fatal("still watching")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestLiveNeedsANewAmircd(t *testing.T) {
	_, call := start(t, "sim:agent-old")
	if r := call("GET", "/api/live", ""); r.StatusCode == 200 || r.Header.Get("X-Too-Old") == "" {
		t.Fatal(r.Status)
	}
}
