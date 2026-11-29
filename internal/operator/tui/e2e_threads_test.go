package tui

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
)

// agentSend delivers a message to the operator inbox the way an agent does.
func (s *sandbox) agentSend(from, id, text string) {
	s.t.Helper()
	s.mustRun("message", "send", "--to", operator.Address(), "--from", from, "--id", id, "--text", text)
}

// seedThreads leaves one enveloped long conversation from an opaque workflow
// address and, newest, one plain reply from agent:two.
func (s *sandbox) seedThreads() {
	s.t.Helper()
	body, _ := json.Marshal(operator.MsgEnvelope{Thread: "rel-42", Text: longMessage()})
	s.agentSend(hashAddr, "seed-h1", operator.MsgTag+string(body))
	time.Sleep(10 * time.Millisecond)
	s.agentSend("agent:two", "seed-t1", "plain reply from agent two")
}

func (s *sandbox) threadsJSON() map[string]any {
	s.t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(s.mustRun("operator", "threads", "--format", "json")), &out); err != nil {
		s.t.Fatal(err)
	}
	return out
}

func TestStoreRoundTripPlainEnvelopedAndOperatorReply(t *testing.T) {
	sb := newSandbox(t)
	// Plain and enveloped replies to operator:<machine> become thread messages,
	// not asks, and the store listing no longer shows them (acked after indexing).
	sb.agentSend("agent:two", "rt-1", "plain reply")
	sb.agentSend("agent:two", "rt-2", operator.MsgTag+`{"thread":"job-7","task":"task-7","text":"enveloped reply"}`)
	list := sb.stillOpen()
	if strings.Contains(list, "malformed") && !strings.Contains(list, "malformed: 0") && !strings.Contains(list, `"malformed": 0`) && !strings.Contains(list, `"malformed":0`) {
		t.Fatalf("a plain reply must not be malformed: %s", list)
	}
	th := sb.threadsJSON()
	if th["threads"].(float64) != 2 || th["unread"].(float64) != 2 {
		t.Fatalf("threads = %v", th)
	}
	// Indexed before acked: the messages are acknowledged and the index has them.
	for _, id := range []string{"rt-1", "rt-2"} {
		out := sb.mustRun("message", "read", id, "--inbox", operator.Address(), "--format", "json")
		if !strings.Contains(out, "acked_at") {
			t.Fatalf("%s should be acknowledged after indexing: %s", id, out)
		}
	}
	// Operator reply inside the job-7 thread arrives with the thread id envelope.
	sb.mustRun("operator", "send", "--to", "agent:two", "--thread", "job-7", "--text", "thanks, proceed", "--id", "op-rt-1")
	msgs := sb.inbox("agent:two")
	if len(msgs) != 1 {
		t.Fatalf("inbox = %+v", msgs)
	}
	env, ok := operator.DecodeMsg(msgs[0].Text)
	if !ok || env.Thread != "job-7" || env.Text != "thanks, proceed" {
		t.Fatalf("reply envelope = %q", msgs[0].Text)
	}
	// A plain operator send stays plain.
	sb.mustRun("operator", "send", "--to", "agent:two", "--text", "plain note", "--id", "op-rt-2")
	for _, m := range sb.inbox("agent:two") {
		if m.ID == "op-rt-2" && m.Text != "plain note" {
			t.Fatalf("plain send changed: %q", m.Text)
		}
	}
	conv := sb.mustRun("operator", "thread", "job-7", "--format", "json")
	for _, want := range []string{"enveloped reply", "thanks, proceed", `"dir":"in"`, `"dir":"out"`} {
		if !strings.Contains(strings.ReplaceAll(conv, `": "`, `":"`), want) {
			t.Fatalf("thread lacks %q:\n%s", want, conv)
		}
	}
}

func TestPtyThreadsOpenScrollReplyEsc(t *testing.T) {
	sb := newSandbox(t)
	sb.listen("workflow:v1:9f3ac1e2d4b5a6978877665544332211ffeeddccbbaa00112233445566778899")
	sb.seedThreads()
	pty := openPty(t, 80, 24)
	cmd := pty.start(t, sb, "operator", "--refresh", "1s")
	pty.waitFrame(t, "unread 2")
	mustContain(t, pty.waitFrame(t, "T threads"), "thr", "agent 9f3ac")

	pty.send("T")
	pty.waitFrame(t, "Threads: 2, unread messages: 2")
	// Newest first: agent:two. Open the long conversation (second row).
	pty.send("j")
	pty.send("\r")
	frame := pty.waitFrame(t, "LAST LINE: end of the message")
	mustContain(t, frame, "[lines")
	// Scroll: PgUp, g (top), PgDn, G (bottom).
	pty.send("g")
	pty.waitFrame(t, "Paragraph A:")
	pty.send("\x1b[6~")
	pty.waitFrame(t, "Paragraph")
	pty.send("\x1b[5~")
	pty.send("G")
	pty.waitFrame(t, "LAST LINE")
	// Reply in the thread: m, text, Enter. The agent gets the thread id.
	pty.send("m")
	pty.waitFrame(t, "reply in thread rel-42")
	pty.send("thanks")
	pty.waitFrame(t, "message> thanks_")
	pty.send("\r")
	waitUntil(t, "thread reply delivered", 5*time.Second, func() bool { return len(sb.inbox(hashAddr)) == 1 })
	env, ok := operator.DecodeMsg(sb.inbox(hashAddr)[0].Text)
	if !ok || env.Thread != "rel-42" || env.Text != "thanks" {
		t.Fatalf("reply = %q", sb.inbox(hashAddr)[0].Text)
	}
	pty.waitFrame(t, "thanks")
	// Esc: conversation -> threads -> list -> quit.
	pty.send("\x1b")
	pty.waitFrame(t, "Threads: 2")
	pty.send("\x1b")
	pty.waitFrame(t, "T threads")
	pty.send("q")
	waitExit(t, cmd)
	pty.assertCooked(t)
	// Reading cleared the unread markers: a restart shows the history, no unread.
	th := sb.threadsJSON()
	if th["threads"].(float64) != 2 || th["unread"].(float64) != 1 {
		t.Fatalf("after restart threads = %v (agent:two stays unread)", th)
	}
}

func TestPtyPickerStartsThreadAndKillSwitchMidConversation(t *testing.T) {
	sb := newSandbox(t)
	sb.listen("task:fresh")
	sb.seedThreads()
	pty := openPty(t, 80, 24)
	cmd := pty.start(t, sb, "operator", "--refresh", "1s")
	pty.waitFrame(t, "T threads")
	pty.send("M")
	pty.waitFrame(t, "Message which recipient?")
	pty.send("/unmatched")
	pty.waitFrame(t, "no matching recipients")
	pty.send("\r")
	pty.waitFrame(t, "no matching recipients")
	pty.send("\x1b")
	pty.waitFrame(t, "/ filter")
	pty.send("/task:fresh")
	pty.waitFrame(t, "Filter: task:fresh")
	pty.send("\r")
	pty.waitFrame(t, "new thread task:fresh")
	pty.send("hello\r")
	waitUntil(t, "new thread message", 5*time.Second, func() bool { return len(sb.inbox("task:fresh")) == 1 })
	env, ok := operator.DecodeMsg(sb.inbox("task:fresh")[0].Text)
	if !ok || env.Thread != "task:fresh" || env.Text != "hello" {
		t.Fatalf("first message = %+v", env)
	}
	pty.waitFrame(t, "hello")
	// Kill switch while the conversation is open: everything drops.
	marker := sb.stateRoot() + "/operator.disabled"
	if err := writeFile(marker); err != nil {
		t.Fatal(err)
	}
	frame := pty.waitFrame(t, "disabled: marker file")
	if strings.Contains(frame, "hello") || strings.Contains(frame, "plain reply") {
		t.Fatalf("thread text visible while disabled:\n%s", frame)
	}
	pty.send("q")
	waitExit(t, cmd)
}

func TestTmuxThreadsEndToEnd(t *testing.T) {
	tmuxPath(t)
	sb := newSandbox(t)
	sb.listen("agent:two")
	sb.seedThreads()
	tm := newTmux(t, sb, 80, 24, sb.bin+" operator --refresh 1s")
	tm.waitFor("unread 2")
	tm.keys("T")
	tm.waitFor("Threads: 2")
	tm.keys("Enter")
	tm.waitFor("plain reply from agent two")
	tm.keys("m")
	tm.waitFor("reply in thread agent:two")
	tm.literal("on it")
	tm.keys("Enter")
	waitUntil(t, "tmux thread reply", 5*time.Second, func() bool { return len(sb.inbox("agent:two")) == 1 })
	env, ok := operator.DecodeMsg(sb.inbox("agent:two")[0].Text)
	if !ok || env.Thread != "agent:two" || env.Text != "on it" {
		t.Fatalf("reply = %+v", env)
	}
	tm.waitFor("on it")
	tm.keys("M")
	tm.waitFor("Message which recipient?")
	tm.keys("A")
	tm.waitFor("A show recent")
	tm.keys("/")
	tm.literal("agent:two")
	tm.waitFor("Filter: agent:two")
	tm.keys("Enter")
	tm.waitFor("reply in thread agent:two")
	tm.literal("found via picker")
	tm.keys("Enter")
	waitUntil(t, "tmux picker message", 5*time.Second, func() bool { return len(sb.inbox("agent:two")) == 2 })
	tm.waitFor("found via picker")
	// A new message from the agent shows up in the open conversation on refresh.
	sb.agentSend("agent:two", "seed-t2", "second plain reply")
	tm.waitFor("second plain reply")
	tm.keys("Escape")
	tm.waitFor("Threads: 2")
	tm.keys("Escape", "q")
	waitUntil(t, "tui exit", 5*time.Second, func() bool {
		out, err := tm.cmd("list-panes", "-t", "ops").CombinedOutput()
		return err != nil || len(out) == 0
	})
}

func writeFile(path string) error { return os.WriteFile(path, nil, 0o600) }

func TestPtyRestartStillShowsHistory(t *testing.T) {
	sb := newSandbox(t)
	sb.seedThreads()
	for run := 0; run < 2; run++ {
		pty := openPty(t, 80, 24)
		cmd := pty.start(t, sb, "operator", "--refresh", "1s")
		pty.waitFrame(t, "T threads")
		pty.send("T")
		frame := pty.waitFrame(t, "Threads: 2")
		mustContain(t, frame, "agent:two", "plain reply from agent two")
		if run == 0 {
			pty.send("\r")
			pty.waitFrame(t, "plain reply from agent two")
		}
		pty.send("\x03")
		waitExit(t, cmd)
	}
	// The first run read agent:two; the second run shows the history but only the
	// untouched thread is unread.
	if th := sb.threadsJSON(); th["unread"].(float64) != 1 || th["threads"].(float64) != 2 {
		t.Fatalf("threads = %v", th)
	}
}
