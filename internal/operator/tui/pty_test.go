//go:build linux || darwin

package tui

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
	"golang.org/x/sys/unix"
)

// ptyPatience bounds a wait for the real program to draw or exit. A wait ends
// as soon as its condition holds, so this is only how long a hang takes to
// fail, and it has to outlast a machine running other race suites.
const ptyPatience = time.Minute

// ptyPair is a pseudo-terminal: the test holds the master, the program the slave.
type ptyPair struct {
	master *os.File
	slave  *os.File
	mu     sync.Mutex
	buf    bytes.Buffer
}

// startPty wires a master/slave pair into a ptyPair and starts the reader.
func startPty(t *testing.T, master, slave *os.File, w, h int) *ptyPair {
	t.Helper()
	p := &ptyPair{master: master, slave: slave}
	p.resize(w, h)
	t.Cleanup(func() { _ = slave.Close(); _ = master.Close() })
	go func() {
		chunk := make([]byte, 4096)
		for {
			n, err := master.Read(chunk)
			if n > 0 {
				p.mu.Lock()
				p.buf.Write(chunk[:n])
				p.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	return p
}

func (p *ptyPair) resize(w, h int) {
	_ = unix.IoctlSetWinsize(int(p.master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(h), Col: uint16(w)})
}

func (p *ptyPair) send(s string) { _, _ = p.master.WriteString(s) }

func (p *ptyPair) raw() []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]byte(nil), p.buf.Bytes()...)
}

func (p *ptyPair) waitFrame(t *testing.T, substr string) string {
	t.Helper()
	var frame string
	deadline := time.Now().Add(ptyPatience)
	for time.Now().Before(deadline) {
		if frame = lastFrame(p.raw()); strings.Contains(frame, substr) {
			return frame
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("no frame containing %q; last frame:\n%q", substr, frame)
	return ""
}

func (p *ptyPair) termios() *unix.Termios {
	tio, err := unix.IoctlGetTermios(int(p.master.Fd()), ioctlReadTermios)
	if err != nil {
		return nil
	}
	return tio
}

func (p *ptyPair) assertCooked(t *testing.T) {
	t.Helper()
	tio := p.termios()
	if tio == nil {
		t.Fatal("cannot read termios")
	}
	if tio.Lflag&unix.ICANON == 0 || tio.Lflag&unix.ECHO == 0 || tio.Lflag&unix.ISIG == 0 {
		t.Fatalf("terminal left raw: lflag=%#x", tio.Lflag)
	}
}

func (p *ptyPair) start(t *testing.T, sb *sandbox, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(sb.bin, args...)
	cmd.Env = sb.env()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = p.slave, p.slave, p.slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

func waitExit(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("exit: %v", err)
		}
	case <-time.After(ptyPatience):
		t.Fatal("process did not exit")
	}
}

func TestPtyKeystrokesResizeAndQuit(t *testing.T) {
	sb := newSandbox(t)
	ids := sb.seed()
	pty := openPty(t, 80, 24)
	before := pty.termios()
	cmd := pty.start(t, sb, "operator", "--refresh", "1s")

	frame := pty.waitFrame(t, "open 5")
	mustContain(t, frame, "akagent operator @", "Merge PR 123?")
	if !bytes.Contains(pty.raw(), []byte("\x1b[?1049h")) {
		t.Fatal("alternate screen not entered")
	}
	if tio := pty.termios(); tio.Lflag&unix.ICANON != 0 || tio.Lflag&unix.ECHO != 0 {
		t.Fatal("terminal is not in raw mode while the view runs")
	}
	if strings.Contains(frame, "does fit wide ok") {
		t.Fatal("long title should be cut at 80 columns")
	}

	pty.resize(120, 40)
	pty.waitFrame(t, "does fit wide ok")

	// Down arrow, Enter opens the detail of the second ask, a letter key answers.
	pty.send("\x1b[B")
	pty.send("\r")
	pty.waitFrame(t, "press the option key or its digit")
	pty.send("b")
	waitUntil(t, "poll answer through the pty", 5*time.Second, func() bool { return sb.answerFor("agent:two", ids["region"]) != "" })
	if ans := sb.answerFor("agent:two", ids["region"]); !strings.Contains(ans, `"choice":"b"`) {
		t.Fatalf("answer = %s", ans)
	}

	pty.send("q")
	waitExit(t, cmd)
	waitUntil(t, "restore sequence after quit", 5*time.Second, func() bool {
		return bytes.Contains(pty.raw(), []byte("\x1b[?25h\x1b[?1049l"))
	})
	pty.assertCooked(t)
	if before != nil && pty.termios().Lflag != before.Lflag {
		t.Fatalf("lflag %#x != original %#x", pty.termios().Lflag, before.Lflag)
	}
}

func TestPtyCtrlCRestoresTerminal(t *testing.T) {
	sb := newSandbox(t)
	sb.seed()
	pty := openPty(t, 80, 24)
	cmd := pty.start(t, sb, "operator")
	pty.waitFrame(t, "open 5")
	pty.send("\x03")
	waitExit(t, cmd)
	waitUntil(t, "restore sequence after Ctrl-C", 5*time.Second, func() bool {
		return bytes.Contains(pty.raw(), []byte("\x1b[?25h\x1b[?1049l"))
	})
	pty.assertCooked(t)
}

func TestPtySIGTERMRestoresTerminal(t *testing.T) {
	sb := newSandbox(t)
	sb.seed()
	pty := openPty(t, 80, 24)
	cmd := pty.start(t, sb, "operator")
	pty.waitFrame(t, "open 5")
	_ = cmd.Process.Signal(syscall.SIGTERM)
	waitExit(t, cmd)
	pty.assertCooked(t)
}

func TestPtyNonTTYStdoutFallsBackToList(t *testing.T) {
	sb := newSandbox(t)
	sb.seed()
	pty := openPty(t, 80, 24)
	// stdin is a terminal but stdout is a pipe: plain list, no escape codes.
	cmd := exec.Command(sb.bin, "operator")
	cmd.Env = sb.env()
	cmd.Stdin = pty.slave
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v", err)
	}
	if bytes.Contains(out, []byte("\x1b")) || !strings.Contains(string(out), "asks[") && !strings.Contains(string(out), "asks") {
		t.Fatalf("expected the plain list, got %q", out)
	}
}

type panicBackend struct{ *fixture }

func (panicBackend) List() (operator.ListResult, error) { panic("boom") }

func TestPtyPanicRestoresTerminal(t *testing.T) {
	pty := openPty(t, 80, 24)
	sess := &Session{M: New("akwin", time.Second), B: panicBackend{newFixture(t)}}
	recovered := make(chan any, 1)
	go func() {
		defer func() { recovered <- recover() }()
		_ = Run(sess, pty.slave, pty.slave)
	}()
	select {
	case r := <-recovered:
		if r != "boom" {
			t.Fatalf("panic = %v", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not panic")
	}
	waitUntil(t, "restore sequence after panic", 5*time.Second, func() bool {
		return bytes.Contains(pty.raw(), []byte("\x1b[?25h\x1b[?1049l"))
	})
	pty.assertCooked(t)
}

func TestPtyComposeMessageAndDismiss(t *testing.T) {
	sb := newSandbox(t)
	ids := sb.seed()
	sb.listen("agent:two")
	pty := openPty(t, 80, 24)
	cmd := pty.start(t, sb, "operator", "--refresh", "1s")
	pty.waitFrame(t, "m message")

	// Down to agent:two, then m, text, Enter.
	pty.send("\x1b[B")
	pty.send("m")
	pty.waitFrame(t, "Replying to agent:two")
	pty.send("hello from pty")
	pty.waitFrame(t, "message> hello from pty_")
	pty.send("\r")
	pty.waitFrame(t, "sent to agent:two")
	waitUntil(t, "pty message delivered", 5*time.Second, func() bool { return len(sb.inbox("agent:two")) == 1 })
	if got := sb.inbox("agent:two")[0]; got.Text != "hello from pty" || got.ReplyTo != ids["region"] || !strings.HasPrefix(got.ID, "op-") {
		t.Fatalf("message = %+v", got)
	}

	// Ctrl-J (a raw newline byte) adds a line instead of sending.
	pty.send("m")
	pty.waitFrame(t, "Replying to agent:two")
	pty.send("a\nb")
	pty.waitFrame(t, "message> a\u21b5b_")
	pty.send("\x1b")
	pty.waitFrame(t, "cancelled")
	if len(sb.inbox("agent:two")) != 1 {
		t.Fatal("Esc must not send")
	}

	// x dismisses the selected non-blocking ask and tells the asker.
	pty.send("x")
	waitUntil(t, "dismissal", 5*time.Second, func() bool { return sb.askAcked(ids["region"]) })
	if sb.answerFor("agent:two", ids["region"]) != "" {
		t.Fatal("dismiss is not an answer")
	}
	pty.send("q")
	waitExit(t, cmd)
	pty.assertCooked(t)
}

func TestPtyKillSwitchFlippedMidCompose(t *testing.T) {
	sb := newSandbox(t)
	sb.seed()
	sb.listen("agent:one")
	pty := openPty(t, 80, 24)
	cmd := pty.start(t, sb, "operator", "--refresh", "1s")
	pty.waitFrame(t, "m message")
	pty.send("m")
	pty.waitFrame(t, "Replying to agent:one")
	pty.send("secret plans")
	marker := filepath.Join(sb.stateRoot(), "operator.disabled")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pty.send("\r")
	pty.waitFrame(t, "disabled: marker file")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if len(sb.inbox("agent:one")) != 0 {
		t.Fatal("a message was sent while disabled")
	}
	pty.waitFrame(t, "m message")
	pty.send("q")
	waitExit(t, cmd)
}

func TestPtyPendingChangesAppearOnNextPoll(t *testing.T) {
	sb := newSandbox(t)
	sb.seed()
	pty := openPty(t, 120, 24)
	cmd := pty.start(t, sb, "operator", "--refresh", "1s")
	pty.waitFrame(t, "open 5")
	const id = "ask-pty-new"
	sb.mustRun("operator", "ask", "--id", id, "--from", "agent:fresh", "--type", "confirm", "--title", "Fresh decision")
	pty.waitFrame(t, "Fresh decision")
	inbox := operator.Address()
	sb.mustRun("message", "ack", id, "--inbox", inbox, "--by", "agent:pty-observer")
	frame := pty.waitFrame(t, "open 5")
	if strings.Contains(frame, "Fresh decision") {
		t.Fatal("externally acknowledged ask is still visible")
	}
	pty.send("q")
	waitExit(t, cmd)
}

func TestPtyOfflineStoreKeepsDraft(t *testing.T) {
	sb := newSandbox(t)
	sb.seed()
	sb.listen("agent:one")
	pty := openPty(t, 80, 24)
	cmd := pty.start(t, sb, "operator", "--refresh", "1s")
	pty.waitFrame(t, "m message")
	pty.send("m")
	pty.waitFrame(t, "Replying to agent:one")
	pty.send("draft text")
	// Make the message directory unwritable-by-type: replace it with a file.
	msgs := filepath.Join(sb.stateRoot(), "messages")
	backup := msgs + ".bak"
	if err := os.Rename(msgs, backup); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(msgs, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	pty.send("\r")
	pty.waitFrame(t, "not sent:")
	pty.waitFrame(t, "message> draft text_")
	_ = os.Remove(msgs)
	_ = os.Rename(backup, msgs)
	pty.send("\r")
	pty.waitFrame(t, "sent to agent:one")
	waitUntil(t, "delivered after recovery", 5*time.Second, func() bool { return len(sb.inbox("agent:one")) == 1 })
	pty.send("q")
	waitExit(t, cmd)
}
