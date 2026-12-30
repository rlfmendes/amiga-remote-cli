package session

import (
	"errors"

	"github.com/rlfmendes/amiga-remote-cli/internal/agent"
	"github.com/rlfmendes/amiga-remote-cli/internal/amiga"
)

// Capture reads the front screen in the fastest way the connection offers, and
// returns its title too.
func (s *Session) Capture(progress func(float64)) (*amiga.Picture, string, error) {
	if s.Agent != nil {
		v, err := s.Agent.Capture(progress)
		if err == nil {
			return &v.Picture, v.Title, nil
		} else if !errors.Is(err, agent.StatusNoView) {
			return nil, "", err
		}
	}
	scr, err := amiga.FrontScreen(s)
	if err != nil {
		return nil, "", err
	}
	p, err := scr.Capture(s, progress)
	return p, scr.Title, err
}
