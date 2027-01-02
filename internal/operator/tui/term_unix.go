//go:build linux || darwin

package tui

import (
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// IsTerminal reports whether f is a terminal.
func IsTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), ioctlReadTermios)
	return err == nil
}

// Size returns the terminal size, defaulting to 80x24.
func Size(f *os.File) (int, int) {
	ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 || ws.Row == 0 {
		return 80, 24
	}
	return int(ws.Col), int(ws.Row)
}

const (
	enterScreen = "\x1b[?1049h\x1b[?25l"
	leaveScreen = "\x1b[?25h\x1b[?1049l"

	// While a field is open: mouse presses and drags in SGR form, bracketed
	// paste, and distinct Shift+Enter by either the kitty protocol or xterm's
	// modifyOtherKeys. A terminal ignores what it does not know.
	enterField = "\x1b[?1000h\x1b[?1002h\x1b[?1006h\x1b[?2004h\x1b[>1u\x1b[>4;2m"
	leaveField = "\x1b[>4m\x1b[<u\x1b[?2004l\x1b[?1006l\x1b[?1002l\x1b[?1000l"
)

// Run drives the session on a real terminal until quit. The terminal is
// restored on return, on Ctrl-C, on SIGTERM and SIGHUP, and on panic.
func Run(s *Session, in, out *os.File) (err error) {
	fd := int(in.Fd())
	saved, err := unix.IoctlGetTermios(fd, ioctlReadTermios)
	if err != nil {
		return fmt.Errorf("stdin is not a terminal: %w", err)
	}
	raw := *saved
	raw.Iflag &^= unix.BRKINT | unix.ICRNL | unix.INPCK | unix.ISTRIP | unix.IXON
	raw.Lflag &^= unix.ECHO | unix.ICANON | unix.IEXTEN | unix.ISIG
	raw.Cflag |= unix.CS8
	raw.Cc[unix.VMIN], raw.Cc[unix.VTIME] = 1, 0
	if err := unix.IoctlSetTermios(fd, ioctlWriteTermios, &raw); err != nil {
		return err
	}
	_, _ = io.WriteString(out, enterScreen)
	field := false
	restore := func() {
		if field {
			_, _ = io.WriteString(out, leaveField)
		}
		_, _ = io.WriteString(out, leaveScreen)
		_ = unix.IoctlSetTermios(fd, ioctlWriteTermios, saved)
	}
	defer func() {
		restore()
		if r := recover(); r != nil {
			panic(r)
		}
	}()

	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGWINCH, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)

	keys := make(chan []Key, 8)
	go func() {
		var decoder Decoder
		buf := make([]byte, 4096)
		for {
			n, rerr := in.Read(buf)
			if n > 0 {
				keys <- decoder.Feed(buf[:n])
			}
			if rerr != nil {
				close(keys)
				return
			}
		}
	}()

	{
		w, h := Size(out)
		s.M.SetSize(w, h)
	}
	s.Refresh()
	tick := time.NewTicker(s.M.Refresh)
	defer tick.Stop()
	draw := func() {
		w, h := Size(out)
		s.M.SetSize(w, h)
		if editing := s.M.Editing(); editing != field {
			field = editing
			if field {
				_, _ = io.WriteString(out, enterField)
			} else {
				_, _ = io.WriteString(out, leaveField)
			}
		}
		lines := Render(s.M, w, h)
		_, _ = io.WriteString(out, frame(lines, w, s.M.Highlights()))
		if text := s.M.TakeClipboard(); text != "" {
			_, _ = io.WriteString(out, "\x1b]52;c;"+base64.StdEncoding.EncodeToString([]byte(text))+"\a")
		}
	}
	draw()
	defer s.SaveDrafts()
	defer func() {
		if err == nil && s.M.Restart {
			err = ErrRestart
		}
	}()
	for !s.M.Quit {
		select {
		case ks, ok := <-keys:
			if !ok {
				return nil
			}
			for _, k := range ks {
				s.Key(k)
				if s.M.Quit {
					break
				}
			}
		case <-tick.C:
			s.Refresh()
		case sig := <-sigs:
			if sig != syscall.SIGWINCH {
				return nil
			}
		}
		if !s.M.Quit {
			draw()
		}
	}
	return nil
}

// frame positions the cursor home and rewrites every line, styling the title
// bar and the key-hint footer. Lines are padded so no stale cell survives.
func frame(lines []string, w int, spans []Span) string {
	var b strings.Builder
	b.WriteString("\x1b[H")
	for i, l := range lines {
		pad := w - textWidth(l)
		if pad < 0 {
			pad = 0
		}
		text := reverse(l+strings.Repeat(" ", pad), i, spans)
		switch {
		case i == 0:
			b.WriteString("\x1b[7m" + text + "\x1b[0m")
		case i == len(lines)-1:
			b.WriteString("\x1b[2m" + text + "\x1b[0m")
		default:
			b.WriteString(text)
		}
		if i < len(lines)-1 {
			b.WriteString("\r\n")
		}
	}
	return b.String()
}

// reverse draws the cells of line n that a span covers in reverse video.
func reverse(text string, n int, spans []Span) string {
	for _, s := range spans {
		if s.Line != n {
			continue
		}
		var b strings.Builder
		cell, on := 0, false
		for _, r := range text {
			if !on && cell >= s.From && cell < s.To {
				b.WriteString("\x1b[7m")
				on = true
			}
			if on && cell >= s.To {
				b.WriteString("\x1b[27m")
				on = false
			}
			b.WriteRune(r)
			cell += textWidth(string(r))
		}
		if on {
			b.WriteString("\x1b[27m")
		}
		return b.String()
	}
	return text
}
