//go:build linux || darwin

package tui

import (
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
	restore := func() {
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
		buf := make([]byte, 256)
		for {
			n, rerr := in.Read(buf)
			if n > 0 {
				keys <- DecodeInput(buf[:n])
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
		_, _ = io.WriteString(out, frame(Render(s.M, w, h), w))
	}
	draw()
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
func frame(lines []string, w int) string {
	var b strings.Builder
	b.WriteString("\x1b[H")
	for i, l := range lines {
		pad := w - textWidth(l)
		if pad < 0 {
			pad = 0
		}
		text := l + strings.Repeat(" ", pad)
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
