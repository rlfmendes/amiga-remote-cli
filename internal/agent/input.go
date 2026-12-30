package agent

import (
	"fmt"
	"slices"
	"strings"
)

// Input classes and qualifiers from devices/inputevent.h.
const (
	classRawKey     = 1
	classRawMouse   = 2
	classPointerPos = 4

	qualShift  = 0x0001
	qualCtrl   = 0x0008
	qualAlt    = 0x0010
	qualLAmiga = 0x0040
	qualRAmiga = 0x0080
	qualLeft   = 0x4000
	qualRight  = 0x2000
	qualMiddle = 0x1000
	// Without this, a button event also means "the pointer is at 0,0".
	qualRelative = 0x8000

	keyUp = 0x80
)

var keyNames = map[string]uint16{
	"space": 0x40, "backspace": 0x41, "tab": 0x42, "enter": 0x43, "return": 0x44,
	"esc": 0x45, "del": 0x46, "up": 0x4C, "down": 0x4D, "right": 0x4E, "left": 0x4F,
	"f1": 0x50, "f2": 0x51, "f3": 0x52, "f4": 0x53, "f5": 0x54, "f6": 0x55, "f7": 0x56,
	"f8": 0x57, "f9": 0x58, "f10": 0x59, "help": 0x5F,
}

var modifiers = map[string]struct{ code, qual uint16 }{
	"shift": {0x60, qualShift}, "ctrl": {0x63, qualCtrl}, "alt": {0x64, qualAlt},
	"lamiga": {0x66, qualLAmiga}, "amiga": {0x67, qualRAmiga}, "ramiga": {0x67, qualRAmiga},
}

type keyPos struct {
	code  uint16
	shift bool
}

var usKeys = func() map[rune]keyPos {
	m := map[rune]keyPos{' ': {0x40, false}, '\t': {0x42, false}, '\n': {0x44, false}, '\b': {0x41, false}}
	for _, row := range []struct {
		first          uint16
		plain, shifted string
	}{
		{0x00, "`1234567890-=\\", "~!@#$%^&*()_+|"},
		{0x10, "qwertyuiop[]", "QWERTYUIOP{}"},
		{0x20, "asdfghjkl;'", "ASDFGHJKL:\""},
		{0x31, "zxcvbnm,./", "ZXCVBNM<>?"},
	} {
		for i, r := range row.plain {
			m[r] = keyPos{row.first + uint16(i), false}
		}
		for i, r := range row.shifted {
			m[r] = keyPos{row.first + uint16(i), true}
		}
	}
	return m
}()

func key(code, qual uint16) []InputEvent {
	return []InputEvent{
		{Class: classRawKey, Code: code, Qualifier: qual},
		{Class: classRawKey, Code: code | keyUp, Qualifier: qual},
	}
}

// TypeText converts text to key strokes on the US keymap.
func TypeText(s string) ([]InputEvent, error) {
	var out []InputEvent
	for _, r := range s {
		k, ok := usKeys[r]
		if !ok {
			return nil, fmt.Errorf("%q is not on the US keymap", r)
		}
		q := uint16(0)
		if k.shift {
			q = qualShift
		}
		out = append(out, key(k.code, q)...)
	}
	return out, nil
}

// KeyCombo converts "ctrl+c", "amiga+m" or "f1" to events.
func KeyCombo(s string) ([]InputEvent, error) {
	parts := strings.Split(strings.ToLower(s), "+")
	if s == "+" || strings.HasSuffix(s, "++") { // the plus key itself
		parts = append(parts[:len(parts)-2], "+")
	}
	var down, up []InputEvent
	var qual uint16
	for _, m := range parts[:len(parts)-1] {
		mod, ok := modifiers[m]
		if !ok {
			return nil, fmt.Errorf("unknown modifier %q", m)
		}
		qual |= mod.qual
		down = append(down, InputEvent{Class: classRawKey, Code: mod.code, Qualifier: qual})
		up = append([]InputEvent{{Class: classRawKey, Code: mod.code | keyUp}}, up...)
	}
	last := parts[len(parts)-1]
	code, ok := keyNames[last]
	if !ok {
		r := []rune(last)
		k, known := usKeys[append(r, 0)[0]]
		if len(r) != 1 || !known {
			return nil, fmt.Errorf("unknown key %q", last)
		}
		code = k.code
		if k.shift {
			qual |= qualShift
		}
	}
	return append(append(down, key(code, qual)...), up...), nil
}

// MoveTo places the pointer. Coordinates are pixels of the front screen.
func MoveTo(x, y int) InputEvent {
	return InputEvent{Class: classPointerPos, X: int16(x), Y: int16(y)}
}

// Button presses or releases "left", "right" or "middle".
func Button(name string, press bool) (InputEvent, error) {
	codes := map[string]struct{ code, qual uint16 }{
		"left": {0x68, qualLeft}, "right": {0x69, qualRight}, "middle": {0x6A, qualMiddle},
	}
	b, ok := codes[name]
	if !ok {
		return InputEvent{}, fmt.Errorf("unknown mouse button %q", name)
	}
	if press {
		return InputEvent{Class: classRawMouse, Code: b.code, Qualifier: b.qual | qualRelative}, nil
	}
	return InputEvent{Class: classRawMouse, Code: b.code | keyUp, Qualifier: qualRelative}, nil
}

// rawKeys are the Amiga's keys at the places that browsers name in
// KeyboardEvent.code. Keys the Amiga lacks stand in for those a PC or Mac lacks.
var rawKeys = func() map[string]uint16 {
	m := map[string]uint16{
		"Backquote": 0x00, "Minus": 0x0B, "Equal": 0x0C, "Backslash": 0x0D, "Numpad0": 0x0F,
		"BracketLeft": 0x1A, "BracketRight": 0x1B, "Numpad1": 0x1D, "Numpad2": 0x1E, "Numpad3": 0x1F,
		"Semicolon": 0x29, "Quote": 0x2A, "Numpad4": 0x2D, "Numpad5": 0x2E, "Numpad6": 0x2F,
		"IntlBackslash": 0x30, "Comma": 0x38, "Period": 0x39, "Slash": 0x3A, "NumpadDecimal": 0x3C,
		"Numpad7": 0x3D, "Numpad8": 0x3E, "Numpad9": 0x3F, "Space": 0x40, "Backspace": 0x41,
		"Tab": 0x42, "NumpadEnter": 0x43, "Enter": 0x44, "Escape": 0x45, "Delete": 0x46,
		"NumpadSubtract": 0x4A, "ArrowUp": 0x4C, "ArrowDown": 0x4D, "ArrowRight": 0x4E, "ArrowLeft": 0x4F,
		"NumpadDivide": 0x5C, "NumpadMultiply": 0x5D, "NumpadAdd": 0x5E, "Help": 0x5F, "F12": 0x5F,
		"ShiftLeft": 0x60, "ShiftRight": 0x61, "ControlLeft": 0x63, "AltLeft": 0x64, "AltRight": 0x65,
		"MetaLeft": 0x66, "MetaRight": 0x67, "ControlRight": 0x67, "ContextMenu": 0x67,
	}
	for i := 0; i < 10; i++ {
		m[fmt.Sprintf("Digit%d", (i+1)%10)] = 0x01 + uint16(i)
		m[fmt.Sprintf("F%d", i+1)] = 0x50 + uint16(i)
	}
	for first, row := range map[uint16]string{0x10: "QWERTYUIOP", 0x20: "ASDFGHJKL", 0x31: "ZXCVBNM"} {
		for i, r := range row {
			m["Key"+string(r)] = first + uint16(i)
		}
	}
	return m
}()

// Controls turns the presses and releases of a keyboard and mouse into events,
// and keeps track of what is held down.
type Controls struct {
	keys    []uint16
	buttons []string
}

func (c *Controls) qualifier() uint16 {
	quals := map[uint16]uint16{
		0x60: qualShift, 0x61: 0x0002, 0x63: qualCtrl, 0x64: qualAlt, 0x65: 0x0020, 0x66: qualLAmiga, 0x67: qualRAmiga,
	}
	var q uint16
	for _, k := range c.keys {
		q |= quals[k]
	}
	for _, b := range c.buttons {
		q |= map[string]uint16{"left": qualLeft, "right": qualRight, "middle": qualMiddle}[b]
	}
	return q
}

// Move places the pointer.
func (c *Controls) Move(x, y int) InputEvent {
	e := MoveTo(x, y)
	e.Qualifier = c.qualifier()
	return e
}

// Button presses or releases a mouse button. A release without a press before
// gives no event.
func (c *Controls) Button(name string, press bool) ([]InputEvent, error) {
	e, err := Button(name, press)
	if err != nil {
		return nil, err
	}
	i := slices.Index(c.buttons, name)
	if press == (i >= 0) {
		return nil, nil
	}
	if press {
		c.buttons = append(c.buttons, name)
	} else {
		c.buttons = slices.Delete(c.buttons, i, i+1)
	}
	e.Qualifier = c.qualifier() | qualRelative
	return []InputEvent{e}, nil
}

// Key presses or releases the key at a place, named as in KeyboardEvent.code.
// Pressing a held key repeats it. Unknown keys give no event.
func (c *Controls) Key(place string, press, capsLock bool) []InputEvent {
	k, known := rawKeys[place]
	i := slices.Index(c.keys, k)
	if !known || !press && i < 0 || press && i >= 0 && k >= 0x60 {
		return nil
	}
	e := InputEvent{Class: classRawKey, Code: k}
	switch {
	case !press:
		c.keys = slices.Delete(c.keys, i, i+1)
		e.Code |= keyUp
	case i >= 0:
		e.Qualifier = 0x0200 // a repeat
	default:
		c.keys = append(c.keys, k)
	}
	e.Qualifier |= c.qualifier()
	if capsLock {
		e.Qualifier |= 0x0004
	}
	if strings.HasPrefix(place, "Numpad") {
		e.Qualifier |= 0x0100
	}
	return []InputEvent{e}
}

// Release lets go of everything.
func (c *Controls) Release() []InputEvent {
	var out []InputEvent
	for len(c.buttons) > 0 {
		e, _ := c.Button(c.buttons[0], false)
		out = append(out, e...)
	}
	for len(c.keys) > 0 {
		k := c.keys[len(c.keys)-1]
		c.keys = c.keys[:len(c.keys)-1]
		out = append(out, InputEvent{Class: classRawKey, Code: k | keyUp, Qualifier: c.qualifier()})
	}
	return out
}
