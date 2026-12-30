package gui

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/agentbin"
	"github.com/rlfmendes/amiga-remote-cli/internal/session"
)

func TestFloppyCopies(t *testing.T) {
	c, err := session.Open(session.Config{Port: "sim:agent", Baud: 9600})
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{token: "t", s: c}
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()
	defer srv.disconnect()

	call := func(method, path string, body []byte) (int, []byte) {
		t.Helper()
		r, _ := http.NewRequest(method, hs.URL+"/api/"+path, bytes.NewReader(body))
		r.Header.Set("X-Token", "t")
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	wait := func() (p floppyCopy) {
		t.Helper()
		for range 600 {
			_, b := call("GET", "floppy/progress", nil)
			if err := json.Unmarshal(b, &p); err != nil {
				t.Fatal(err)
			}
			if p.Ended {
				return p
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("the copy does not end")
		return p
	}

	if code, b := call("GET", "floppy?drive=DF0:", nil); code != 200 || !bytes.Contains(b, []byte("amircd")) {
		t.Fatal(code, string(b))
	}
	if code, _ := call("POST", "floppy?op=write&drive=DF0:", []byte("short")); code == 200 {
		t.Error("a file that is no image was accepted")
	}
	image := bytes.Repeat([]byte("Amiga floppy    "), agent.ImageSize/16)
	if code, b := call("POST", "floppy?op=write&drive=DF0:", image); code != 200 {
		t.Fatal(string(b))
	}
	if p := wait(); p.Error != "" || p.Done != agent.ImageSize {
		t.Fatalf("%+v", p)
	}
	if code, b := call("POST", "floppy?op=read&drive=DF0:", nil); code != 200 {
		t.Fatal(string(b))
	}
	if p := wait(); p.Error != "" || p.Warning != "" {
		t.Fatalf("%+v", p)
	}
	if _, b := call("GET", "floppy/image", nil); !bytes.Equal(b, image) {
		t.Error("the image differs from the floppy")
	}
	if disk, _ := agentbin.Disk(); bytes.Equal(disk, image) {
		t.Error("the test wrote what was already there")
	}
}
