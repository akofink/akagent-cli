package tui

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Named special keys. A printable key has Special == "" and a non-zero Rune.
const (
	KeyEnter     = "enter"
	KeyEsc       = "esc"
	KeyUp        = "up"
	KeyDown      = "down"
	KeyLeft      = "left"
	KeyRight     = "right"
	KeyTab       = "tab"
	KeyBackspace = "backspace"
	KeyCtrlC     = "ctrl-c"
	KeyCtrlJ     = "ctrl-j"
	KeyPgUp      = "pgup"
	KeyPgDn      = "pgdn"
	KeyHome      = "home"
	KeyEnd       = "end"

	KeyDelete        = "delete"
	KeyShiftEnter    = "shift-enter"
	KeyAltEnter      = "alt-enter"
	KeyAltBackspace  = "alt-backspace"
	KeyCtrlDelete    = "ctrl-delete"
	KeyCtrlLeft      = "ctrl-left"
	KeyCtrlRight     = "ctrl-right"
	KeyShiftLeft     = "shift-left"
	KeyShiftRight    = "shift-right"
	KeyShiftUp       = "shift-up"
	KeyShiftDown     = "shift-down"
	KeyShiftHome     = "shift-home"
	KeyShiftEnd      = "shift-end"
	KeyPaste         = "paste"
	KeyPress         = "press"
	KeyDrag          = "drag"
	KeyRelease       = "release"
	KeyWheelUp       = "wheel-up"
	KeyWheelDown     = "wheel-down"
	maxPasteBytes    = 64 << 10
	maxSequenceBytes = 64
)

// Key is one decoded key press, paste or mouse event.
type Key struct {
	Rune    rune
	Special string
	// Text is what was pasted.
	Text string
	// X and Y are the screen cell of a mouse event, from 0.
	X, Y int
}

// Char returns a printable key.
func Char(r rune) Key { return Key{Rune: r} }

// Named returns a special key.
func Named(name string) Key { return Key{Special: name} }

var scriptNames = map[string]string{
	"enter": KeyEnter, "return": KeyEnter, "esc": KeyEsc, "up": KeyUp, "down": KeyDown,
	"left": KeyLeft, "right": KeyRight, "tab": KeyTab, "bs": KeyBackspace, "backspace": KeyBackspace,
	"c-c": KeyCtrlC, "ctrl-c": KeyCtrlC, "c-j": KeyCtrlJ, "ctrl-j": KeyCtrlJ,
	"pgup": KeyPgUp, "pageup": KeyPgUp, "pgdn": KeyPgDn, "pagedown": KeyPgDn, "home": KeyHome, "end": KeyEnd,
	"delete": KeyDelete, "shift-enter": KeyShiftEnter, "alt-enter": KeyAltEnter, "alt-backspace": KeyAltBackspace,
	"ctrl-left": KeyCtrlLeft, "ctrl-right": KeyCtrlRight, "shift-left": KeyShiftLeft, "shift-right": KeyShiftRight,
	"shift-up": KeyShiftUp, "shift-down": KeyShiftDown, "shift-home": KeyShiftHome, "shift-end": KeyShiftEnd,
	"c-a": "ctrl-a", "c-e": "ctrl-e", "c-k": "ctrl-k", "c-o": "ctrl-o", "c-u": "ctrl-u", "c-w": "ctrl-w",
	"c-x": "ctrl-x", "c-y": "ctrl-y", "c-z": "ctrl-z",
}

// ParseScript decodes the --keys script syntax: literal characters plus
// <Name> tokens such as <Enter>, <Esc>, <Up>, <Down>, <Tab>, <BS>, <C-c>, <C-j>,
// <PgUp>, <PgDn>, <Home>, <End>, <Space>, and <lt> for a literal "<".
func ParseScript(script string) ([]Key, error) {
	var keys []Key
	for i := 0; i < len(script); {
		if script[i] == '<' {
			end := strings.IndexByte(script[i:], '>')
			if end > 1 {
				name := strings.ToLower(script[i+1 : i+end])
				switch {
				case name == "space":
					keys = append(keys, Char(' '))
				case name == "lt":
					keys = append(keys, Char('<'))
				case scriptNames[name] != "":
					keys = append(keys, Named(scriptNames[name]))
				default:
					return nil, fmt.Errorf("unknown key token <%s>", script[i+1:i+end])
				}
				i += end + 1
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(script[i:])
		if r == utf8.RuneError && size <= 1 {
			return nil, fmt.Errorf("invalid UTF-8 in --keys")
		}
		keys = append(keys, Char(r))
		i += size
	}
	return keys, nil
}

// DecodeInput decodes one whole piece of terminal input.
func DecodeInput(b []byte) []Key {
	var d Decoder
	return d.Feed(b)
}

// Decoder turns terminal input into keys. A sequence or a paste cut off by the
// end of a read is completed by the next one.
type Decoder struct {
	pending []byte
	pasting bool
	paste   []byte
}

const pasteEnd = "\x1b[201~"

// Feed decodes b. An escape byte followed by '[' or 'O' starts a sequence; a
// lone escape ending a read is the Esc key. Unknown sequences are dropped
// whole so they cannot leak printable characters into a prompt.
func (d *Decoder) Feed(b []byte) []Key {
	b = append(d.pending, b...)
	d.pending = nil
	var keys []Key
	for i := 0; i < len(b); {
		if d.pasting {
			d.paste = append(d.paste, b[i:]...)
			end := strings.Index(string(d.paste), pasteEnd)
			if end < 0 {
				if len(d.paste) > maxPasteBytes {
					d.paste = d.paste[len(d.paste)-maxPasteBytes:]
				}
				return keys
			}
			keys = append(keys, Key{Special: KeyPaste, Text: string(d.paste[:end])})
			b, i = append([]byte(nil), d.paste[end+len(pasteEnd):]...), 0
			d.pasting, d.paste = false, nil
			continue
		}
		c := b[i]
		switch {
		case c == 0x1b:
			if i+1 >= len(b) {
				keys = append(keys, Named(KeyEsc))
				i++
				continue
			}
			switch b[i+1] {
			case '[', 'O':
				j := i + 2
				for j < len(b) && !(b[j] >= 0x40 && b[j] <= 0x7e) {
					j++
				}
				if j >= len(b) {
					if len(b)-i < maxSequenceBytes {
						d.pending = append([]byte(nil), b[i:]...)
					}
					return keys
				}
				param := string(b[i+2 : j])
				if b[j] == '~' && param == "200" {
					d.pasting = true
				} else if k, ok := sequenceKey(param, b[j]); ok {
					keys = append(keys, k)
				}
				i = j + 1
			case '\r':
				keys = append(keys, Named(KeyAltEnter))
				i += 2
			case 0x7f:
				keys = append(keys, Named(KeyAltBackspace))
				i += 2
			default:
				keys = append(keys, Named(KeyEsc))
				i++
			}
		case c == '\r':
			keys = append(keys, Named(KeyEnter))
			i++
		case c == '\n':
			keys = append(keys, Named(KeyCtrlJ))
			i++
		case c == 0x03:
			keys = append(keys, Named(KeyCtrlC))
			i++
		case c == 0x7f || c == 0x08:
			keys = append(keys, Named(KeyBackspace))
			i++
		case c == '\t':
			keys = append(keys, Named(KeyTab))
			i++
		case c >= 0x01 && c <= 0x1a:
			keys = append(keys, Named("ctrl-"+string(rune('a'+c-1))))
			i++
		case c == 0x1f:
			keys = append(keys, Named("ctrl-z"))
			i++
		case c < 0x20:
			i++
		default:
			r, size := utf8.DecodeRune(b[i:])
			if r == utf8.RuneError && !utf8.FullRune(b[i:]) {
				d.pending = append([]byte(nil), b[i:]...)
				return keys
			}
			if r != utf8.RuneError {
				keys = append(keys, Char(r))
			}
			i += size
		}
	}
	return keys
}

// Modifier values of the extended sequences, less one.
const (
	modShift = 1
	modAlt   = 2
	modCtrl  = 4
)

// modifier reads "<mod>[:<event>]" and reports false for a key release.
func modifier(s string) (int, bool) {
	s, event, _ := strings.Cut(s, ":")
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, event != "3"
	}
	return (n - 1) & (modShift | modAlt | modCtrl), event != "3"
}

// sequenceKey decodes the parameters and final byte of one CSI or SS3
// sequence.
func sequenceKey(param string, final byte) (Key, bool) {
	if strings.HasPrefix(param, "<") {
		return mouseKey(param[1:], final)
	}
	parts := strings.Split(param, ";")
	mod, down := 0, true
	if len(parts) > 1 {
		mod, down = modifier(parts[1])
	}
	if !down {
		return Key{}, false
	}
	named := func(plain, shift, ctrl string) (Key, bool) {
		switch {
		case mod&modShift != 0 && shift != "":
			return Named(shift), true
		case mod&(modCtrl|modAlt) != 0 && ctrl != "":
			return Named(ctrl), true
		}
		return Named(plain), true
	}
	switch final {
	case 'u': // the kitty keyboard protocol
		code, err := strconv.Atoi(strings.Split(parts[0], ":")[0])
		if err != nil {
			return Key{}, false
		}
		return codeKey(code, mod)
	case '~':
		switch parts[0] {
		case "27": // xterm modifyOtherKeys: 27;<mod>;<code>
			if len(parts) != 3 {
				return Key{}, false
			}
			code, err := strconv.Atoi(parts[2])
			if err != nil {
				return Key{}, false
			}
			return codeKey(code, mod)
		case "3":
			return named(KeyDelete, "", KeyCtrlDelete)
		case "5":
			return Named(KeyPgUp), true
		case "6":
			return Named(KeyPgDn), true
		case "1", "7":
			return named(KeyHome, KeyShiftHome, "")
		case "4", "8":
			return named(KeyEnd, KeyShiftEnd, "")
		}
	case 'H':
		return named(KeyHome, KeyShiftHome, "")
	case 'F':
		return named(KeyEnd, KeyShiftEnd, "")
	case 'A':
		return named(KeyUp, KeyShiftUp, "")
	case 'B':
		return named(KeyDown, KeyShiftDown, "")
	case 'C':
		return named(KeyRight, KeyShiftRight, KeyCtrlRight)
	case 'D':
		return named(KeyLeft, KeyShiftLeft, KeyCtrlLeft)
	}
	return Key{}, false
}

// codeKey maps a character code with modifiers to a key.
func codeKey(code, mod int) (Key, bool) {
	switch code {
	case 13:
		switch {
		case mod&modAlt != 0:
			return Named(KeyAltEnter), true
		case mod != 0:
			return Named(KeyShiftEnter), true
		}
		return Named(KeyEnter), true
	case 27:
		return Named(KeyEsc), true
	case 57414: // keypad Enter
		return Named(KeyEnter), true
	case 9:
		return Named(KeyTab), true
	case 127, 8:
		if mod&(modCtrl|modAlt) != 0 {
			return Named(KeyAltBackspace), true
		}
		return Named(KeyBackspace), true
	}
	if code < 0x20 || code > utf8.MaxRune || code >= 57344 && code <= 63743 {
		return Key{}, false // function and keypad keys
	}
	r := rune(code)
	switch {
	case mod&modCtrl != 0:
		switch l := unicode.ToLower(r); {
		case l == 'c':
			return Named(KeyCtrlC), true
		case l == 'j':
			return Named(KeyCtrlJ), true
		case l == 'm':
			return Named(KeyEnter), true
		case l == 'h':
			return Named(KeyBackspace), true
		case l >= 'a' && l <= 'z':
			return Named("ctrl-" + string(l)), true
		}
		return Key{}, false
	case mod&modAlt != 0:
		return Named("alt-" + string(unicode.ToLower(r))), true
	case mod&modShift != 0:
		return Char(unicode.ToUpper(r)), true
	}
	return Char(r), true
}

// mouseKey decodes an SGR mouse report, "<button>;<column>;<row>" ending in M
// for a press or motion and m for a release.
func mouseKey(param string, final byte) (Key, bool) {
	parts := strings.Split(param, ";")
	if len(parts) != 3 || final != 'M' && final != 'm' {
		return Key{}, false
	}
	var n [3]int
	for i, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 {
			return Key{}, false
		}
		n[i] = v
	}
	k := Key{X: n[1] - 1, Y: n[2] - 1}
	button := n[0] &^ 28 // drop the shift, alt and ctrl bits
	switch {
	case button == 64:
		k.Special = KeyWheelUp
	case button == 65:
		k.Special = KeyWheelDown
	case button == 0 && final == 'm':
		k.Special = KeyRelease
	case button == 0:
		k.Special = KeyPress
	case button == 32:
		k.Special = KeyDrag
	default:
		return Key{}, false
	}
	return k, true
}
