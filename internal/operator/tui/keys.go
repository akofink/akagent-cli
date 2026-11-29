package tui

import (
	"fmt"
	"strings"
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
)

// Key is one decoded key press.
type Key struct {
	Rune    rune
	Special string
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

// DecodeInput decodes raw terminal bytes into keys. An escape byte followed
// in the same read by '[' or 'O' is an arrow or other sequence; a lone escape
// is the Esc key. Unknown sequences are dropped whole so they cannot leak
// printable characters into a prompt.
func DecodeInput(b []byte) []Key {
	var keys []Key
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c == 0x1b:
			if i+1 < len(b) && (b[i+1] == '[' || b[i+1] == 'O') {
				j := i + 2
				for j < len(b) && !(b[j] >= 0x40 && b[j] <= 0x7e) {
					j++
				}
				if j < len(b) {
					param := string(b[i+2 : j])
					switch b[j] {
					case '~':
						switch param {
						case "5":
							keys = append(keys, Named(KeyPgUp))
						case "6":
							keys = append(keys, Named(KeyPgDn))
						case "1", "7":
							keys = append(keys, Named(KeyHome))
						case "4", "8":
							keys = append(keys, Named(KeyEnd))
						}
					case 'H':
						keys = append(keys, Named(KeyHome))
					case 'F':
						keys = append(keys, Named(KeyEnd))
					case 'A':
						keys = append(keys, Named(KeyUp))
					case 'B':
						keys = append(keys, Named(KeyDown))
					case 'C':
						keys = append(keys, Named(KeyRight))
					case 'D':
						keys = append(keys, Named(KeyLeft))
					}
					j++
				}
				i = j
				continue
			}
			keys = append(keys, Named(KeyEsc))
			i++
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
		case c < 0x20:
			i++
		default:
			r, size := utf8.DecodeRune(b[i:])
			if r != utf8.RuneError {
				keys = append(keys, Char(r))
			}
			i += size
		}
	}
	return keys
}
