package main

import (
	"strings"
	"sync"
	"unicode/utf16"
)

// Monitor is a display's place on the Windows desktop, in real pixels.
type Monitor struct {
	Name string `json:"name"`
	X    int    `json:"-"`
	Y    int    `json:"-"`
	W    int    `json:"w"`
	H    int    `json:"h"`
}

// Windows virtual key codes.
var keyCodes = map[string]uint16{
	"backspace": 0x08, "tab": 0x09, "enter": 0x0D, "shift": 0x10, "ctrl": 0x11, "alt": 0x12, "esc": 0x1B,
	"space": 0x20, "pgup": 0x21, "pgdn": 0x22, "end": 0x23, "home": 0x24, "left": 0x25, "up": 0x26,
	"right": 0x27, "down": 0x28, "prtsc": 0x2C, "insert": 0x2D, "delete": 0x2E, "win": 0x5B,
	"f1": 0x70, "f2": 0x71, "f3": 0x72, "f4": 0x73, "f5": 0x74, "f6": 0x75, "f7": 0x76, "f8": 0x77,
	"f9": 0x78, "f10": 0x79, "f11": 0x7A, "f12": 0x7B, "volup": 0xAF, "voldown": 0xAE, "mute": 0xAD, "playpause": 0xB3,
}

// So that Ctrl+C works while the phone keyboard is set to Russian.
var cyrillicKeys = func() map[rune]rune {
	m := map[rune]rune{}
	ru, en := []rune("йцукенгшщзхъфывапролджэячсмитьбюё"), []rune("qwertyuiop[]asdfghjkl;'zxcvbnm,.`")
	for i := range ru {
		m[ru[i]] = en[i]
	}
	return m
}()

func keyCode(name string) uint16 {
	name = strings.ToLower(name)
	if vk, ok := keyCodes[name]; ok {
		return vk
	}
	r := []rune(name)
	if len(r) != 1 {
		return 0
	}
	c := r[0]
	if en, ok := cyrillicKeys[c]; ok {
		c = en
	}
	switch {
	case c >= 'a' && c <= 'z':
		return uint16(c - 'a' + 'A')
	case c >= '0' && c <= '9':
		return uint16(c)
	}
	return map[rune]uint16{' ': 0x20, ';': 0xBA, '=': 0xBB, '+': 0xBB, ',': 0xBC, '-': 0xBD, '.': 0xBE, '/': 0xBF,
		'`': 0xC0, '[': 0xDB, '\\': 0xDC, ']': 0xDD, '\'': 0xDE}[c]
}

// Input turns phone messages into mouse and keyboard events and remembers what is held down.
type Input struct {
	mu   sync.Mutex
	held [3]bool
	dead bool
}

func NewInput() *Input { return &Input{} }

func (in *Input) Move(dx, dy int) {
	if dx != 0 || dy != 0 {
		sysMove(dx, dy)
	}
}

func (in *Input) Button(b int, down bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if b < 0 || b > 2 || in.held[b] == down || (down && in.dead) {
		return
	}
	in.held[b] = down
	sysButton(b, down)
}

func (in *Input) Wheel(dx, dy int) {
	if dx != 0 || dy != 0 {
		sysWheel(dx, dy)
	}
}

func (in *Input) Text(s string) {
	if len(s) > 20000 {
		return
	}
	for _, r := range s {
		switch r {
		case '\r':
		case '\n':
			in.tap(keyCodes["enter"])
		case '\b':
			in.tap(keyCodes["backspace"])
		case '\t':
			in.tap(keyCodes["tab"])
		default:
			for _, u := range utf16.Encode([]rune{r}) {
				sysUnicode(u)
			}
		}
	}
}

func (in *Input) tap(vk uint16) {
	sysKey(vk, true)
	sysKey(vk, false)
}

func (in *Input) Combo(key string, mods []string) {
	vk := keyCode(key)
	if vk == 0 {
		return
	}
	var down []uint16
	for _, m := range mods {
		switch m {
		case "ctrl", "alt", "shift", "win":
			down = append(down, keyCodes[m])
			sysKey(keyCodes[m], true)
		}
	}
	in.tap(vk)
	for i := len(down) - 1; i >= 0; i-- {
		sysKey(down[i], false)
	}
}

func (in *Input) CenterOn(mon int) {
	if m := listMonitors(); mon < len(m) {
		sysMoveTo(m[mon].X+m[mon].W/2, m[mon].Y+m[mon].H/2)
	}
}

// ReleaseAll lets go of the mouse when the phone disconnects mid-drag.
func (in *Input) ReleaseAll() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.dead = true
	for b, h := range in.held {
		if h {
			in.held[b] = false
			sysButton(b, false)
		}
	}
}

func cursorPos(mon int) (x, y float64, ok bool) {
	ms := listMonitors()
	if mon >= len(ms) {
		return 0, 0, false
	}
	px, py, ok := sysCursor()
	if !ok {
		return 0, 0, false
	}
	m := ms[mon]
	r := func(v float64) float64 { return float64(int(v*10000)) / 10000 }
	return r(float64(px-m.X) / float64(m.W)), r(float64(py-m.Y) / float64(m.H)), true
}
