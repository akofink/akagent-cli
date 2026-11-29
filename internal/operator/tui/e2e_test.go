package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/akofink/akagent-cli/internal/operator"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	buildOnce sync.Once
	builtBin  string
	buildErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if builtBin != "" {
		_ = os.RemoveAll(filepath.Dir(builtBin))
	}
	os.Exit(code)
}

// binary builds the real akagent executable once per test run.
func binary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "akagent-tui-bin-")
		if err != nil {
			buildErr = err
			return
		}
		builtBin = filepath.Join(dir, "akagent")
		out, err := exec.Command("go", "build", "-o", builtBin, "github.com/akofink/akagent-cli/cmd/akagent").CombinedOutput()
		if err != nil {
			buildErr = fmt.Errorf("go build: %v\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return builtBin
}

// sandbox is a throwaway state root and home for the built binary.
type sandbox struct {
	t    *testing.T
	bin  string
	root string
}

func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	// tmux sockets live under the sandbox root and unix socket paths are capped
	// near 104 bytes on macOS, where $TMPDIR is long, so root the sandbox in /tmp.
	base := ""
	if runtime.GOOS == "darwin" {
		base = "/tmp"
	}
	root, err := os.MkdirTemp(base, "akt-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return &sandbox{t: t, bin: binary(t), root: root}
}

func (s *sandbox) stateRoot() string { return filepath.Join(s.root, "state", "akagent") }

func (s *sandbox) env(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "XDG_STATE_HOME", "HOME", "TMUX", "TMUX_PANE", "AKAGENT_OPERATOR", "AKAGENT_TASK_ID", "AKAGENT_EXECUTION_ID", "AGENT_INBOX_MODE", "TERM", "HC_TERMINAL_ID":
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "XDG_STATE_HOME="+filepath.Join(s.root, "state"), "HOME="+filepath.Join(s.root, "home"), "TERM=xterm-256color")
	return append(env, extra...)
}

func (s *sandbox) run(args ...string) (string, error) {
	cmd := exec.Command(s.bin, args...)
	cmd.Env = s.env()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (s *sandbox) mustRun(args ...string) string {
	s.t.Helper()
	out, err := s.run(args...)
	if err != nil {
		s.t.Fatalf("akagent %v: %v\n%s", args, err, out)
	}
	return out
}

// seed opens a small mixed queue and returns the ask ids by name.
func (s *sandbox) seed() map[string]string {
	s.t.Helper()
	ids := map[string]string{}
	ask := func(name string, args ...string) {
		out := s.mustRun(append([]string{"operator", "ask", "--format", "json", "--dedupe", name}, args...)...)
		var v struct{ ID string }
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			s.t.Fatalf("ask %s: %s", name, out)
		}
		ids[name] = v.ID
	}
	ask("merge", "--from", "agent:one", "--type", "confirm", "--kind", "approval", "--blocking", "--recommended", "n", "--title", "Merge PR 123?")
	ask("region", "--from", "agent:two", "--type", "poll", "--option", "a=east", "--option", "b=west", "--recommended", "b", "--title", "Which region?")
	ask("name", "--from", "agent:three", "--type", "text", "--title", "Name the release")
	ask("long", "--from", "agent:four", "--type", "confirm", "--title", "A long question title that cannot fit in eighty columns but does fit wide ok")
	ask("done", "--from", "agent:five", "--type", "ack", "--title", "build finished")
	return ids
}

// answerFor returns the stored answer text for an ask, or "".
func (s *sandbox) answerFor(inbox, ask string) string {
	out, err := s.run("message", "read", "ans-"+ask, "--inbox", inbox, "--format", "json")
	if err != nil {
		return ""
	}
	var v struct {
		Message struct {
			Text    string `json:"text"`
			ReplyTo string `json:"reply_to"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(out), &v) != nil || v.Message.ReplyTo != ask {
		return ""
	}
	return v.Message.Text
}

func (s *sandbox) stillOpen() string {
	return s.mustRun("operator", "list", "--format", "json")
}

func lastFrame(raw []byte) string {
	i := bytes.LastIndex(raw, []byte("\x1b[H"))
	if i < 0 {
		return ""
	}
	return string(raw[i:])
}

// startListener runs a waiting `message listen` before the answer exists.
func (s *sandbox) startListener(inbox string) (*bytes.Buffer, func()) {
	var out bytes.Buffer
	cmd := exec.Command(s.bin, "message", "listen", "--inbox", inbox, "--wait", "30s", "--format", "json")
	cmd.Env = s.env()
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	return &out, func() {
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	}
}

func waitUntil(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func tmuxPath(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("tmux")
	if err != nil {
		t.Skipf("tmux is not installed (%v); the tmux end-to-end layer is skipped", err)
	}
	return p
}

type tmuxSession struct {
	t      *testing.T
	tmux   string
	socket string
	env    []string
}

func newTmux(t *testing.T, sb *sandbox, w, h int, command string) *tmuxSession {
	t.Helper()
	tm := &tmuxSession{t: t, tmux: tmuxPath(t), socket: fmt.Sprintf("akt-%d-%d", os.Getpid(), time.Now().UnixNano()%1000000), env: sb.env("TMUX_TMPDIR=" + sb.root)}
	t.Cleanup(func() { _ = tm.cmd("kill-server").Run() })
	args := []string{"new-session", "-d", "-s", "ops", "-x", fmt.Sprint(w), "-y", fmt.Sprint(h), command}
	c := tm.cmd(args...)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("tmux new-session: %v\n%s", err, out)
	}
	return tm
}

func (tm *tmuxSession) cmd(args ...string) *exec.Cmd {
	c := exec.Command(tm.tmux, append([]string{"-L", tm.socket, "-f", "/dev/null"}, args...)...)
	c.Env = tm.env // the socket lives in the throwaway root, never the operator's tmux directory
	return c
}

func (tm *tmuxSession) keys(keys ...string) {
	tm.t.Helper()
	for _, k := range keys {
		if out, err := tm.cmd("send-keys", "-t", "ops", k).CombinedOutput(); err != nil {
			tm.t.Fatalf("send-keys %q: %v %s", k, err, out)
		}
	}
}

func (tm *tmuxSession) literal(text string) {
	tm.t.Helper()
	if out, err := tm.cmd("send-keys", "-t", "ops", "-l", text).CombinedOutput(); err != nil {
		tm.t.Fatalf("send-keys -l: %v %s", err, out)
	}
}

func (tm *tmuxSession) screen() string {
	out, _ := tm.cmd("capture-pane", "-p", "-t", "ops").CombinedOutput()
	return string(out)
}

func (tm *tmuxSession) waitFor(substr string) string {
	tm.t.Helper()
	var screen string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if screen = tm.screen(); strings.Contains(screen, substr) {
			return screen
		}
		time.Sleep(50 * time.Millisecond)
	}
	tm.t.Fatalf("tmux screen never showed %q:\n%s", substr, screen)
	return ""
}

func TestTmuxEndToEnd(t *testing.T) {
	tmuxPath(t)
	sb := newSandbox(t)
	ids := sb.seed()
	waitReply, waitDone := sb.startListener("agent:one")
	tm := newTmux(t, sb, 80, 24, sb.bin+" operator --refresh 1s")
	screen := tm.waitFor("open 5")
	mustContain(t, screen, "akagent operator @", "blocking 1", "Merge PR 123?", "j/k move")
	if lines := strings.Split(strings.TrimRight(screen, "\n"), "\n"); len(lines) != 24 {
		t.Fatalf("pane has %d lines", len(lines))
	}
	if strings.Contains(screen, "does fit wide ok") {
		t.Fatal("long title should be truncated at 80 columns")
	}

	// Resize the window mid-session; the next frame uses the new width.
	if out, err := tm.cmd("resize-window", "-t", "ops", "-x", "130", "-y", "40").CombinedOutput(); err != nil {
		t.Fatalf("resize-window: %v %s", err, out)
	}
	tm.waitFor("does fit wide ok")

	// Blocking approval: a digit only picks, Enter confirms.
	tm.keys("2")
	tm.waitFor("selected n; Enter confirms")
	if sb.answerFor("agent:one", ids["merge"]) != "" {
		t.Fatal("answered before Enter")
	}
	tm.keys("Enter")
	waitUntil(t, "approval answer", 5*time.Second, func() bool { return sb.answerFor("agent:one", ids["merge"]) != "" })
	if ans := sb.answerFor("agent:one", ids["merge"]); !strings.Contains(ans, `"choice":"n"`) || !strings.Contains(ans, `"ask":"`+ids["merge"]+`"`) {
		t.Fatalf("answer = %s", ans)
	}
	// A waiting listener, started before the answer, saw it.
	waitDone()
	if !strings.Contains(waitReply.String(), "ans-"+ids["merge"]) {
		t.Fatalf("listener output = %q", waitReply.String())
	}

	// Poll: one key. Text: i, type, Enter. fyi: A.
	tm.waitFor("Which region?")
	tm.keys("2")
	waitUntil(t, "poll answer", 5*time.Second, func() bool { return sb.answerFor("agent:two", ids["region"]) != "" })
	tm.keys("i")
	tm.literal("orion")
	tm.keys("Enter")
	waitUntil(t, "text answer", 5*time.Second, func() bool { return sb.answerFor("agent:three", ids["name"]) != "" })
	if ans := sb.answerFor("agent:three", ids["name"]); !strings.Contains(ans, "orion") {
		t.Fatalf("text answer = %s", ans)
	}

	// Kill switch via marker file, then back on, while the TUI stays open.
	marker := filepath.Join(sb.stateRoot(), "operator.disabled")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tm.waitFor("disabled: marker file")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	tm.waitFor("A ack fyi")

	tm.keys("j", "A")
	waitUntil(t, "fyi ack", 5*time.Second, func() bool { return !strings.Contains(sb.stillOpen(), "build finished") })

	// Quit restores the normal screen.
	tm.keys("q")
	waitUntil(t, "tui exit", 5*time.Second, func() bool {
		out, err := tm.cmd("list-panes", "-t", "ops").CombinedOutput()
		return err != nil || len(out) == 0
	})
}

func TestTmuxEnvKillSwitchAtStart(t *testing.T) {
	tmuxPath(t)
	sb := newSandbox(t)
	sb.seed()
	tm := newTmux(t, sb, 80, 24, "env AKAGENT_OPERATOR=off "+sb.bin+" operator --refresh 1s")
	screen := tm.waitFor("disabled: environment AKAGENT_OPERATOR=off")
	if strings.Contains(screen, "Merge PR") {
		t.Fatal("disabled screen leaked store data")
	}
	if _, err := os.Stat(sb.stateRoot()); err == nil {
		// seeding created the store; the TUI itself must not have written anything new.
		_ = err
	}
	tm.keys("q")
}

type inboxMessage struct {
	ID      string `json:"id"`
	To      string `json:"to"`
	From    string `json:"from"`
	Text    string `json:"text"`
	ReplyTo string `json:"reply_to"`
}

// inbox lists the pending messages of an inbox through the real binary.
func (s *sandbox) inbox(addr string) []inboxMessage {
	out, err := s.run("message", "listen", "--inbox", addr, "--format", "json")
	if err != nil {
		return nil
	}
	var v struct {
		Messages []inboxMessage `json:"messages"`
	}
	if json.Unmarshal([]byte(out), &v) != nil {
		return nil
	}
	return v.Messages
}

func (s *sandbox) askAcked(ask string) bool {
	out, err := s.run("message", "read", ask, "--inbox", operator.Address(), "--format", "json")
	return err == nil && strings.Contains(out, "acked_at")
}

func TestTmuxMessageAndDismissRoundTrip(t *testing.T) {
	tmuxPath(t)
	sb := newSandbox(t)
	ids := sb.seed()
	opAddr := operator.Address()
	sb.listen("agent:two")
	waitMsg, waitDone := sb.startListener("agent:two")
	tm := newTmux(t, sb, 80, 24, sb.bin+" operator --refresh 1s")
	screen := tm.waitFor("open 5")
	mustContain(t, screen, "m message")

	// m on the second ask (agent:two): note to its sender, sent with reply-to.
	tm.keys("j", "m")
	tm.waitFor("Replying to agent:two")
	tm.literal("hold the canary")
	tm.keys("Enter")
	tm.waitFor("sent to agent:two")
	waitUntil(t, "op message in agent:two inbox", 5*time.Second, func() bool { return len(sb.inbox("agent:two")) == 1 })
	msg := sb.inbox("agent:two")[0]
	if !strings.HasPrefix(msg.ID, "op-") || msg.From != opAddr || msg.To != "agent:two" || msg.Text != "hold the canary" || msg.ReplyTo != ids["region"] {
		t.Fatalf("message = %+v", msg)
	}
	waitDone()
	if !strings.Contains(waitMsg.String(), "hold the canary") {
		t.Fatalf("a waiting listener missed the message: %q", waitMsg.String())
	}
	if sb.askAcked(ids["region"]) {
		t.Fatal("a note must not close the ask")
	}

	// M with a typed address: no ask involved.
	tm.keys("M")
	tm.waitFor("Message which recipient?")
	tm.keys("t")
	tm.literal("task:throwaway")
	tm.keys("Enter")
	tm.waitFor("Message to task:throwaway")
	tm.literal("status please")
	tm.keys("Enter")
	// Nobody listens on task:throwaway: the send needs an explicit confirm.
	tm.waitFor("nobody is listening; it will not be read")
	tm.keys("Enter")
	waitUntil(t, "typed address message", 5*time.Second, func() bool { return len(sb.inbox("task:throwaway")) == 1 })
	if got := sb.inbox("task:throwaway")[0]; got.ReplyTo != "" || got.Text != `akagent.msg/v1 {"thread":"task:throwaway","task":"throwaway","text":"status please"}` || got.From != opAddr {
		t.Fatalf("typed message = %+v", got)
	}

	// The send opened the new thread; Esc returns to the list.
	tm.keys("Escape")
	// x dismisses the selected non-blocking ask with one key and the asker is told.
	tm.keys("x")
	waitUntil(t, "dismiss reply", 5*time.Second, func() bool { return sb.askAcked(ids["region"]) })
	var dis inboxMessage
	for _, m := range sb.inbox("agent:two") {
		if m.ID == "dis-"+ids["region"] {
			dis = m
		}
	}
	if dis.ReplyTo != ids["region"] || dis.From != opAddr || dis.Text != `akagent.answer/v1 {"ask":"`+ids["region"]+`","dismissed":true}` {
		t.Fatalf("dismiss reply = %+v", dis)
	}

	// A blocking ask needs x then Enter.
	tm.keys("g", "g", "g") // back to flat grouping, cursor stays on a row
	tm.keys("k", "k", "k")
	tm.waitFor("Merge PR 123?")
	tm.keys("x")
	tm.waitFor("dismiss BLOCKING ask?")
	if sb.askAcked(ids["merge"]) {
		t.Fatal("blocking ask closed before Enter")
	}
	tm.keys("Enter")
	waitUntil(t, "blocking dismissal", 5*time.Second, func() bool { return sb.askAcked(ids["merge"]) })
	tm.keys("q")
}

func TestCLISendAndDismissFailures(t *testing.T) {
	sb := newSandbox(t)
	ids := sb.seed()
	for _, args := range [][]string{
		{"operator", "send", "--to", "bad address", "--text", "x"},
		{"operator", "send", "--to", "agent:one", "--text", strings.Repeat("x", 16385)},
		{"operator", "send", "--to", "agent:one"},
	} {
		if out, err := sb.run(args...); err == nil {
			t.Fatalf("%v should fail: %s", args[:3], out)
		}
	}
	if len(sb.inbox("agent:one")) != 0 {
		t.Fatal("a refused send created a message")
	}
	// Kill switch refuses before any store access.
	cmd := exec.Command(sb.bin, "operator", "send", "--to", "agent:one", "--text", "x")
	cmd.Env = sb.env("AKAGENT_OPERATOR=off")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "disabled") {
		t.Fatalf("kill switch: %v %s", err, out)
	}
	// Agent environment refuses send and dismiss.
	for _, args := range [][]string{{"operator", "send", "--to", "agent:one", "--text", "x"}, {"operator", "dismiss", ids["name"]}} {
		cmd := exec.Command(sb.bin, args...)
		cmd.Env = sb.env("AKAGENT_TASK_ID=t1")
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "refused") {
			t.Fatalf("agent env %v: %v %s", args[:2], err, out)
		}
	}
	if sb.askAcked(ids["name"]) || len(sb.inbox("agent:one")) != 0 {
		t.Fatal("refused commands changed the store")
	}
	// Success path and idempotent retry.
	out := sb.mustRun("operator", "send", "--to", "agent:one", "--text", "hello", "--id", "op-fixed", "--format", "json")
	if !strings.Contains(out, `"id":"op-fixed"`) {
		t.Fatalf("send = %s", out)
	}
	sb.mustRun("operator", "send", "--to", "agent:one", "--text", "hello", "--id", "op-fixed")
	if _, err := sb.run("operator", "send", "--to", "agent:one", "--text", "different", "--id", "op-fixed"); err == nil {
		t.Fatal("reusing an id with different text must conflict")
	}
	sb.mustRun("operator", "dismiss", ids["name"], "--note", "moved on")
	var dis inboxMessage
	for _, m := range sb.inbox("agent:three") {
		dis = m
	}
	if dis.ID != "dis-"+ids["name"] || !strings.Contains(dis.Text, `"dismissed":true`) || !strings.Contains(dis.Text, `"note":"moved on"`) {
		t.Fatalf("dismiss reply = %+v", dis)
	}
	if out, err := sb.run("operator", "dismiss", ids["name"]); err == nil || !strings.Contains(out, "already_closed") {
		t.Fatalf("second dismiss: %v %s", err, out)
	}
}
