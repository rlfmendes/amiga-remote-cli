package tui

import (
	"context"
	"testing"

	blink "github.com/charmbracelet/bubbles/cursor"
	tea "github.com/charmbracelet/bubbletea"
)

func TestOnlyResultsEndAnOperation(t *testing.T) {
	m := &model{}
	var ctx context.Context
	m.do("working", func(c context.Context) tea.Msg { return nil })
	ctx, m.cancel = context.WithCancel(context.Background())
	m.Update(blink.BlinkMsg{})
	if m.busy == "" || ctx.Err() != nil {
		t.Fatal("a blinking cursor ended the operation")
	}
	m.Update(noteMsg("done"))
	if m.busy != "" || ctx.Err() == nil {
		t.Fatal("the result did not end the operation")
	}
}
