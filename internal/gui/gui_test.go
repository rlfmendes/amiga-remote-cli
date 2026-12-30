package gui

import (
	"net/http/httptest"
	"testing"

	"github.com/rlfmendes/amiga-remote-cli/internal/agentbin"
)

func TestOnlyLocalHostNames(t *testing.T) {
	h := (&Server{token: "secret"}).Handler()
	for host, want := range map[string]int{
		"127.0.0.1:1234": 200, "localhost:5678": 200, "[::1]:80": 200, "localhost": 200,
		"evil.example:1234": 403, "localhost.evil.example": 403, "127.0.0.1.evil.example:80": 403, "": 403,
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("host %q: status %d, want %d", host, w.Code, want)
		}
	}
}

func TestSaveAgentNeedsNoAmiga(t *testing.T) {
	h := (&Server{token: "secret"}).Handler()
	for name, want := range map[string]int{"amircd": len(agentbin.Program), "amircd.adf": 901120, "../go.mod": 0} {
		r := httptest.NewRequest("GET", "/api/agent?token=secret&name="+name, nil)
		r.Host = "localhost"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if (w.Code == 200) != (want > 0) || want > 0 && w.Body.Len() != want {
			t.Errorf("%s: status %d, %d bytes", name, w.Code, w.Body.Len())
		}
	}
}
