package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/akofink/akagent-cli/internal/operator"
	"github.com/akofink/akagent-cli/internal/store"
)

var hashAddr = "workflow:v1:9f3ac1e2d4b5a6978877665544332211ffeeddccbbaa00112233445566778899"

// deliver puts a message in the operator inbox, as an agent would.
func (f *fixture) deliver(age time.Duration, from, id, text, replyTo string) {
	f.t.Helper()
	_, _, err := f.st.CreateMessage(store.Message{ID: id, To: f.svc.Address, From: from, Text: text, ReplyTo: replyTo, CreatedAt: fixtureNow.Add(-age)})
	if err != nil {
		f.t.Fatal(err)
	}
}

func msgText(t *testing.T, env operator.MsgEnvelope) string {
	t.Helper()
	text, err := operator.EncodeMsg(env)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// conversations seeds three conversations: an opaque workflow address that
// replies with an envelope, a task address with a task record, and a plain
// sender.
func (f *fixture) conversations() {
	f.t.Helper()
	if err := f.st.WriteManifest("build-ci", store.Manifest{Title: "Build pipeline", Lifecycle: "running", Condition: "active", HeartbeatAt: fixtureNow}); err != nil {
		f.t.Fatal(err)
	}
	f.deliver(50*time.Minute, hashAddr, "m-h1", msgText(f.t, operator.MsgEnvelope{Thread: "rel-42", Text: "I finished the release notes draft. Should I open the PR against main or against the release branch? The diff is small but touches the changelog."}), "")
	f.deliver(40*time.Minute, hashAddr, "m-h2", msgText(f.t, operator.MsgEnvelope{Thread: "rel-42", Text: "Also: CI is green on the draft."}), "")
	f.deliver(12*time.Minute, "task:build-ci", "m-b1", "Build 41 is flaky on the arm runner; retrying once more before I escalate.", "")
	f.deliver(3*time.Minute, "agent:two", "m-t1", "plain reply from agent two", "")
	f.listen("agent:two", "task:build-ci", hashAddr)
}

func (f *fixture) threadByPeer(peer string) operator.ThreadSummary {
	f.t.Helper()
	tl, err := f.svc.Threads()
	if err != nil {
		f.t.Fatal(err)
	}
	for _, th := range tl.Threads {
		if th.Peer == peer {
			return th
		}
	}
	f.t.Fatalf("no thread for %s in %+v", peer, tl.Threads)
	return operator.ThreadSummary{}
}

func TestThreadsListOpenReplyFlowAndKeystrokes(t *testing.T) {
	f := newFixture(t)
	f.conversations()
	s := f.session()
	if s.M.ThreadUnread != 4 || len(s.M.Threads) != 3 {
		t.Fatalf("threads = %d unread %d", len(s.M.Threads), s.M.ThreadUnread)
	}
	// Names: the task title for task:<id>, the short stable form for a hash.
	screen := render(s, 80, 24)
	mustContain(t, screen, "unread 4", "Build pipel", "agent 9f3ac", "T threads")
	// Open the build thread from the list and reply with a short line:
	// T, Enter, m, text (2 chars here), Enter. The thread with the newest message is first.
	keys := 0
	press := func(script string) {
		ks, err := ParseScript(script)
		if err != nil {
			t.Fatal(err)
		}
		keys += len(ks)
		s.keys(script)
	}
	press("T")
	if s.M.Mode != ModeThreads {
		t.Fatal("T opens the threads view")
	}
	mustContain(t, render(s, 80, 24), "Threads: 3, unread messages: 4", "agent:two", "Build pipeline")
	press("<Enter>") // newest thread: agent:two
	if s.M.Mode != ModeThread {
		t.Fatalf("mode = %v", s.M.Mode)
	}
	mustContain(t, render(s, 80, 24), "plain reply from agent two", "[new]")
	if got := f.threadByPeer("agent:two").Unread; got != 0 {
		t.Fatalf("opening must clear unread, got %d", got)
	}
	press("m")
	press("ok")
	press("<Enter>")
	if keys != 6 {
		t.Fatalf("keystrokes = %d, want 6 (T Enter m o k Enter)", keys)
	}
	msgs, _ := f.st.PendingMessages("agent:two", 10)
	if len(msgs) != 1 {
		t.Fatalf("sent = %+v", msgs)
	}
	env, ok := operator.DecodeMsg(msgs[0].Text)
	if !ok || env.Thread != "agent:two" || env.Text != "ok" || msgs[0].ReplyTo != "m-t1" {
		t.Fatalf("reply = %+v %+v", msgs[0], env)
	}
	// The conversation shows the reply at the bottom, and Esc steps back out.
	mustContain(t, render(s, 80, 24), "you  ", "ok")
	s.keys("<Esc>")
	if s.M.Mode != ModeThreads {
		t.Fatalf("Esc returns to the threads view, got %v", s.M.Mode)
	}
	s.keys("<Esc>")
	if s.M.Mode != ModeList {
		t.Fatal("Esc returns to the list")
	}
}

func TestThreadRowsInMainListAfterAsks(t *testing.T) {
	f := newFixture(t)
	f.mixed()
	f.conversations()
	s := f.session()
	rows, _ := s.M.resolve()
	lastAsk, firstThread := -1, -1
	for i, r := range rows {
		if r.Thread != nil && firstThread < 0 {
			firstThread = i
		}
		if r.Thread == nil && !r.Header {
			lastAsk = i
		}
	}
	if firstThread < 0 || firstThread < lastAsk {
		t.Fatalf("threads must follow asks: ask %d thread %d", lastAsk, firstThread)
	}
	screen := render(s, 120, 40)
	mustContain(t, screen, "thr", "2 new", "Build pipel")
	// Enter on a thread row opens the conversation and clears unread; digits and
	// ask-only keys do not act on it.
	for range rows[:firstThread] {
		s.keys("j")
	}
	s.keys("x")
	if s.M.Mode != ModeList || !strings.Contains(s.M.Message, "conversation") {
		t.Fatalf("x on a thread row: %q", s.M.Message)
	}
	s.keys("<Enter>")
	if s.M.Mode != ModeThread {
		t.Fatalf("Enter on a thread row opens it: %v", s.M.Mode)
	}
	s.keys("<Esc>")
	if s.M.Mode != ModeList {
		t.Fatal("Esc returns to the list")
	}
	// Once read, the thread leaves the main list but stays under T.
	for _, r := range func() []row { rr, _ := s.M.resolve(); return rr }() {
		if r.Thread != nil && r.Thread.Unread > 0 && r.Thread.ID == s.M.Threads[0].ID && s.M.Threads[0].Unread > 0 {
			t.Fatal("read thread still has unread")
		}
	}
}

func TestPlainAndEnvelopedRepliesShowInThread(t *testing.T) {
	f := newFixture(t)
	f.deliver(5*time.Minute, hashAddr, "p1", "plain, no envelope", "")
	f.deliver(4*time.Minute, hashAddr, "p2", msgText(t, operator.MsgEnvelope{Text: "enveloped without a thread id"}), "")
	s := f.session()
	if len(s.M.Threads) != 1 || s.M.Threads[0].Count != 2 {
		t.Fatalf("both belong to the sender thread: %+v", s.M.Threads)
	}
	if s.M.Mode != ModeList || len(s.M.Items) != 0 {
		t.Fatal("a plain message must not be an ask")
	}
	s.keys("T<Enter>")
	mustContain(t, render(s, 80, 24), "plain, no envelope", "enveloped without a thread id", "agent 9f3ac1e2")
	s.keys("i") // addresses are behind the details key
	mustContain(t, render(s, 80, 24), hashAddr[:40])
}

func TestRestartKeepsHistory(t *testing.T) {
	f := newFixture(t)
	f.conversations()
	s := f.session()
	s.keys("T<Enter>")
	s.keys("<Esc><Esc>")
	// A new session (a TUI restart) sees the history although nothing is pending.
	if pending, _ := f.st.PendingMessages(f.svc.Address, 10); len(pending) != 0 {
		t.Fatalf("messages should be acked, pending = %d", len(pending))
	}
	s2 := f.session()
	if len(s2.M.Threads) != 3 || s2.M.ThreadUnread != 3 {
		t.Fatalf("restart: threads %d unread %d", len(s2.M.Threads), s2.M.ThreadUnread)
	}
	s2.keys("T")
	mustContain(t, render(s2, 80, 24), "Threads: 3", "Build pipeline", "agent 9f3ac1e2")
}

// longMessage is more than a screenful with paragraphs, a long token, wide
// characters and a control sequence.
func longMessage() string {
	var b strings.Builder
	for i := 1; i <= 14; i++ {
		b.WriteString("Paragraph ")
		b.WriteString(string(rune('A' + i - 1)))
		b.WriteString(": the migration plan touches the billing pipeline, the queue consumers, and the nightly reconciliation job, so please read every line before answering.\n")
	}
	b.WriteString("token " + strings.Repeat("0123456789", 12) + "\n")
	b.WriteString("wide 界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界\n")
	b.WriteString("LAST LINE: end of the message\x1b[2J")
	return b.String()
}

func TestConversationScrollsAndWrapsToTheEnd(t *testing.T) {
	f := newFixture(t)
	f.deliver(time.Hour, "agent:long", "l1", longMessage(), "")
	s := f.session()
	s.keys("T<Enter>")
	w, h := 80, 24
	all := s.M.conversationLines(w)
	for _, l := range all {
		if textWidth(l) > w {
			t.Fatalf("line wider than the pane: %q", l)
		}
		if strings.ContainsAny(l, "\x1b") {
			t.Fatalf("control survived: %q", l)
		}
	}
	// Newest at the bottom: the view starts at the end.
	screen := render(s, w, h)
	mustContain(t, screen, "LAST LINE: end of the message?[2J", "[lines")
	if strings.Contains(screen, "Paragraph A:") {
		t.Fatal("the top of a long message is above the fold")
	}
	// k and PgUp scroll up, g jumps to the top, G back to the bottom.
	s.keys("<PgUp>")
	if s.M.stick {
		t.Fatal("scrolling up leaves follow mode")
	}
	s.keys("g")
	top := render(s, w, h)
	mustContain(t, top, "Paragraph A:")
	if strings.Contains(top, "LAST LINE") {
		t.Fatal("g shows the top")
	}
	s.keys("j")
	if s.M.topFor(len(all), h-3) != 1 {
		t.Fatalf("j moves one line, top = %d", s.M.scroll)
	}
	// Page down repeatedly: every line of the message is seen exactly through the pages.
	seen := map[string]bool{}
	s.keys("g")
	for i := 0; i < 20; i++ {
		for _, l := range strings.Split(render(s, w, h), "\n") {
			seen[strings.TrimSpace(l)] = true
		}
		s.keys("<PgDn>")
	}
	for _, l := range all {
		if strings.TrimSpace(l) != "" && !seen[strings.TrimSpace(l)] {
			t.Fatalf("line never visible while paging: %q", l)
		}
	}
	s.keys("G")
	if !s.M.stick {
		t.Fatal("G follows the newest message")
	}
	// Scrolling cannot overshoot: extra j at the end keeps the last line visible.
	s.keys("jjjj")
	mustContain(t, render(s, w, h), "LAST LINE")
	s.keys("kkkk")
	if s.M.scroll < 0 {
		t.Fatal("negative scroll")
	}
}

func TestAskDetailScrollsWhileJKStillMovesForShortAsks(t *testing.T) {
	f := newFixture(t)
	f.ask(time.Hour, "agent:a", operator.Envelope{Type: "text", Title: "Long one", Detail: strings.Repeat("Line of background text that keeps going and going. ", 19), Dedupe: "a"})
	f.ask(30*time.Minute, "agent:b", operator.Envelope{Type: "text", Title: "Short one", Dedupe: "b"})
	s := f.session()
	s.M.SetSize(80, 12)
	s.keys("<Enter>")
	before := render(s, 80, 12)
	mustContain(t, before, "Long one", "[lines 1-")
	s.keys("<PgDn>")
	after := render(s, 80, 12)
	if before == after || strings.Contains(after, "Long one") {
		t.Fatalf("PgDn must scroll the detail:\n%s", after)
	}
	s.keys("G")
	mustContain(t, render(s, 80, 12), "Open response")
	s.keys("g")
	mustContain(t, render(s, 80, 12), "Long one")
	// j scrolls the overflowing detail; it does not move to the next ask.
	s.keys("j")
	if s.M.detailKey != s.M.Items[0].ID {
		t.Fatal("j must scroll, not move, while the text overflows")
	}
	// A short ask keeps j/k as next/previous.
	s.keys("<Esc>j<Enter>")
	mustContain(t, render(s, 80, 12), "Short one")
	s.keys("k")
	mustContain(t, render(s, 80, 12), "Long one")
}

func TestComposeDraftWrapsAtPaneWidth(t *testing.T) {
	f := newFixture(t)
	f.conversations()
	s := f.session()
	s.keys("T<Enter>m")
	s.keys(strings.Repeat("wrapping words ", 12) + "end")
	screen := render(s, 80, 24)
	if !strings.Contains(screen, "│ wrapping words wrapping") {
		t.Fatalf("draft not shown wrapped:\n%s", screen)
	}
	for _, l := range strings.Split(screen, "\n") {
		if textWidth(l) > 80 {
			t.Fatalf("line wider than 80: %q", l)
		}
	}
	// A very long draft keeps its end (the cursor) visible.
	s.keys(strings.Repeat("filler ", 200) + "TAIL")
	mustContain(t, render(s, 80, 24), "TAIL_")
}

func TestSendInThreadFailuresKeepDraft(t *testing.T) {
	f := newFixture(t)
	f.conversations()
	s := f.session()
	s.keys("T<Enter>m")
	// Oversize: within the compose limit but too big once wrapped in the envelope.
	s.M.input = strings.Repeat("a", MaxMessageBytes-5)
	s.keys("<Enter>")
	if s.M.Mode != ModeInput || !strings.Contains(s.M.inputErr, "too long") || s.M.input == "" {
		t.Fatalf("oversize: mode %v err %q", s.M.Mode, s.M.inputErr)
	}
	if msgs, _ := f.st.PendingMessages("agent:two", 10); len(msgs) != 0 {
		t.Fatal("an oversize message was sent")
	}
	s.keys("<Esc>")
	if s.M.Mode != ModeThread {
		t.Fatal("Esc returns to the conversation")
	}
	// Offline store: the send fails, draft kept.
	f.sendErr = errBoom
	s.keys("m<C-u>keep me<Enter>") // the oversize draft is kept until cleared
	if s.M.Mode != ModeInput || s.M.input != "keep me" {
		t.Fatalf("offline: %v %q", s.M.Mode, s.M.input)
	}
}

func TestKillSwitchMidThreadDropsEverything(t *testing.T) {
	f := newFixture(t)
	f.conversations()
	s := f.session()
	s.keys("T<Enter>mdraft")
	f.sw = operator.SwitchState{Reason: "marker file exists"}
	// Remove any trace to prove nothing reads the index while disabled.
	idx := filepath.Join(f.st.Root(), operator.IndexFile)
	before, _ := os.Stat(idx)
	s.keys("<Enter>")
	screen := render(s, 80, 24)
	mustContain(t, screen, "disabled: marker file exists")
	for _, leak := range []string{"plain reply", "draft", "Build pipeline"} {
		if strings.Contains(screen, leak) {
			t.Fatalf("%q still on screen while disabled", leak)
		}
	}
	if len(s.M.Threads) != 0 || s.M.thr != nil || s.M.thrID != "" {
		t.Fatal("thread state must be dropped")
	}
	if msgs, _ := f.st.PendingMessages("agent:two", 10); len(msgs) != 0 {
		t.Fatal("a message was sent while disabled")
	}
	after, _ := os.Stat(idx)
	if before.ModTime() != after.ModTime() || before.Size() != after.Size() {
		t.Fatal("the index changed while disabled")
	}
	// New incoming message stays un-acked and un-indexed while disabled.
	f.deliver(time.Minute, "agent:two", "late", "late", "")
	s.Refresh()
	if m, _ := f.st.ReadMessage(f.svc.Address, "late"); m.AckedAt != nil {
		t.Fatal("ingest ran while disabled")
	}
	// Recovery.
	f.sw = operator.SwitchState{Enabled: true, Reason: "enabled"}
	s.Refresh()
	if len(s.M.Threads) != 3 {
		t.Fatalf("threads after re-enable = %d", len(s.M.Threads))
	}
}

func TestUnreadableAndCorruptIndex(t *testing.T) {
	f := newFixture(t)
	f.conversations()
	s := f.session()
	idx := filepath.Join(f.st.Root(), operator.IndexFile)
	// Corrupt line in the middle: skipped with a visible warning, history kept.
	data, err := os.ReadFile(idx)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(idx, append([]byte("{broken\n"), data...), 0o600); err != nil {
		t.Fatal(err)
	}
	s.Refresh()
	mustContain(t, render(s, 80, 24), "threads: 1 corrupt")
	if len(s.M.Threads) != 3 {
		t.Fatalf("history lost to a corrupt line: %d", len(s.M.Threads))
	}
	// Unreadable index: incoming messages stay pending, the screen says why, and
	// asks keep working.
	if err := os.Remove(idx); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(idx, 0o700); err != nil {
		t.Fatal(err)
	}
	f.deliver(time.Minute, "agent:new", "n1", "arrives while the index is broken", "")
	s.Refresh()
	screen := render(s, 80, 24)
	mustContain(t, screen, "thread index")
	if m, _ := f.st.ReadMessage(f.svc.Address, "n1"); m.AckedAt != nil {
		t.Fatal("a message was acknowledged without being indexed")
	}
	if len(s.M.Items) != 0 {
		t.Fatal("the unindexed message must not appear as a malformed ask")
	}
}

func TestAgentEnvironmentIsReadOnlyForThreads(t *testing.T) {
	f := newFixture(t)
	f.conversations()
	f.svc.ReadOnly = true
	s := f.session()
	s.M.ReadOnly = "AKAGENT_TASK_ID"
	if len(s.M.Threads) != 0 {
		t.Fatalf("a read-only view must not ingest: %+v", s.M.Threads)
	}
	if pending, _ := f.st.PendingMessages(f.svc.Address, 10); len(pending) != 4 {
		t.Fatalf("nothing may be acknowledged by a read-only view, pending %d", len(pending))
	}
	s.keys("T")
	s.keys("m")
	s.keys("M")
	if s.M.Mode == ModeInput || s.M.Mode == ModePick {
		t.Fatalf("an agent environment cannot compose: %v", s.M.Mode)
	}
	if !strings.Contains(s.M.Message, "refused") {
		t.Fatalf("message = %q", s.M.Message)
	}
}

func TestThreadTextIsNeutralizedAndWidthSafe(t *testing.T) {
	f := newFixture(t)
	evil := "ok \x1b]0;pwned\x07 \x1b[31mred\u202e 界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界"
	f.deliver(time.Minute, "agent:evil", "e1", msgText(t, operator.MsgEnvelope{Name: "Name\x1b[2J", Text: evil}), "")
	s := f.session()
	for _, size := range [][2]int{{80, 24}, {20, 6}, {120, 40}} {
		for _, key := range []string{"", "T", "<Enter>"} {
			s.keys(key)
			for _, l := range Render(s.M, size[0], size[1]) {
				if textWidth(l) > size[0] {
					t.Fatalf("%v: line %q wider than the pane", size, l)
				}
				for _, r := range l {
					if unicode.IsControl(r) || r == '\u202e' {
						t.Fatalf("%v: control or bidi rune %U in %q", size, r, l)
					}
				}
			}
		}
		s.keys("<Esc><Esc>")
	}
}

func TestPickerRankingWithStatusBadges(t *testing.T) {
	f := newFixture(t)
	f.ask(time.Hour, "agent:asker", operator.Envelope{Type: "confirm", Title: "Q?", Dedupe: "q"})
	f.deliver(30*time.Minute, "agent:talker", "t1", "hi", "")
	f.recips = []Recipient{
		{Addr: "task:act", Name: "Active job", Badge: "active", Label: "task:act"},
		{Addr: "task:wait", Name: "Waiting job", Badge: "waiting", Label: "task:wait"},
		{Addr: "task:done", Name: "Done job", Badge: "finished", Finished: true, At: fixtureNow.Add(-3 * time.Hour), Label: "task:done"},
	}
	f.listen("task:act")
	s := f.session()
	s.keys("M")
	var order []string
	for _, c := range s.M.Candidates() {
		order = append(order, c.Addr)
	}
	want := "task:act,task:wait,task:done,agent:talker,agent:asker,"
	if strings.Join(order, ",") != want {
		t.Fatalf("order = %v", order)
	}
	s.keys("A")
	screen := render(s, 80, 24)
	mustContain(t, screen, "running", "not listening, nobody reads it", "Active job", "finished 3h", "Waiting job")
	if strings.Index(screen, "Active job") > strings.Index(screen, "Waiting job") {
		t.Fatal("the listening entry must come first")
	}
	// Selecting a task starts a thread: the first message carries the thread id.
	s.keys("1hello there<Enter>")
	msgs, _ := f.st.PendingMessages("task:act", 10)
	if len(msgs) != 1 {
		t.Fatal("no message sent")
	}
	env, ok := operator.DecodeMsg(msgs[0].Text)
	if !ok || env.Thread != "task:act" || env.Task != "act" || env.Text != "hello there" {
		t.Fatalf("first message = %+v", env)
	}
	if s.M.Mode != ModeThread {
		t.Fatalf("the new thread should open, mode %v", s.M.Mode)
	}
	mustContain(t, render(s, 80, 24), "hello there", "Active job")
}

func TestNewThreadViaPickerKeystrokes(t *testing.T) {
	f := newFixture(t)
	f.recips = []Recipient{{Addr: "task:act", Name: "Active job", Badge: "active", Label: "task:act"}}
	f.listen("task:act")
	s := f.session()
	n := 0
	for _, script := range []string{"M", "<Enter>", "hi", "<Enter>"} {
		ks, _ := ParseScript(script)
		n += len(ks)
		s.keys(script)
	}
	if n != 5 {
		t.Fatalf("keystrokes = %d, want 5 (M Enter h i Enter)", n)
	}
	if msgs, _ := f.st.PendingMessages("task:act", 10); len(msgs) != 1 {
		t.Fatal("new thread not started")
	}
}

func TestPickerContinuesExistingThreadForSamePeer(t *testing.T) {
	f := newFixture(t)
	f.deliver(time.Minute, "agent:two", "x1", msgText(t, operator.MsgEnvelope{Thread: "their-thread", Text: "hello"}), "")
	f.listen("agent:two")
	s := f.session()
	s.keys("Mt")
	s.keys("agent:two<Enter>yo<Enter>")
	msgs, _ := f.st.PendingMessages("agent:two", 10)
	env, _ := operator.DecodeMsg(msgs[0].Text)
	if len(msgs) != 1 || env.Thread != "their-thread" {
		t.Fatalf("should continue their thread: %+v", env)
	}
}

func TestEmptyThreadsView(t *testing.T) {
	f := newFixture(t)
	s := f.session()
	s.keys("T")
	mustContain(t, render(s, 80, 24), "Threads: 0", "No conversations yet", "M starts one")
	s.keys("<Enter>jkm")
	if s.M.Mode != ModeThreads || !strings.Contains(s.M.Message, "no thread selected") {
		t.Fatalf("empty list keys: %v %q", s.M.Mode, s.M.Message)
	}
	s.keys("<Esc>")
	if s.M.Mode != ModeList {
		t.Fatal("Esc leaves the empty view")
	}
}

func TestThreadsGoldens(t *testing.T) {
	t.Run("detail_long_wrapped", func(t *testing.T) {
		f := newFixture(t)
		long := strings.Repeat("The rollout touches the billing pipeline and the nightly reconciliation job, so every consumer must be drained first. ", 8)
		f.ask(time.Hour, "agent:with-a-rather-long-sender-name", operator.Envelope{Type: "text", Title: "Should we really migrate the whole billing pipeline to the new queue before the freeze, and if so which window?", Detail: long[:900], Dedupe: "long", Task: "task-long"})
		s := f.session()
		s.keys("<Enter>")
		checkGolden(t, "wrap_detail_long", s)
	})
	t.Run("detail_scrolled", func(t *testing.T) {
		f := newFixture(t)
		var b strings.Builder
		for i := 1; i <= 34; i++ {
			b.WriteString("Step " + string(rune('A'+i%26)) + string(rune('a'+i%26)) + ": drain queue consumers\n")
		}
		f.ask(time.Hour, "agent:a", operator.Envelope{Type: "text", Title: "Runbook review", Detail: strings.TrimRight(b.String(), "\n")[:1000], Dedupe: "rb"})
		s := f.session()
		s.keys("<Enter>")
		checkGolden(t, "wrap_detail_lines", s)
		s.keys("<PgDn>")
		checkGolden(t, "wrap_detail_scrolled", s)
	})
	t.Run("threads_list", func(t *testing.T) {
		f := newFixture(t)
		f.conversations()
		s := f.session()
		s.keys("T")
		checkGolden(t, "threads_list", s)
	})
	t.Run("main_list_with_threads", func(t *testing.T) {
		f := newFixture(t)
		f.mixed()
		f.conversations()
		checkGolden(t, "list_with_threads", f.session())
	})
	t.Run("conversation", func(t *testing.T) {
		f := newFixture(t)
		f.conversations()
		s := f.session()
		s.keys("Tjj<Enter>")
		checkGolden(t, "conversation", s)
	})
	t.Run("conversation_scrolled", func(t *testing.T) {
		f := newFixture(t)
		f.deliver(time.Hour, "agent:long", "l1", longMessage(), "")
		s := f.session()
		s.keys("T<Enter>g<PgDn>")
		checkGolden(t, "conversation_scrolled", s)
	})
	t.Run("reply_compose", func(t *testing.T) {
		f := newFixture(t)
		f.conversations()
		s := f.session()
		s.keys("Tjj<Enter>m")
		s.keys("Release branch, please. Keep the changelog entry in the same commit so the notes ship together.")
		checkGolden(t, "thread_reply_compose", s)
	})
	t.Run("picker_badges", func(t *testing.T) {
		f := newFixture(t)
		f.conversations()
		f.recips = []Recipient{
			{Addr: "task:act", Name: "Operator inbox threads", Badge: "active", Label: "task:act"},
			{Addr: "task:wait", Name: "Review the compose flow", Badge: "waiting", Label: "task:wait"},
			{Addr: "task:blk", Name: "Release checklist", Badge: "blocked", Label: "task:blk"},
			{Addr: "task:done", Name: "Pane identity", Badge: "finished", Finished: true, At: fixtureNow.Add(-3 * time.Hour), Label: "task:done"},
		}
		s := f.session()
		s.keys("MA")
		checkGolden(t, "picker_badges", s)
	})
	t.Run("picker_hc_names", func(t *testing.T) {
		f := newFixture(t)
		f.recips = []Recipient{
			{Addr: "workflow:v1:" + strings.Repeat("a", 64), Name: "adoption", NameSource: "hc_name", Tag: TagListening, CLI: "Claude Code", Where: "hc t3m (dev / akagent)", At: fixtureNow.Add(-20 * time.Second), Session: "8c33ee08"},
			{Addr: "workflow:v1:" + strings.Repeat("b", 64), Name: "Release checklist", NameSource: "task", Tag: TagListening, CLI: "Codex", At: fixtureNow.Add(-2 * time.Minute), Session: "01a1bcda"},
		}
		s := f.session()
		s.keys("M")
		checkGolden(t, "picker_hc_names", s)
	})
	t.Run("empty_threads", func(t *testing.T) {
		f := newFixture(t)
		s := f.session()
		s.keys("T")
		checkGolden(t, "threads_empty", s)
	})
}
