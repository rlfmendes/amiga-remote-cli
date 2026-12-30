package gui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rlfmendes/amiga-remote-cli/internal/session"
)

func TestROMDownload(t *testing.T) {
	c, err := session.Open(session.Config{Port: "sim:agent", Baud: 9600})
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{token: "t", s: c}
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()
	defer srv.disconnect()
	r, err := http.Get(hs.URL + "/api/rom?token=t")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil || len(b) != 512<<10 || r.Header.Get("Content-Disposition") != `attachment; filename="kickstart-40.68.rom"` {
		t.Error(len(b), r.Header, err)
	}
}
