//go:build linux

package tui

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// buildRev builds akagent into dir/name with a distinguishing build revision.
func buildRev(t *testing.T, dir, name, rev string) string {
	t.Helper()
	out := filepath.Join(dir, name)
	flag := "-X=github.com/akofink/akagent-cli/internal/app.buildRevision=" + rev
	if b, err := exec.Command("go", "build", "-ldflags", flag, "-o", out, "github.com/akofink/akagent-cli/cmd/akagent").CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", rev, err, b)
	}
	return out
}

// The installed binary is replaced (as `akagent update` does, by rename) while
// the view runs: the notice appears, R restores the terminal and re-execs the
// new binary with the same arguments, and the new build is what runs.
func TestPtyRestartReexecsTheUpdatedBinary(t *testing.T) {
	dir := t.TempDir()
	installed := buildRev(t, dir, "akagent", "revone111")
	next := buildRev(t, dir, "akagent.next", "revtwo222")
	sb := newSandbox(t)
	sb.bin = installed
	sb.seed()

	pty := openPty(t, 80, 24)
	cmd := pty.start(t, sb, "operator", "--refresh", "1s")
	pty.waitFrame(t, "m message")
	pty.send("?")
	pty.waitFrame(t, "build revone11")
	pty.send("x")
	pty.waitFrame(t, "m message")
	if strings.Contains(string(lastFrame(pty.raw())), "UPDATED") {
		t.Fatal("no update notice before the binary changes")
	}
	// R with nothing new says so and keeps running.
	pty.send("R")
	pty.waitFrame(t, "no update found")

	if err := os.Rename(next, installed); err != nil {
		t.Fatal(err)
	}
	frame := pty.waitFrame(t, "UPDATED: R restarts")
	mustContain(t, frame, "updated: press R to restart", "build revone11")

	before := len(pty.raw())
	pty.send("R")
	// The terminal is restored before the exec, then the new process enters the
	// alternate screen and draws. Only what follows that is its frame: until its
	// first draw, the last frame on the terminal is still the old process's.
	waitUntil(t, "re-exec into the new build", ptyPatience, func() bool {
		raw := pty.raw()[before:]
		left := bytes.Index(raw, []byte("\x1b[?1049l"))
		if left < 0 {
			return false
		}
		entered := bytes.Index(raw[left:], []byte("\x1b[?1049h"))
		if entered < 0 {
			return false
		}
		frame = lastFrame(raw[left+entered:])
		return strings.Contains(frame, "m message")
	})
	if strings.Contains(frame, "UPDATED") {
		t.Fatalf("the restarted view must not show the notice:\n%s", frame)
	}
	pty.send("?")
	pty.waitFrame(t, "build revtwo22")
	pty.send("x")
	// Same process, same arguments, new executable.
	argv, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", cmd.Process.Pid))
	if err != nil || !strings.Contains(string(argv), "operator\x00--refresh\x001s") {
		t.Fatalf("arguments were not preserved: %q %v", argv, err)
	}
	pty.send("q")
	waitExit(t, cmd)
	pty.assertCooked(t)
}

// A binary that is replaced by something that cannot run: R stays in the view
// and says to quit and rerun.
func TestPtyRestartRefusesAnUnrunnableBinary(t *testing.T) {
	dir := t.TempDir()
	installed := buildRev(t, dir, "akagent", "revone111")
	sb := newSandbox(t)
	sb.bin = installed
	sb.seed()
	pty := openPty(t, 80, 24)
	cmd := pty.start(t, sb, "operator", "--refresh", "1s")
	pty.waitFrame(t, "m message")
	bad := filepath.Join(dir, "akagent.bad")
	if err := os.WriteFile(bad, []byte("not executable"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(bad, installed); err != nil {
		t.Fatal(err)
	}
	pty.waitFrame(t, "UPDATED: R restarts")
	pty.send("R")
	pty.waitFrame(t, "quit and rerun akagent operator")
	pty.send("q")
	waitExit(t, cmd)
	pty.assertCooked(t)
}

// The header clock and the age column follow the wall clock, and two runs can
// fall on either side of a second.
var (
	headerClock = regexp.MustCompile(`\b\d{2}:\d{2}:\d{2}\b`)
	rowAge      = regexp.MustCompile(` +\d+[smhd] agent:`)
)

func withoutClock(screen string) string {
	return rowAge.ReplaceAllString(headerClock.ReplaceAllString(screen, "<time>"), " <age> agent:")
}

// Scripted --keys output stays deterministic: no watcher, so R is a no-op.
func TestScriptedKeysNeverShowUpdateNotice(t *testing.T) {
	sb := newSandbox(t)
	sb.seed()
	first := sb.mustRun("operator", "--keys", "R", "--size", "80x24")
	second := sb.mustRun("operator", "--keys", "R", "--size", "80x24")
	if withoutClock(first) != withoutClock(second) || strings.Contains(first, "UPDATED") || !strings.Contains(first, "no update found") {
		t.Fatalf("scripted output is not deterministic or shows an update:\n%s\n----\n%s", first, second)
	}
}
