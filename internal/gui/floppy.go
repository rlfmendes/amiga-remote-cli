package gui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/session"
)

// floppyCopy runs apart from the request that starts it, because browsers give
// up on answers that take minutes. Server.mu guards it.
type floppyCopy struct {
	Writing bool   `json:"writing"`
	Drive   int    `json:"drive"`
	Done    int64  `json:"done"`
	Total   int64  `json:"total"`
	Ended   bool   `json:"ended"`
	Error   string `json:"error,omitempty"`
	Warning string `json:"warning,omitempty"`
	image   []byte
}

func floppyInfo(c *session.Session, _ http.ResponseWriter, r *http.Request) (any, error) {
	a, err := c.NeedAgent()
	if err != nil {
		return nil, err
	}
	drive, err := agent.ParseDrive(r.URL.Query().Get("drive"))
	if err != nil {
		return nil, err
	}
	f, err := a.Floppy(drive)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": f.String()}, nil
}

// startCopy writes the image in the request to the floppy, or without one
// reads the floppy.
func (s *Server) startCopy(w http.ResponseWriter, r *http.Request) (any, error) {
	drive, err := agent.ParseDrive(r.URL.Query().Get("drive"))
	if err != nil {
		return nil, err
	}
	writing := r.URL.Query().Get("op") == "write"
	var image []byte
	if writing {
		if image, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20)); err != nil {
			return nil, err
		}
		if err := agent.CheckImageSize(int64(len(image))); err != nil {
			return nil, err
		}
	}
	c, err := s.current()
	if err != nil {
		return nil, err
	}
	a, err := c.NeedAgent()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	job := &floppyCopy{Writing: writing, Drive: drive, Total: agent.ImageSize}
	s.mu.Lock()
	busy := s.interrupt != nil
	if !busy {
		s.copy, s.interrupt = job, cancel
	}
	s.mu.Unlock()
	if busy {
		cancel()
		return nil, errors.New("the Amiga is still busy with a command or a floppy")
	}
	go func() {
		defer cancel()
		warning := ""
		var out bytes.Buffer
		c.Lock()
		err := errNotConnected
		if now, _ := s.current(); now == c {
			prog := func(done, total int64) {
				s.mu.Lock()
				job.Done, job.Total = done, total
				s.mu.Unlock()
			}
			if writing {
				err = a.WriteFloppy(ctx, drive, image, prog)
			} else {
				var bad []int
				if bad, err = a.ReadFloppy(ctx, drive, &out, prog); len(bad) > 0 {
					warning = agent.BadSectors(bad)
				}
			}
		}
		c.Unlock()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.interrupt = nil
		job.Ended = true
		if err != nil {
			job.Error = err.Error()
			return
		}
		job.Warning, job.image = warning, out.Bytes()
	}()
	return ok, nil
}

func (s *Server) copyProgress(http.ResponseWriter, *http.Request) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.copy == nil {
		return map[string]any{"ended": true}, nil
	}
	return *s.copy, nil
}

func (s *Server) copiedImage(w http.ResponseWriter, _ *http.Request) (any, error) {
	s.mu.Lock()
	job := s.copy
	s.mu.Unlock()
	if job == nil || len(job.image) == 0 {
		return nil, errors.New("no floppy has been read")
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"df%d.adf\"", job.Drive))
	_, err := w.Write(job.image)
	return nil, err
}
