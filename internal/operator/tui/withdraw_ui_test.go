package tui

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/akofink/akagent-cli/internal/operator"
)

func (f *fixture) listenAs(addr, name, cli, where, wake string, held bool, ago time.Duration) {
	f.live = append(f.live, Recipient{Addr: addr, Name: name, NameSource: "task", CLI: cli, Where: where, Wake: wake, WakeHeld: held, At: fixtureNow.Add(-ago), Session: "sess-" + name})
}

// pickerFixture has two listening agents (one with a held wake), a no-listener
// task, and an asker nobody is registered for.
func pickerFixture(t *testing.T) *fixture {
	f := newFixture(t)
	f.ask(40*time.Minute, "agent:alpha", operator.Envelope{Type: "confirm", Title: "Merge PR 123?", Blocking: true, Dedupe: "m"})
	f.recips = []Recipient{
		{Addr: "workflow:v1:1111111111111111111111111111111111111111111111111111111111111111", Name: "Release notes writer", Tag: TagListening, CLI: "Claude Code", Where: "hc t31 (dev / inbox)", At: fixtureNow.Add(-20 * time.Second), Session: "8c33ee08", AlsoRegistered: []string{"workflow:v1:" + strings.Repeat("3", 64)}},
		{Addr: "workflow:v1:2222222222222222222222222222222222222222222222222222222222222222", Name: "Codex 01a1bcda", Tag: TagListening, CLI: "Codex", At: fixtureNow.Add(-3 * time.Minute), Wake: "unarmed", WakeHeld: true, Session: "01a1bcda"},
		{Addr: "task:build-ci", Name: "Build pipeline worker", Tag: TagNoListener, Badge: "active", Label: "task:build-ci", Why: "task address convention; no registered receiver"},
		{Addr: "task:recent-job", Name: "Release checklist", Tag: TagNoListener, Badge: "finished", Finished: true, At: fixtureNow.Add(-5 * time.Minute), Why: "task address convention; no registered receiver"},
		{Addr: "task:old-job", Name: "A finished job with a rather long title that cannot fit", Tag: TagNoListener, Badge: "finished", Finished: true, At: fixtureNow.Add(-3 * time.Hour), Label: "task:old-job", Why: "task address convention; no registered receiver"},
	}
	f.live = []Recipient{f.recips[0], f.recips[1]}
	return f
}

func TestPickerTagsAndRankingGolden(t *testing.T) {
	f := pickerFixture(t)
	s := f.session()
	s.keys("M")
	var tags []string
	for _, c := range s.M.Candidates() {
		tags = append(tags, c.Tag)
	}
	if got := strings.Join(tags, ","); got != "listening,listening,no listener,no listener,no listener,no listener," {
		// agent:alpha (the asker) has no receiver and is tagged no listener too.
		t.Fatalf("tags = %s", got)
	}
	checkGolden(t, "picker_listening_tags", s)
	if plain := render(s, 80, 24); strings.Contains(plain, f.recips[0].Addr) || strings.Contains(plain, "hc t31") {
		t.Fatalf("addresses and hosts belong behind the details key:\n%s", plain)
	}
	s.keys("i")
	screen := render(s, 80, 24)
	mustContain(t, screen, "running", "Release notes writer", "Claude Code", "hc t31 (dev / inbox)", "also registered", f.recips[0].AlsoRegistered[0], "+2 finished tasks, +2 no-listener hidden")
	if strings.Contains(screen, "Build pipeline worker") || strings.Contains(screen, "Release checklist") {
		t.Fatalf("default picker listed an inactive address:\n%s", screen)
	}
	s.keys("A")
	checkGolden(t, "picker_show_all", s)
	s.keys("/INBOX")
	checkGolden(t, "picker_filter", s)
	rows, _ := s.M.pickerRows()
	if len(rows) != 2 || rows[0].Addr != f.recips[0].Addr {
		t.Fatalf("filter rows = %+v", rows)
	}
	s.keys("<Esc>")
	// Selecting the held-wake agent shows the note on screen.
	s.keys("j")
	mustContain(t, render(s, 80, 24), "busy, may see it after its turn", "listening: Codex")
	// A no-listener row says so in its details.
	s.keys("jjj")
	mustContain(t, render(s, 80, 24), "no listener: task address convention", "a message will sit unread")
	checkGolden(t, "picker_no_listener_selected", s)
}

func TestPickerHidesFinishedAndPages(t *testing.T) {
	f := newFixture(t)
	for i := range 45 {
		f.listenAs(fmt.Sprintf("agent:%02d", i), fmt.Sprintf("Worker %02d", i), "Codex", "", "ready", false, time.Duration(i)*time.Second)
	}
	for i, minutes := range []int{1, 2, 3, 4, 31} {
		f.recips = append(f.recips, Recipient{Addr: fmt.Sprintf("task:%d", i), Name: fmt.Sprintf("Task %d", i), Badge: "finished", Finished: true, At: fixtureNow.Add(-time.Duration(minutes) * time.Minute)})
	}
	s := f.session()
	s.keys("M")
	rows, hidden := s.M.pickerRows()
	if len(rows) != 46 || hidden.finished != 5 {
		t.Fatalf("default count = %d, hidden = %+v", len(rows), hidden)
	}
	s.keys("<PgDn>")
	cur := s.M.pickCur
	if cur <= 9 {
		t.Fatalf("page down only moved to %d", cur)
	}
	mustContain(t, render(s, 80, 24), " more)")
	s.keys("<PgUp>")
	if s.M.pickCur != 0 {
		t.Fatalf("page up moved to %d", s.M.pickCur)
	}
	s.keys("<PgDn>1")
	if s.M.msgTo != "agent:01" {
		t.Fatalf("first visible row went to %q", s.M.msgTo)
	}
}

func TestNoListenerSendNeedsExplicitConfirm(t *testing.T) {
	f := pickerFixture(t)
	s := f.session()
	s.keys("MAjj<Enter>") // task:build-ci
	s.keys("is anyone there?<Enter>")
	if s.M.Mode != ModeConfirm {
		t.Fatalf("mode = %v", s.M.Mode)
	}
	if msgs, _ := f.st.PendingMessages("task:build-ci", 10); len(msgs) != 0 {
		t.Fatal("nothing may be sent before the confirm")
	}
	screen := render(s, 80, 24)
	mustContain(t, screen, "Nobody is reading this. Send it anyway?", "Enter send anyway", "is anyone there?")
	checkGolden(t, "no_listener_confirm", s)
	// Any other key returns to the draft, still unsent.
	s.keys("x")
	if s.M.Mode != ModeInput || s.M.input != "is anyone there?" || !strings.Contains(s.M.Message, "not sent") {
		t.Fatalf("after cancel: mode %v input %q msg %q", s.M.Mode, s.M.input, s.M.Message)
	}
	if msgs, _ := f.st.PendingMessages("task:build-ci", 10); len(msgs) != 0 {
		t.Fatal("cancelled confirm sent a message")
	}
	s.keys("<Enter><Enter>")
	msgs, _ := f.st.PendingMessages("task:build-ci", 10)
	if len(msgs) != 1 {
		t.Fatalf("confirmed send = %+v", msgs)
	}
	mustContain(t, render(s, 80, 24), "nobody is listening, it will not be read")
}

func TestListeningSendNeedsNoConfirmAndNotesHeldWake(t *testing.T) {
	f := pickerFixture(t)
	s := f.session()
	s.keys("M2")
	mustContain(t, render(s, 80, 24), "To: Codex", "may not see your message until its next turn")
	s.keys("hello<Enter>")
	if s.M.Mode == ModeConfirm {
		t.Fatal("a listening agent needs no confirm")
	}
	if msgs, _ := f.st.PendingMessages("workflow:v1:2222222222222222222222222222222222222222222222222222222222222222", 10); len(msgs) != 1 {
		t.Fatal("not delivered")
	}
	mustContain(t, render(s, 80, 24), "sent to Codex 01a1bcda: queued; agent may not see this until its next turn")
	// A receiver without a wake state omits the note.
	s.keys("M1")
	if screen := render(s, 80, 24); strings.Contains(screen, "may not see") {
		t.Fatalf("the note must be omitted when the wake is unknown or armed:\n%s", screen)
	}
}

func TestReplyingToLineAndKeystrokeCounts(t *testing.T) {
	f := pickerFixture(t)
	asker := "workflow:v1:3333333333333333333333333333333333333333333333333333333333333333"
	f.ask(30*time.Minute, asker, operator.Envelope{Type: "text", Title: "What should the release be called?", Dedupe: "name"})
	f.listenAs(asker, "Release owner", "Claude Code", "hc t7 (dev / ops)", "ready", false, time.Minute)
	s := f.session()
	// Select the asker's row: the list is flat and ranked, find it.
	rows, _ := s.M.resolve()
	for i, r := range rows {
		if r.Item.From == asker {
			s.M.commit(rows, i)
		}
	}
	count := 0
	press := func(script string) {
		ks, _ := ParseScript(script)
		count += len(ks)
		s.keys(script)
	}
	press("m")
	screen := render(s, 80, 24)
	mustContain(t, screen, "To: Release owner", "About: What should the release be called?", "This does not answer it")
	checkGolden(t, "replying_to", s)
	textKeys := count
	_ = textKeys
	press("Enter") // an empty message must not send
	s.keys("<Esc>")
	count = 0
	// m, Enter: reply with the typed text. Keystrokes other than the text: 2.
	press("m")
	s.keys("yes")
	press("<Enter>")
	if count != 2 {
		t.Fatalf("reply keystrokes = %d, want 2 (m, Enter) plus the text", count)
	}
	// New message to the first listening agent via the picker: M, 1, Enter.
	count = 0
	press("M")
	press("1")
	s.keys("hi")
	press("<Enter>")
	if count != 3 {
		t.Fatalf("picker keystrokes = %d, want 3 (M, 1, Enter) plus the text", count)
	}
}

func TestDeliveryStateShownAndUpdatesOnRefresh(t *testing.T) {
	f := pickerFixture(t)
	to := f.recips[0].Addr
	s := f.session()
	s.keys("M1hello<Enter>")
	mustContain(t, render(s, 80, 24), "sent to Release notes writer: queued")
	checkGolden(t, "delivery_queued", s)
	// The receiver reads it: the adapter writes a consumed marker.
	msgs, _ := f.st.PendingMessages(to, 10)
	if len(msgs) != 1 {
		t.Fatalf("msgs = %+v", msgs)
	}
	idSum := sha256.Sum256([]byte(msgs[0].ID))
	toSum := sha256.Sum256([]byte(to))
	dir := filepath.Join(f.finder.Home, "v1", "i", "d", "consumed", hex.EncodeToString(toSum[:]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	at := fixtureNow.Add(20 * time.Second)
	marker := filepath.Join(dir, hex.EncodeToString(idSum[:])+".json")
	if err := os.WriteFile(marker, []byte(`{"schema":1,"consumed_at":`+itoa(at.UnixMilli())+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.at = fixtureNow.Add(30 * time.Second)
	s.Refresh()
	mustContain(t, render(s, 80, 24), "sent to Release notes writer: consumed (the receiver read it 10s ago)")
	checkGolden(t, "delivery_consumed", s)
	// The agent acknowledges it: handled.
	if _, _, err := f.st.AcknowledgeMessage(to, msgs[0].ID, to, f.at); err != nil {
		t.Fatal(err)
	}
	f.at = fixtureNow.Add(60 * time.Second)
	s.Refresh()
	mustContain(t, render(s, 80, 24), "sent to Release notes writer: handled (acknowledged 30s ago)")
	// The line fades after ten minutes.
	s.keys("<Esc><Esc>")
	f.at = fixtureNow.Add(11 * time.Minute)
	s.Refresh()
	if strings.Contains(render(s, 80, 24), "sent to Release notes writer") {
		t.Fatal("the delivery line should fade")
	}
}

func itoa(n int64) string {
	b := []byte{}
	if n == 0 {
		return "0"
	}
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestWithdrawnCountHistoryAndAskDisappears(t *testing.T) {
	f := newFixture(t)
	a := f.ask(40*time.Minute, "agent:alpha", operator.Envelope{Type: "confirm", Title: "Merge PR 123?", Blocking: true, Dedupe: "m"})
	f.ask(10*time.Minute, "agent:beta", operator.Envelope{Type: "confirm", Title: "Enable verbose logs?", Dedupe: "l"})
	s := f.session()
	mustContain(t, render(s, 80, 24), "Merge PR 123?", "open 2")
	if _, err := f.svc.Withdraw(operator.WithdrawInput{From: "agent:alpha", AskID: a, Reason: "the PR was closed"}); err != nil {
		t.Fatal(err)
	}
	// The operator still sees the old frame; acting in the window reports it.
	s.Refresh()
	screen := render(s, 80, 24)
	if strings.Contains(screen, "Merge PR 123?") {
		t.Fatalf("a withdrawn ask must leave the queue at the next refresh:\n%s", screen)
	}
	mustContain(t, screen, "open 1", "the selected ask was withdrawn by its sender")
	mustNotContain(t, screen, "withdrawn 1", " wd ", "thr ")
	checkGolden(t, "withdrawn_count", s)
	// The inbox has no row for it; the history stays in the threads view.
	rows, _ := s.M.resolve()
	for _, r := range rows {
		if r.Thread != nil {
			t.Fatalf("a withdrawal must not add an inbox row: %+v", r)
		}
	}
	s.keys("T")
	mustContain(t, render(s, 80, 24), "1 wd")
	s.keys("<Enter>")
	mustContain(t, render(s, 80, 24), "withdrawn by agent:alpha: the PR was closed", "[new]")
	checkGolden(t, "withdrawn_history", s)
}

func mustNotContain(t *testing.T, screen string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if strings.Contains(screen, w) {
			t.Fatalf("screen must not contain %q:\n%s", w, screen)
		}
	}
}

// withdrawFixture has the ask under test first and one other ask after it.
func withdrawFixture(t *testing.T, env operator.Envelope) (*fixture, string) {
	f := newFixture(t)
	a := f.ask(40*time.Minute, "agent:alpha", env)
	f.ask(10*time.Minute, "agent:beta", operator.Envelope{Type: "confirm", Title: "Enable verbose logs?", Dedupe: "l", Options: opts("y=yes", "n=no")})
	return f, a
}

func (f *fixture) withdraw(id string) {
	f.t.Helper()
	res, err := f.svc.Withdraw(operator.WithdrawInput{From: "agent:alpha", AskID: id})
	if err != nil || res.Status != "withdrawn" {
		f.t.Fatalf("withdraw: %+v %v", res, err)
	}
}

func nothingSent(t *testing.T, f *fixture) {
	t.Helper()
	for _, to := range []string{"agent:alpha", "agent:beta"} {
		if msgs, _ := f.st.PendingMessages(to, 10); len(msgs) != 0 {
			t.Fatalf("nothing may reach %s: %+v", to, msgs)
		}
	}
}

const withdrawnBanner = "WITHDRAWN by its sender"

func TestWithdrawnWhileOpenStaysOnScreen(t *testing.T) {
	f, a := withdrawFixture(t, operator.Envelope{Type: "confirm", Title: "Merge PR 123?", Blocking: true, Dedupe: "m", Options: opts("y=yes", "n=no")})
	s := f.session()
	s.keys("<Enter>")
	f.withdraw(a)
	s.Refresh()
	s.Refresh()
	screen := render(s, 80, 24)
	mustContain(t, screen, withdrawnBanner, "Merge PR 123?", "open 1", "blocking 0")
	mustNotContain(t, screen, "Enable verbose logs?")
	for _, key := range []string{"1", "n", "x", "d", "<Enter>"} {
		s.keys(key)
		if s.M.Mode != ModeDetail {
			t.Fatalf("%s left the detail view: %v", key, s.M.Mode)
		}
		mustContain(t, render(s, 80, 24), "Merge PR 123?", "withdrawn")
	}
	nothingSent(t, f)
	s.keys("<Esc>")
	screen = render(s, 80, 24)
	mustContain(t, screen, "Enable verbose logs?")
	mustNotContain(t, screen, "Merge PR 123?", withdrawnBanner)
}

func TestWithdrawnWhileTypingKeepsTheText(t *testing.T) {
	for _, tc := range []struct{ name, open, kind string }{
		{"answer", "i", "text"},
		{"note", "n", "note"},
		{"note from detail", "<Enter>n", "note"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, a := withdrawFixture(t, operator.Envelope{Type: "text", Title: "Release name?", Dedupe: "r"})
			s := f.session()
			s.keys(tc.open)
			s.keys("half typed")
			f.withdraw(a)
			s.Refresh()
			mustContain(t, render(s, 80, 24), withdrawnBanner, "half typed")
			s.keys(" more<Enter>")
			if s.M.Mode != ModeInput || s.M.inputKind != tc.kind || s.M.input != "half typed more" {
				t.Fatalf("typed text lost: mode %v input %q", s.M.Mode, s.M.input)
			}
			nothingSent(t, f)
			s.keys("<Esc><Esc>")
			mustNotContain(t, render(s, 80, 24), "Release name?", withdrawnBanner)
		})
	}
}

func TestWithdrawnWhileReplyingSaysSoAndKeepsTheDraft(t *testing.T) {
	f, a := withdrawFixture(t, operator.Envelope{Type: "text", Title: "Release name?", Dedupe: "r"})
	s := f.session()
	s.keys("m")
	s.keys("about that")
	f.withdraw(a)
	s.Refresh()
	mustContain(t, render(s, 80, 24), withdrawnBanner, "about that")
}

func TestWithdrawnCancelsAPendingDismissConfirm(t *testing.T) {
	f, a := withdrawFixture(t, operator.Envelope{Type: "confirm", Title: "Merge PR 123?", Blocking: true, Dedupe: "m"})
	s := f.session()
	s.keys("x")
	f.withdraw(a)
	s.Refresh()
	if s.M.Mode != ModeList {
		t.Fatalf("mode = %v", s.M.Mode)
	}
	mustContain(t, render(s, 80, 24), "withdrawn by its sender")
	s.keys("<Enter>")
	nothingSent(t, f)
}

func TestAnsweredThenWithdrawnShowsNothing(t *testing.T) {
	f, a := withdrawFixture(t, operator.Envelope{Type: "confirm", Title: "Merge PR 123?", Dedupe: "m", Options: opts("y=yes", "n=no")})
	s := f.session()
	s.keys("1")
	res, err := f.svc.Withdraw(operator.WithdrawInput{From: "agent:alpha", AskID: a})
	if err != nil || res.Status != "already_closed" {
		t.Fatalf("withdraw: %+v %v", res, err)
	}
	s.Refresh()
	mustNotContain(t, render(s, 80, 24), "Merge PR 123?", "withdrawn", "thr ")
}

func TestReadOnlyViewHidesAWithdrawnAsk(t *testing.T) {
	f, a := withdrawFixture(t, operator.Envelope{Type: "confirm", Title: "Merge PR 123?", Dedupe: "m"})
	f.withdraw(a)
	f.svc.ReadOnly = true
	s := f.session()
	screen := render(s, 80, 24)
	mustContain(t, screen, "Enable verbose logs?", "open 1")
	mustNotContain(t, screen, "Merge PR 123?", "thr ")
}

func TestAnswerRacingAWithdrawReportsAlreadyClosed(t *testing.T) {
	f := newFixture(t)
	a := f.ask(40*time.Minute, "agent:alpha", operator.Envelope{Type: "confirm", Title: "Merge PR 123?", Dedupe: "m", Options: opts("y=yes", "n=no")})
	s := f.session() // the operator's frame still shows the ask
	if _, err := f.svc.Withdraw(operator.WithdrawInput{From: "agent:alpha", AskID: a}); err != nil {
		t.Fatal(err)
	}
	s.keys("1") // the operator answers from the stale frame
	mustContain(t, render(s, 80, 24), "withdrawn by sender")
	if msgs, _ := f.st.PendingMessages("agent:alpha", 10); len(msgs) != 0 {
		t.Fatalf("nothing may reach the agent: %+v", msgs)
	}
	if strings.Contains(render(s, 80, 24), "Merge PR 123?") {
		t.Fatal("the ask must be gone after the refresh")
	}
}

type fakeWatch struct {
	changed bool
	err     error
}

func (w *fakeWatch) Changed() bool   { return w.changed }
func (w *fakeWatch) Runnable() error { return w.err }

func TestUpdateNoticeAndRestartKey(t *testing.T) {
	f := newFixture(t)
	f.mixed()
	s := f.session()
	w := &fakeWatch{}
	s.Watch = w
	s.M.Build = "0123456789abcdef"
	s.Refresh()
	if strings.Contains(render(s, 80, 24), "updated") {
		t.Fatal("no notice before the binary changes")
	}
	s.keys("R")
	mustContain(t, render(s, 80, 24), "no update found")
	if s.M.Quit || s.M.Restart {
		t.Fatal("R without an update must not restart")
	}
	w.changed = true
	s.Refresh()
	screen := render(s, 80, 24)
	mustContain(t, screen, "UPDATED: R restarts", "updated: press R to restart", "build 01234567")
	fresh := f.session()
	fresh.Watch = &fakeWatch{changed: true}
	fresh.M.Build = "0123456789abcdef"
	fresh.Refresh()
	checkGolden(t, "update_notice", fresh)
	// A binary that cannot be started: stay, and say to quit and rerun.
	w.err = os.ErrNotExist
	s.keys("R")
	if s.M.Quit {
		t.Fatal("must not quit when the new binary is not runnable")
	}
	mustContain(t, render(s, 80, 24), "quit and rerun akagent operator")
	w.err = nil
	s.keys("R")
	if !s.M.Quit || !s.M.Restart {
		t.Fatalf("R with a runnable update must ask for a restart: quit=%v restart=%v", s.M.Quit, s.M.Restart)
	}
	// No watcher (scripted runs): deterministic refusal.
	s2 := f.session()
	s2.keys("R")
	mustContain(t, render(s2, 80, 24), "no update found")
	s2.M.Updated = true
	s2.keys("R")
	mustContain(t, render(s2, 80, 24), "restart is not available here")
}

func TestBinaryWatchDetectsReplaceByRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "akagent")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	w := WatchPath(path)
	if w.Changed() {
		t.Fatal("unchanged file reported as changed")
	}
	if err := w.Runnable(); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(dir, "akagent.new")
	if err := os.WriteFile(next, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	if !w.Changed() {
		t.Fatal("a rename over the binary must be detected")
	}
	// Removal is not a change: there is nothing to restart into.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if w.Changed() || w.Runnable() == nil {
		t.Fatal("a missing binary is neither a change nor runnable")
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if w.Runnable() == nil {
		t.Fatal("a non-executable file is not runnable")
	}
	var nilWatch *BinaryWatch
	if nilWatch.Changed() || nilWatch.Runnable() == nil {
		t.Fatal("a nil watch is inert")
	}
	if WatchPath(filepath.Join(dir, "missing")).Changed() {
		t.Fatal("a watch that never saw the file never reports a change")
	}
}

func TestLongNamesTruncateWithEllipsisAndNeverWrap(t *testing.T) {
	f := newFixture(t)
	long := strings.Repeat("Very long agent title ", 8)
	f.ask(time.Hour, "agent:alpha", operator.Envelope{Type: "confirm", Title: "Q?", Dedupe: "q"})
	f.recips = []Recipient{{Addr: "workflow:v1:" + strings.Repeat("a", 64), Name: long, Tag: TagListening, CLI: "Claude Code", Where: "hc t31 (" + strings.Repeat("dev / inbox ", 10) + ")", At: fixtureNow.Add(-time.Minute)},
		{Addr: "task:x", Name: long, Tag: TagNoListener, Badge: "active"}}
	f.live = f.recips[:1]
	f.deliver(time.Minute, "agent:talker", "t1", "hi", "")
	s := f.session()
	for _, script := range []string{"", "MA"} {
		s.keys(script)
		for _, size := range [][2]int{{80, 24}, {120, 40}, {40, 12}} {
			s.M.SetSize(size[0], size[1])
			lines := Render(s.M, size[0], size[1])
			if len(lines) != size[1] {
				t.Fatalf("%v: %d lines", size, len(lines))
			}
			for _, l := range lines {
				if textWidth(l) > size[0] || strings.ContainsAny(l, "\r\n") {
					t.Fatalf("%v: line too wide or wrapped: %q", size, l)
				}
				if !utf8.ValidString(l) {
					t.Fatalf("invalid utf8: %q", l)
				}
			}
		}
	}
	screen := render(s, 80, 24)
	if !strings.Contains(screen, Ellipsis) || strings.Contains(screen, "~") {
		t.Fatalf("truncation must use the ellipsis:\n%s", screen)
	}
	// Each candidate is exactly one row.
	rows := 0
	for _, l := range strings.Split(screen, "\n") {
		if len(l) > 3 && (l[:2] == "> " || l[:2] == "  ") && l[2] >= '1' && l[2] <= '9' && l[3] == ' ' {
			rows++
		}
	}
	if rows != 4 {
		t.Fatalf("expected four single-line candidate rows, got %d:\n%s", rows, screen)
	}
}

func TestKillSwitchDropsListenersDeliveryAndConfirm(t *testing.T) {
	f := pickerFixture(t)
	s := f.session()
	s.keys("MAjj<Enter>hello<Enter>")
	if s.M.Mode != ModeConfirm {
		t.Fatalf("mode = %v", s.M.Mode)
	}
	f.sw = operator.SwitchState{Reason: "environment AKAGENT_OPERATOR=off"}
	s.keys("<Enter>")
	screen := render(s, 80, 24)
	mustContain(t, screen, "DISABLED")
	if strings.Contains(screen, "hello") || len(s.M.live) != 0 || len(s.M.sentLog) != 0 {
		t.Fatal("the kill switch must drop everything held")
	}
	if msgs, _ := f.st.PendingMessages("task:build-ci", 10); len(msgs) != 0 {
		t.Fatal("a message was sent while disabled")
	}
}

// The sender withdraws and the operator acts before the next refresh.
func TestWithdrawnBeforeRefreshKeepsTheTypedAnswer(t *testing.T) {
	for _, open := range []string{"i", "<Enter>i"} {
		t.Run(open, func(t *testing.T) {
			f, a := withdrawFixture(t, operator.Envelope{Type: "text", Title: "Release name?", Dedupe: "r"})
			s := f.session()
			s.keys(open)
			s.keys("a long answer")
			f.withdraw(a)
			s.keys("<Enter>")
			if s.M.Mode != ModeInput || s.M.input != "a long answer" {
				t.Fatalf("typed text lost: mode %v input %q", s.M.Mode, s.M.input)
			}
			mustContain(t, render(s, 80, 24), withdrawnBanner, "a long answer")
			nothingSent(t, f)
			s.keys("<Esc>")
		})
	}
}

func TestWithdrawnBeforeRefreshStaysOpenInDetail(t *testing.T) {
	for _, key := range []string{"1", "x"} {
		t.Run(key, func(t *testing.T) {
			f, a := withdrawFixture(t, operator.Envelope{Type: "confirm", Title: "Merge PR 123?", Dedupe: "m", Options: opts("y=yes", "n=no")})
			s := f.session()
			s.keys("<Enter>")
			f.withdraw(a)
			s.keys(key)
			screen := render(s, 80, 24)
			mustContain(t, screen, withdrawnBanner, "Merge PR 123?")
			mustNotContain(t, screen, "Enable verbose logs?")
			nothingSent(t, f)
		})
	}
}

func TestWithdrawnWhileThePickerIsOpenOverTheDetail(t *testing.T) {
	f, a := withdrawFixture(t, operator.Envelope{Type: "confirm", Title: "Merge PR 123?", Dedupe: "m"})
	s := f.session()
	s.keys("<Enter>M")
	f.withdraw(a)
	s.Refresh()
	s.keys("<Esc>")
	mustContain(t, render(s, 80, 24), withdrawnBanner, "Merge PR 123?")
}
