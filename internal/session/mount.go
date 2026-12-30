package session

import (
	"errors"
	"fmt"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/disk"
)

// Share is a folder of this computer that the Amiga sees as a disk.
type Share struct {
	Dir      string `json:"dir"`
	Volume   string `json:"volume"` // without a colon
	ReadOnly bool   `json:"readOnly"`
}

// serveSlice is how long the disk keeps the session when nothing happens, and
// so how long another operation may have to wait for its turn.
const serveSlice = 40 * time.Millisecond

// Mount shows a folder as a disk on the Amiga, in place of an earlier one. An
// empty volume name means that of the folder. The caller holds the lock; the
// disk is then served in the background whenever the session is free.
func (s *Session) Mount(dir, volume string, readOnly bool) (Share, error) {
	c, err := s.NeedAgent()
	if err != nil {
		return Share{}, err
	}
	f, err := disk.Open(dir, volume, readOnly)
	if err != nil {
		return Share{}, err
	}
	err = c.Mount(f, f.Volume)
	if errors.Is(err, agent.ErrTaken) && volume == "" && len([]rune(f.Volume)) <= 27 {
		f.Volume += "-PC"
		err = c.Mount(f, f.Volume)
	}
	if err != nil {
		f.Close()
		if errors.Is(err, agent.ErrTaken) {
			err = fmt.Errorf("%s: %w; choose another", f.Volume, err)
		}
		return Share{}, err
	}
	s.share, s.serveErr = Share{dir, f.Volume, readOnly}, nil
	if !s.serving {
		s.serving = true
		go s.serve(c)
	}
	return s.share, nil
}

// Shared returns what Mount shows, if anything. The caller holds the lock.
func (s *Session) Shared() (Share, bool) {
	if s.Agent == nil || s.Agent.Mounted() == "" {
		return Share{}, false
	}
	return s.share, true
}

// Unmount takes the disk away from the Amiga. The caller holds the lock.
func (s *Session) Unmount() error {
	if s.Agent == nil {
		return nil
	}
	return s.Agent.Unmount()
}

// serve ends with the disk or the connection. After an error the owner of the
// session finds out by its own next request.
func (s *Session) serve(c *agent.Client) {
	for {
		s.Lock()
		if c.Mounted() == "" {
			s.serving = false
			s.Unlock()
			return
		}
		err := c.ServeDisk(serveSlice)
		if err != nil {
			s.serving = false
			s.serveErr = err
			s.Unlock()
			return
		}
		s.Unlock()
	}
}

// ServeError returns why the disk is no longer served, or nil. The caller holds
// the lock.
func (s *Session) ServeError() error { return s.serveErr }

// moveShare shows the folder again after the session has changed hands.
func moveShare(was Share, to *Session) {
	to.Lock()
	defer to.Unlock()
	_, _ = to.Mount(was.Dir, was.Volume, was.ReadOnly)
}
