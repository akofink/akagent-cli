package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
)

func order(s *Session) []string {
	var ids []string
	for _, r := range s.M.rows() {
		if !r.Header {
			ids = append(ids, r.Key)
		}
	}
	return ids
}

func TestRankingBlockingUrgencyAge(t *testing.T) {
	f := newFixture(t)
	ids := f.mixed()
	s := f.session()
	got := order(s)
	want := []string{ids["merge"], ids["db"], ids["key"], ids["logs"], ids["region"], ids["suites"], ids["name"], ids["rotate"], "fyi:agent:zeta"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v\nwant %v", got, want)
	}
	open, blocking, fyi, _ := s.M.Counts()
	if open != 10 || blocking != 3 || fyi != 2 {
		t.Fatalf("counts = %d %d %d", open, blocking, fyi)
	}
}

func TestSingleKeyAnswersConfirmAndPoll(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "poll", Title: "Pick", Options: opts("a=one", "b=two", "c=three"), Dedupe: "p"})
	s := f.session()
	s.keys("2")
	m, err := f.answerOf("agent:a", id)
	if err != nil || !strings.Contains(m.Text, `"choice":"b"`) || m.ReplyTo != id {
		t.Fatalf("reply = %+v, %v", m, err)
	}
	if !f.acked(id) {
		t.Fatal("ask not acked")
	}
}

func TestOptionKeyInDetailAnswers(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Title: "Go?", Dedupe: "c"})
	s := f.session()
	s.keys("<Enter>n")
	m, err := f.answerOf("agent:a", id)
	if err != nil || !strings.Contains(m.Text, `"choice":"n"`) {
		t.Fatalf("reply = %+v, %v", m, err)
	}
}

func TestBlockingApprovalNeedsEnter(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Kind: "approval", Blocking: true, Title: "Merge?", Recommended: []string{"n"}, Dedupe: "m"})
	s := f.session()
	s.keys("1")
	if _, err := f.answerOf("agent:a", id); err == nil {
		t.Fatal("a digit alone must not answer a blocking approval")
	}
	if s.M.Mode != ModeDetail || !strings.Contains(render(s, 80, 24), "(*) 1") {
		t.Fatalf("expected the pick shown in detail:\n%s", render(s, 80, 24))
	}
	s.keys("<Enter>")
	m, err := f.answerOf("agent:a", id)
	if err != nil || !strings.Contains(m.Text, `"choice":"y"`) {
		t.Fatalf("reply = %+v, %v", m, err)
	}
}

func TestEnterWithoutPickDoesNothingOnApproval(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Kind: "approval", Blocking: true, Title: "Merge?", Recommended: []string{"y"}, Dedupe: "m"})
	s := f.session()
	s.keys("<Enter><Enter>")
	if _, err := f.answerOf("agent:a", id); err == nil {
		t.Fatal("Enter must not accept the recommendation")
	}
}

func TestMultiTogglesMinMax(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "multi", Title: "Suites", Options: opts("u=unit", "i=integ", "e=e2e"), Min: 2, Max: 2, Dedupe: "m"})
	s := f.session()
	s.keys("1<Enter>")
	if _, err := f.answerOf("agent:a", id); err == nil || !strings.Contains(s.M.Message, "choose 2 to 2") {
		t.Fatalf("min not enforced: %q", s.M.Message)
	}
	s.keys("2")
	s.keys("3")
	if !strings.Contains(s.M.Message, "at most 2") {
		t.Fatalf("max not enforced: %q", s.M.Message)
	}
	s.keys("2") // untoggle
	s.keys("3")
	s.keys("<Enter>")
	m, err := f.answerOf("agent:a", id)
	if err != nil || !strings.Contains(m.Text, `"choices":["u","e"]`) {
		t.Fatalf("reply = %+v, %v", m, err)
	}
}

func TestTextPromptSendCancelNote(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "text", Title: "Name?", Dedupe: "t"})
	s := f.session()
	s.keys("ihello<Esc>")
	if _, err := f.answerOf("agent:a", id); err == nil || s.M.Mode != ModeList {
		t.Fatal("Esc must cancel the prompt")
	}
	s.keys("nbecause<Enter>")
	s.keys("i")
	mustContain(t, render(s, 80, 24), "hello") // the draft survived Esc
	s.keys("<C-u>hi<BS>ey there<Enter>")
	m, err := f.answerOf("agent:a", id)
	if err != nil || !strings.Contains(m.Text, `"text":"hey there"`) || !strings.Contains(m.Text, `"note":"because"`) {
		t.Fatalf("reply = %+v, %v", m, err)
	}
}

func TestListKeyAAnswersNothing(t *testing.T) {
	f := newFixture(t)
	ids := f.mixed()
	s := f.session()
	s.keys("a")
	if s.M.Mode != ModeList {
		t.Fatalf("mode = %v", s.M.Mode)
	}
	s.keys("<Enter><Esc>ay")
	for name, id := range ids {
		if f.acked(id) {
			t.Fatalf("%s was answered", name)
		}
	}
}

func TestGroupCycle(t *testing.T) {
	f := newFixture(t)
	f.mixed()
	s := f.session()
	s.keys("g")
	if s.M.Group != GroupSender {
		t.Fatal("group")
	}
	screen := render(s, 80, 24)
	mustContain(t, screen, "-- agent:alpha  (2 open, 2 blocking)", "-- agent:gamma  (2 open, 0 blocking)")
	s.keys("g")
	mustContain(t, render(s, 80, 24), "-- task-pr-123  (2 open, 2 blocking)", "-- (no task)")
	s.keys("g")
	if s.M.Group != GroupFlat || strings.Contains(render(s, 80, 24), "-- ") {
		t.Fatal("flat")
	}
}

func TestCursorSkipsHeaders(t *testing.T) {
	f := newFixture(t)
	f.mixed()
	s := f.session()
	s.keys("gjj")
	r, _ := s.M.selected()
	if r.Header || r.Item.Title != "Which database migration path?" && r.Item.Title != "Need the path to the signing key file" {
		t.Fatalf("cursor on %+v", r)
	}
}

func TestSnoozeIsLocalAndExpires(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Title: "Later?", Dedupe: "l"})
	s := f.session()
	s.keys("d")
	open, _, _, snoozed := s.M.Counts()
	if open != 0 || snoozed != 1 {
		t.Fatalf("counts open=%d snoozed=%d", open, snoozed)
	}
	if f.acked(id) {
		t.Fatal("snooze must not ack")
	}
	if _, err := f.answerOf("agent:a", id); err == nil {
		t.Fatal("snooze must not answer")
	}
	f.at = fixtureNow.Add(61 * time.Minute)
	s.Refresh()
	if open, _, _, _ = s.M.Counts(); open != 1 {
		t.Fatal("snooze must lapse after an hour")
	}
}

func TestSnoozeRefusesBlocking(t *testing.T) {
	f := newFixture(t)
	f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Blocking: true, Title: "Now?", Dedupe: "b"})
	s := f.session()
	s.keys("d")
	if open, _, _, snoozed := s.M.Counts(); open != 1 || snoozed != 0 || !strings.Contains(s.M.Message, "refused") {
		t.Fatalf("blocking snoozed: %q", s.M.Message)
	}
}

func TestDismissSendsReplyAndBlockingNeedsConfirm(t *testing.T) {
	f := newFixture(t)
	soft := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Title: "Soft?", Dedupe: "s"})
	hard := f.ask(2*time.Hour, "agent:a", operator.Envelope{Type: "confirm", Blocking: true, Title: "Hard?", Dedupe: "h"})
	s := f.session()
	s.keys("x")
	if s.M.Mode != ModeConfirm || f.acked(hard) {
		t.Fatalf("blocking dismiss must ask to confirm first, mode %v", s.M.Mode)
	}
	mustContain(t, render(s, 80, 24), "dismiss BLOCKING ask?", "Enter confirm dismiss")
	s.keys("<Esc>")
	if f.acked(hard) || s.M.Mode != ModeList || !strings.Contains(s.M.Message, "cancelled") {
		t.Fatal("cancel must change nothing")
	}
	s.keys("xz")
	if f.acked(hard) {
		t.Fatal("any other key cancels the confirm")
	}
	s.keys("x<Enter>")
	if !f.acked(hard) {
		t.Fatal("blocking ask not dismissed after confirm")
	}
	s.keys("x")
	if !f.acked(soft) {
		t.Fatal("non-blocking dismiss takes one key")
	}
	for _, id := range []string{soft, hard} {
		m, err := f.st.ReadMessage("agent:a", "dis-"+id)
		if err != nil || m.ReplyTo != id || m.From != "operator:akwin" || m.Text != operator.AnswerTag+`{"ask":"`+id+`","dismissed":true}` {
			t.Fatalf("dismiss reply for %s = %+v %v", id, m, err)
		}
	}
}

func TestDismissFromDetailConfirmsBlocking(t *testing.T) {
	f := newFixture(t)
	hard := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Blocking: true, Title: "Hard?", Dedupe: "h"})
	s := f.session()
	s.keys("<Enter>x")
	if s.M.Mode != ModeConfirm || f.acked(hard) {
		t.Fatal("expected confirm from detail")
	}
	s.keys("<Enter>")
	if !f.acked(hard) || s.M.Mode != ModeList {
		t.Fatal("confirm should dismiss and return to the list")
	}
}

func TestMessageToSelectedAskSender(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Title: "Soft?", Dedupe: "s"})
	f.live = []Recipient{{Addr: "agent:a", Name: "Agent A", NameSource: "task", CLI: "Claude Code"}}
	s := f.session()
	s.keys("m")
	if s.M.Mode != ModeInput {
		t.Fatalf("mode = %v", s.M.Mode)
	}
	mustContain(t, render(s, 80, 24), "To: Agent A", "It is running", "About: Soft?", "does not answer it", "│ _", "Esc keep draft")
	s.keys("please wait<Enter>")
	msgs, err := f.st.PendingMessages("agent:a", 10)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("inbox = %+v %v", msgs, err)
	}
	m := msgs[0]
	if !strings.HasPrefix(m.ID, "op-") || m.From != "operator:akwin" || m.To != "agent:a" || m.Text != "please wait" || m.ReplyTo != id {
		t.Fatalf("message = %+v", m)
	}
	if f.acked(id) {
		t.Fatal("a note must not close the ask")
	}
	mustContain(t, render(s, 80, 24), "sent to Agent A: queued")
}

func TestComposePickerAndAddress(t *testing.T) {
	f := newFixture(t)
	f.ask(2*time.Hour, "agent:old", operator.Envelope{Type: "confirm", Title: "Old?", Dedupe: "o"})
	f.ask(time.Hour, "agent:new", operator.Envelope{Type: "confirm", Title: "New?", Dedupe: "n"})
	f.recips = []Recipient{{Addr: "task:build", Label: "active task build"}, {Addr: "agent:new", Label: "dup"}}
	f.live = []Recipient{{Addr: "agent:new", Name: "New agent", CLI: "Codex"}}
	s := f.session()
	s.keys("M")
	if s.M.Mode != ModePick {
		t.Fatal("M opens the picker")
	}
	cands := s.M.Candidates()
	var addrs []string
	for _, c := range cands {
		addrs = append(addrs, c.Addr)
	}
	if strings.Join(addrs, ",") != "agent:new,task:build,agent:old," {
		t.Fatalf("candidates = %v", addrs)
	}
	s.keys("A2")
	s.keys("hello<Enter>")
	if s.M.Mode != ModeConfirm {
		t.Fatal("a no-listener recipient needs an explicit confirm")
	}
	s.keys("<Enter>")
	msgs, _ := f.st.PendingMessages("task:build", 10)
	if env, ok := operator.DecodeMsg(msgs[0].Text); len(msgs) != 1 || msgs[0].ReplyTo != "" || !ok || env.Text != "hello" || env.Thread != "task:build" {
		t.Fatalf("picked send = %+v", msgs)
	}
	// Typed address: invalid first, then valid.
	s.keys("Mt")
	mustContain(t, render(s, 80, 24), "│ _", "letters, digits")
	s.keys("bad addr<Enter>")
	if s.M.inputKind != "address" || s.M.inputErr == "" {
		t.Fatal("invalid address must be refused with a hint")
	}
	mustContain(t, render(s, 80, 24), "not a valid address (see the format above)")
	s.M.input = ""
	s.keys("agent:typed<Enter>x<Enter><Enter>")
	if msgs, _ := f.st.PendingMessages("agent:typed", 10); len(msgs) != 1 {
		t.Fatal("typed address send failed")
	}
	// Recipients messaged this session appear in the picker.
	s.keys("<Esc>M")
	found := false
	for _, c := range s.M.Candidates() {
		found = found || c.Addr == "agent:typed"
	}
	if !found {
		t.Fatalf("session history missing: %+v", s.M.Candidates())
	}
	// Esc cancels from picker and from address entry (back to picker first).
	s.keys("<Esc>")
	if s.M.Mode != ModeList {
		t.Fatal("Esc leaves the picker")
	}
	s.keys("Mt<Esc>")
	if s.M.Mode != ModePick {
		t.Fatal("Esc in address entry returns to the picker")
	}
}

func TestComposeNewlinesLimitAndCancel(t *testing.T) {
	f := newFixture(t)
	f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Title: "Soft?", Dedupe: "s"})
	f.listen("agent:a")
	s := f.session()
	s.keys("mline one\\<Enter>line two<C-j>line three<Enter>")
	msgs, _ := f.st.PendingMessages("agent:a", 10)
	if len(msgs) != 1 || msgs[0].Text != "line one\nline two\nline three" {
		t.Fatalf("messages = %+v", msgs)
	}
	s.keys("m<Enter>")
	if s.M.Mode != ModeInput || !strings.Contains(s.M.inputErr, "type a message") {
		t.Fatal("empty message must not send")
	}
	s.keys("<Esc>")
	if s.M.Mode != ModeList || !strings.Contains(s.M.Message, "cancelled") {
		t.Fatal("Esc cancels")
	}
	s.keys("m")
	s.M.input = strings.Repeat("x", MaxMessageBytes)
	s.keys("y")
	if len(s.M.input) != MaxMessageBytes || !strings.Contains(s.M.inputErr, "limit") {
		t.Fatalf("limit not enforced: %d %q", len(s.M.input), s.M.inputErr)
	}
	s.keys("<Enter>")
	if msgs, _ := f.st.PendingMessages("agent:a", 10); len(msgs) != 2 {
		t.Fatal("a message at the exact limit is accepted")
	}
}

func TestComposeFailureKeepsDraft(t *testing.T) {
	f := newFixture(t)
	f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Title: "Soft?", Dedupe: "s"})
	f.listen("agent:a")
	s := f.session()
	f.sendErr = errBoom
	s.keys("mkeep me<Enter>")
	if s.M.Mode != ModeInput || s.M.input != "keep me" || !strings.Contains(s.M.inputErr, "not sent: boom") {
		t.Fatalf("draft lost: mode %v %q %q", s.M.Mode, s.M.input, s.M.inputErr)
	}
	f.sendErr = nil
	s.keys("<Enter>")
	if msgs, _ := f.st.PendingMessages("agent:a", 10); len(msgs) != 1 {
		t.Fatal("retry should send")
	}
}

func TestComposeKillSwitchMidCompose(t *testing.T) {
	f := newFixture(t)
	f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Title: "Soft?", Dedupe: "s"})
	f.listen("agent:a")
	s := f.session()
	s.keys("mhello")
	f.sw = operator.SwitchState{Reason: "marker file /x/operator.disabled exists"}
	s.keys("<Enter>")
	if msgs, _ := f.st.PendingMessages("agent:a", 10); len(msgs) != 0 {
		t.Fatal("message sent while disabled")
	}
	screen := render(s, 80, 24)
	mustContain(t, screen, "disabled: marker file")
	if strings.Contains(screen, "hello") || s.M.draft != "" || s.M.input != "" {
		t.Fatal("draft must be dropped with the kill switch")
	}
}

func TestComposeRefusedInAgentEnvironment(t *testing.T) {
	f := newFixture(t)
	f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Blocking: true, Title: "Hard?", Dedupe: "h"})
	s := f.session()
	s.M.ReadOnly = "AKAGENT_TASK_ID"
	for _, script := range []string{"m", "M", "x"} {
		s.keys(script)
		if s.M.Mode != ModeList || !strings.Contains(s.M.Message, "refused") {
			t.Fatalf("%q not refused: mode %v %q", script, s.M.Mode, s.M.Message)
		}
	}
}

func TestAckFYIPerSender(t *testing.T) {
	f := newFixture(t)
	a := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "ack", Title: "one", Dedupe: "1"})
	b := f.ask(30*time.Minute, "agent:b", operator.Envelope{Type: "ack", Title: "two", Dedupe: "2"})
	s := f.session()
	s.keys("A")
	if !f.acked(a) || f.acked(b) {
		t.Fatal("A must ack only the selected sender")
	}
}

func TestSecretAskRefused(t *testing.T) {
	f := newFixture(t)
	f.raw(time.Hour, "agent:a", "ask-agent-a-sec", `akagent.ask/v1 {"type":"provide","kind":"blocked","title":"Paste the API token","urgency":"normal","blocking":true,"secret":true}`)
	s := f.session()
	s.keys("i")
	if s.M.Mode == ModeInput || !strings.Contains(s.M.Message, "Secrets must never travel") {
		t.Fatalf("secret prompt opened: mode %v msg %q", s.M.Mode, s.M.Message)
	}
	s.keys("<Enter>")
	mustContain(t, render(s, 80, 24), "REFUSED", "credential")
	if f.acked("ask-agent-a-sec") {
		t.Fatal("secret ask answered")
	}
}

func TestSecretChoiceRefused(t *testing.T) {
	f := newFixture(t)
	f.raw(time.Hour, "agent:a", "ask-agent-a-sc", `akagent.ask/v1 {"type":"confirm","kind":"decision","title":"Share it?","urgency":"normal","options":[{"key":"y","label":"yes"},{"key":"n","label":"no"}],"secret":true}`)
	s := f.session()
	s.keys("1")
	if f.acked("ask-agent-a-sc") || !strings.Contains(s.M.Message, "refused: secret") {
		t.Fatalf("msg %q", s.M.Message)
	}
}

func TestAgentEnvironmentRefusal(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Title: "Go?", Recommended: []string{"y"}, Dedupe: "g"})
	f.ask(time.Hour, "agent:b", operator.Envelope{Type: "ack", Title: "fyi", Dedupe: "f"})
	s := f.session()
	s.M.ReadOnly = "AKAGENT_TASK_ID"
	for _, script := range []string{"1", "a", "x", "A", "<Enter>1", "ix"} {
		s.keys(script)
		s.M.Mode = ModeList
		if f.acked(id) {
			t.Fatalf("script %q answered in an agent environment", script)
		}
	}
	if !strings.Contains(s.M.Message, "refused") {
		t.Fatalf("msg %q", s.M.Message)
	}
	mustContain(t, render(s, 80, 24), "read-only")
}

func TestStaleAskAnsweredElsewhere(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Title: "Go?", Dedupe: "g"})
	s := f.session()
	if _, err := f.svc.Answer(operator.AnswerInput{ID: id, Choice: "y"}); err != nil {
		t.Fatal(err)
	}
	s.keys("1")
	if !strings.Contains(s.M.Message, "already") && !strings.Contains(s.M.Message, "closed") {
		t.Fatalf("msg %q", s.M.Message)
	}
}

func TestExpiryBadgeAndExpiredReap(t *testing.T) {
	f := newFixture(t)
	f.mixed()
	s := f.session()
	mustContain(t, render(s, 100, 30), "[exp 7m]")
	f.at = fixtureNow.Add(8 * time.Minute)
	s.Refresh()
	if strings.Contains(render(s, 100, 30), "Rotate the staging logs") {
		t.Fatal("expired ask should be reaped by the service on refresh")
	}
}

func TestKillSwitchMidSession(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Title: "Go?", Dedupe: "g"})
	s := f.session()
	before := f.lists
	f.sw = operator.SwitchState{Reason: "marker file /x/operator.disabled exists"}
	s.Refresh()
	if s.M.Status != StatusDisabled || f.lists != before {
		t.Fatalf("status %v lists %d->%d: refresh must not touch the store while disabled", s.M.Status, before, f.lists)
	}
	mustContain(t, render(s, 80, 24), "disabled: marker file /x/operator.disabled exists")
	if strings.Contains(render(s, 80, 24), "Go?") {
		t.Fatal("disabled screen must not show store data")
	}
	s.keys("1<Enter>")
	if f.acked(id) {
		t.Fatal("answered while disabled")
	}
	f.sw = operator.SwitchState{Enabled: true, Reason: "enabled"}
	s.Refresh()
	if s.M.Status != StatusOnline || !strings.Contains(render(s, 80, 24), "Go?") {
		t.Fatal("must recover when switched back on")
	}
}

func TestSwitchFlippedBetweenRefreshAndAnswer(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Title: "Go?", Dedupe: "g"})
	s := f.session()
	f.sw = operator.SwitchState{Reason: "environment AKAGENT_OPERATOR=off"}
	s.keys("1")
	if f.acked(id) || s.M.Status != StatusDisabled {
		t.Fatal("an answer must not be sent once the switch is off")
	}
}

func TestOfflineKeepsStaleDataAndRecovers(t *testing.T) {
	f := newFixture(t)
	f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Title: "Go?", Dedupe: "g"})
	s := f.session()
	f.err = errBoom
	s.Refresh()
	screen := render(s, 80, 24)
	mustContain(t, screen, "offline: boom", "STALE", "Go?")
	f.err = nil
	s.Refresh()
	if s.M.Status != StatusOnline || strings.Contains(render(s, 80, 24), "offline") {
		t.Fatal("must recover")
	}
}

func TestEscapeSequencesNeutralized(t *testing.T) {
	f := newFixture(t)
	f.raw(time.Hour, "agent:a", "ask-agent-a-esc", "akagent.ask/v1 "+`{"type":"confirm","title":"\u001b]0;pwned\u0007\u001b[31mred\u202e","urgency":"normal","options":[{"key":"y","label":"y\u001b[2J"},{"key":"n","label":"no"}],"detail":"line\u001b[1;1H"}`)
	s := f.session()
	s.keys("<Enter>")
	for _, w := range [][2]int{{80, 24}, {120, 40}} {
		for _, mode := range []Mode{ModeDetail, ModeList} {
			s.M.Mode = mode
			screen := render(s, w[0], w[1])
			if strings.ContainsAny(screen, "\x1b\x07\u202e") {
				t.Fatalf("control character leaked:\n%q", screen)
			}
		}
	}
}

func TestRenderIsPureAndSized(t *testing.T) {
	f := newFixture(t)
	f.mixed()
	s := f.session()
	for _, size := range [][2]int{{80, 24}, {120, 40}, {40, 10}, {20, 6}} {
		a, b := render(s, size[0], size[1]), render(s, size[0], size[1])
		if a != b {
			t.Fatal("render is not deterministic")
		}
		lines := strings.Split(strings.TrimSuffix(a, "\n"), "\n")
		if len(lines) != size[1] {
			t.Fatalf("%v: %d lines", size, len(lines))
		}
		for _, l := range lines {
			if textWidth(l) > size[0] {
				t.Fatalf("%v: line too wide (%d): %q", size, textWidth(l), l)
			}
		}
	}
}

func TestKeystrokeBudgetForMixedQueue(t *testing.T) {
	f := newFixture(t)
	ids := f.mixed()
	s := f.session()
	// blocking approval: pick no, confirm; blocking poll: pick b; blocking
	// provide: type a path; each recommended ask on its own (the list order
	// is logs, region, suites, then text, then rotate); text; ack fyi.
	script := []string{"2<Enter>", "2", "i", "/etc/key.pem", "<Enter>", "1", "1", "1<Enter>", "i", "orion", "<Enter>", "1", "A"}
	count := 0
	for _, part := range script {
		if part == "/etc/key.pem" || part == "orion" {
			s.keys(part) // typed free text is not counted
			continue
		}
		ks, _ := ParseScript(part)
		count += len(ks)
		s.keys(part)
	}
	for name, id := range ids {
		if !f.acked(id) {
			t.Fatalf("%s (%s) still open; screen:\n%s", name, id, render(s, 80, 24))
		}
	}
	if count >= 25 {
		t.Fatalf("%d keystrokes", count)
	}
	t.Logf("mixed queue resolved in %d keystrokes excluding typed text", count)
}

func TestParseScriptAndDecodeInput(t *testing.T) {
	ks, err := ParseScript("j<Enter><Esc><lt>x<Up><C-c><space>")
	if err != nil || len(ks) != 8 || ks[1].Special != KeyEnter || ks[3].Rune != '<' || ks[7].Rune != ' ' {
		t.Fatalf("%v %v", ks, err)
	}
	if _, err := ParseScript("<Bogus>"); err == nil {
		t.Fatal("unknown token")
	}
	got := DecodeInput([]byte("a\x1b[Bb\x1b\r\x03\x7f\x1b[1;5C"))
	want := []Key{Char('a'), Named(KeyDown), Char('b'), Named(KeyAltEnter), Named(KeyCtrlC), Named(KeyBackspace), Named(KeyCtrlRight)}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%d: %v != %v", i, got[i], want[i])
		}
	}
}

func TestCapAndBannerFromService(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 21; i++ {
		for j := 0; j < 5; j++ {
			f.ask(time.Duration(i*5+j)*time.Minute, "agent:s"+string(rune('a'+i)), operator.Envelope{Type: "confirm", Title: "q", Dedupe: string(rune('a' + j))})
		}
	}
	s := f.session()
	mustContain(t, render(s, 120, 40), "showing oldest 100 of 105 pending asks")
	if open, _, _, _ := s.M.Counts(); open != 100 {
		t.Fatalf("open = %d: the store lists at most 100", open)
	}
}

func TestPickerHidesStaleUntilShowAllAndKeepsTypedAddressTagged(t *testing.T) {
	f := newFixture(t)
	live, stale := "workflow:v1:"+strings.Repeat("ea", 32), "workflow:v1:"+strings.Repeat("a0", 32)
	f.recips = []Recipient{
		{Addr: live, Name: "n", Tag: TagListening, CLI: "Claude Code", AlsoRegistered: []string{stale}},
		{Addr: stale, Name: "n", Tag: TagStale, Stale: true, StaleBy: live},
	}
	s := f.session()
	s.keys("M")
	rows, counts := s.M.pickerRows()
	hidden := counts.stale
	if len(rows) != 2 || hidden != 1 || rows[0].Addr != live {
		t.Fatalf("default rows = %+v hidden %d", rows, hidden)
	}
	if note := s.M.pickNote(); !strings.Contains(note, "+1 stale hidden") || !strings.Contains(note, "A show all") {
		t.Fatalf("note = %q", note)
	}
	s.keys("A")
	rows, counts = s.M.pickerRows()
	hidden = counts.stale
	if len(rows) != 3 || hidden != 0 || rows[1].Tag != TagStale {
		t.Fatalf("show-all rows = %+v hidden %d", rows, hidden)
	}
	// A hidden address typed with t is still recognised as stale, not unknown.
	s.keys("A")
	if got := s.M.tagged(Recipient{Addr: stale}); got.Tag != TagStale || got.StaleBy != live {
		t.Fatalf("typed stale = %+v", got)
	}
}

func TestOptionKeyAInDetailAnswers(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "poll", Title: "Pick", Options: opts("a=one", "b=two"), Dedupe: "p"})
	s := f.session()
	s.keys("<Enter>a")
	m, err := f.answerOf("agent:a", id)
	if err != nil || !strings.Contains(m.Text, `"choice":"a"`) {
		t.Fatalf("reply = %+v, %v", m, err)
	}
}

func TestNoteAloneAnswersFromTheTerminal(t *testing.T) {
	f := newFixture(t)
	approval := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "confirm", Kind: "approval", Blocking: true, Title: "Delete?", Options: opts("y=Yes", "n=No"), Expires: "2099-01-01T00:00:00Z", Dedupe: "a"})
	s := f.session()
	s.keys("<Enter>") // open the detail
	s.keys("yy")      // a second press takes the pick back
	s.keys("Nask me tomorrow<Enter>") // n picks "n=No" here
	if _, err := f.answerOf("agent:a", approval); err == nil || !strings.Contains(s.M.Message, "alone") {
		t.Fatalf("saving a note must not send: %q", s.M.Message)
	}
	s.keys("<Enter>")
	m, err := f.answerOf("agent:a", approval)
	if err != nil || !strings.Contains(m.Text, `"note":"ask me tomorrow","no_choice":true`) || strings.Contains(m.Text, `"choice"`) {
		t.Fatalf("reply = %+v, %v (%q)", m, err, s.M.Message)
	}
}

func TestNoteAloneOnAMultiFromTheList(t *testing.T) {
	f := newFixture(t)
	id := f.ask(time.Hour, "agent:a", operator.Envelope{Type: "multi", Title: "Suites", Options: opts("u=unit", "i=integ"), Dedupe: "m"})
	s := f.session()
	s.keys("nnone of these<Enter><Enter><Enter>") // the list Enter opens the detail
	m, err := f.answerOf("agent:a", id)
	if err != nil || !strings.Contains(m.Text, `"no_choice":true`) {
		t.Fatalf("reply = %+v, %v (%q)", m, err, s.M.Message)
	}
}
