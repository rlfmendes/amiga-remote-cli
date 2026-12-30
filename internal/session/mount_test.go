package session

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMount(t *testing.T) {
	dir := t.TempDir()
	data := make([]byte, 5000)
	_, _ = rand.Read(data)
	if err := os.WriteFile(filepath.Join(dir, "big"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	s := open(t, "sim:agent")
	read := func() []byte {
		var out bytes.Buffer
		s.Lock()
		defer s.Unlock()
		rc, err := s.Agent.Run(context.Background(), "", "type Work:big", 4096, &out)
		if err != nil || rc != 0 {
			t.Fatal(rc, err, out.String())
		}
		return out.Bytes()
	}
	s.Lock()
	share, err := s.Mount(dir, "Work", false)
	s.Unlock()
	if err != nil || share.Volume != "Work" {
		t.Fatal(share, err)
	}
	// While the session's owner waits for the command, and in the background.
	if !bytes.Equal(read(), data) {
		t.Error("the Amiga read something else")
	}
	time.Sleep(3 * serveSlice)
	if !bytes.Equal(read(), data) {
		t.Error("the Amiga read something else the second time")
	}
	s.Lock()
	defer s.Unlock()
	if err := s.Unmount(); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Shared(); ok {
		t.Error("still shared")
	}
}

func TestMountNameTaken(t *testing.T) {
	s := open(t, "sim:agent")
	s.Lock()
	defer s.Unlock()
	if _, err := s.Mount(t.TempDir(), "SYS", false); err == nil || !strings.Contains(err.Error(), "already") {
		t.Error(err)
	}
	dir := filepath.Join(t.TempDir(), "Sys")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if share, err := s.Mount(dir, "", false); err != nil || share.Volume != "Sys-PC" {
		t.Error(share, err)
	}
	// Windows does not delete a folder that is still in use.
	if err := s.Unmount(); err != nil {
		t.Error(err)
	}
}

func TestMountNeedsNewAgent(t *testing.T) {
	s := open(t, "sim:agent-old")
	s.Lock()
	defer s.Unlock()
	if _, err := s.Mount(t.TempDir(), "", false); err == nil || !strings.Contains(err.Error(), "agent update") {
		t.Error(err)
	}
}
