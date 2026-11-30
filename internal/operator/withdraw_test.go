package operator

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func errCategory(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Category
	}
	return ""
}

func (f *fixture) openIDs(t *testing.T) []string {
	t.Helper()
	res, err := f.svc.List()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, it := range res.Items {
		ids = append(ids, it.ID)
	}
	return ids
}

func TestWithdrawClosesAskAtNextRefreshAndRecordsHistory(t *testing.T) {
	f := newFixture(t)
	ask := f.ask(t, "agent:one", Envelope{Type: "confirm", Title: "Merge?", Blocking: true, Dedupe: "m"})
	res, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: ask.ID, Reason: "the blocker is gone"})
	if err != nil || res.Status != "withdrawn" || res.WithdrawID != "wd-"+ask.ID {
		t.Fatalf("withdraw = %+v %v", res, err)
	}
	// The withdraw message replies to the ask, from the asker, to the operator.
	wd, err := f.svc.Store.ReadMessage(f.svc.Address, "wd-"+ask.ID)
	if err != nil || wd.From != "agent:one" || wd.ReplyTo != ask.ID || !strings.HasPrefix(wd.Text, WithdrawTag) {
		t.Fatalf("wd = %+v %v", wd, err)
	}
	// Nothing was sent to the agent.
	if msgs, _ := f.svc.Store.PendingMessages("agent:one", 10); len(msgs) != 0 {
		t.Fatalf("the agent was sent %+v", msgs)
	}
	// Until a refresh that may write, a read-only view already hides it.
	ro := *f.svc
	ro.ReadOnly = true
	if r, _ := ro.List(); len(r.Items) != 0 || r.TotalPending != 0 {
		t.Fatalf("read-only list = %+v", r)
	}
	if f.acked(t, ask.ID) {
		t.Fatal("a read-only view must not close the ask")
	}
	// The next operator refresh closes it and records the history entry.
	if ids := f.openIDs(t); len(ids) != 0 {
		t.Fatalf("still open: %v", ids)
	}
	if !f.acked(t, ask.ID) || !f.acked(t, "wd-"+ask.ID) {
		t.Fatal("ask and withdraw message must both be acknowledged")
	}
	tl, err := f.svc.Threads()
	if err != nil || len(tl.Threads) != 1 || tl.Withdrawn != 1 || tl.Unread != 0 {
		t.Fatalf("threads = %+v %v", tl, err)
	}
	view, err := f.svc.Thread("agent:one", 0, true)
	if err != nil || len(view.Messages) != 1 {
		t.Fatalf("thread = %+v %v", view, err)
	}
	m := view.Messages[0]
	if m.Sys != SysWithdrawn || m.Text != "withdrawn by agent:one: the blocker is gone" {
		t.Fatalf("history = %+v", m)
	}
	// Viewing clears the count.
	if tl, _ := f.svc.Threads(); tl.Withdrawn != 0 {
		t.Fatalf("withdrawn still counted after viewing: %+v", tl)
	}
}

func TestIngestRefillsBatchAfterWithdrawal(t *testing.T) {
	f := newFixture(t)
	ask := f.ask(t, "agent:one", confirm("Withdraw this"))
	if _, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: ask.ID}); err != nil {
		t.Fatal(err)
	}
	// Fill the first batch with asks and the withdrawal, then place a
	// conversation message just beyond the batch boundary.
	for i := 0; i < MaxVisible-2; i++ {
		f.deliver(t, "agent:two", fmt.Sprintf("filler-%d", i), AskTag+"{}", "")
	}
	f.deliver(t, "agent:three", "next-message", "new conversation", "")
	res, err := f.svc.Ingest()
	if err != nil || res.Withdrawn != 1 || res.Indexed != 1 || !f.acked(t, "next-message") {
		t.Fatalf("ingest did not refill the batch after withdrawal: %+v, %v", res, err)
	}
}

func TestWithdrawIsIdempotentAndRetryWithOtherReasonKeepsFirst(t *testing.T) {
	f := newFixture(t)
	ask := f.ask(t, "agent:one", confirm("Q?"))
	for i := 0; i < 3; i++ {
		res, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: ask.ID, Reason: "first"})
		want := "withdrawn"
		if i > 0 {
			want = "already_withdrawn"
		}
		if err != nil || res.Status != want {
			t.Fatalf("try %d = %+v %v", i, res, err)
		}
	}
	if res, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: ask.ID, Reason: "different"}); err != nil || res.Status != "already_withdrawn" {
		t.Fatalf("other reason = %+v %v", res, err)
	}
	f.openIDs(t)
	// After the operator view closed it, a retry is still idempotent.
	if res, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: ask.ID}); err != nil || res.Status != "already_withdrawn" {
		t.Fatalf("after close = %+v %v", res, err)
	}
	view, _ := f.svc.Thread("agent:one", 0, false)
	if len(view.Messages) != 1 || !strings.HasSuffix(view.Messages[0].Text, ": first") {
		t.Fatalf("history must hold one entry, the first reason: %+v", view.Messages)
	}
}

func TestWithdrawFromDifferentSenderIsRefused(t *testing.T) {
	f := newFixture(t)
	ask := f.ask(t, "agent:one", confirm("Q?"))
	_, err := f.svc.Withdraw(WithdrawInput{From: "agent:two", AskID: ask.ID})
	if errCategory(err) != "refused" {
		t.Fatalf("err = %v", err)
	}
	if ids := f.openIDs(t); len(ids) != 1 {
		t.Fatalf("the ask must stay open: %v", ids)
	}
	if _, err := f.svc.Store.ReadMessage(f.svc.Address, "wd-"+ask.ID); err == nil {
		t.Fatal("no withdraw message may be written for a refused withdraw")
	}
}

func TestWithdrawForgedByOtherSenderIsIgnoredOnTheOperatorSide(t *testing.T) {
	f := newFixture(t)
	ask := f.ask(t, "agent:one", confirm("Q?"))
	// A forged message that bypasses the agent-side check.
	f.deliver(t, "agent:two", "wd-"+ask.ID, WithdrawTag+`{"ask":"`+ask.ID+`","reason":"x"}`, ask.ID)
	res, err := f.svc.List()
	if err != nil || len(res.Items) != 1 {
		t.Fatalf("list = %+v %v", res, err)
	}
	if len(res.Warnings) == 0 || !strings.Contains(strings.Join(res.Warnings, " "), "not the ask sender") {
		t.Fatalf("warnings = %v", res.Warnings)
	}
}

func TestWithdrawUnknownAndNonAskIDs(t *testing.T) {
	f := newFixture(t)
	if _, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: "ask-nope"}); errCategory(err) != "not_found" {
		t.Fatalf("unknown = %v", err)
	}
	f.deliver(t, "agent:one", "ask-plain", "just text", "")
	if _, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: "ask-plain"}); errCategory(err) != "not_found" {
		t.Fatalf("non-ask = %v", err)
	}
	if _, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: "bad id"}); errCategory(err) != "usage" {
		t.Fatalf("bad id = %v", err)
	}
	if _, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: "ask-x", Reason: strings.Repeat("r", MaxReasonBytes+1)}); errCategory(err) != "usage" {
		t.Fatalf("long reason = %v", err)
	}
}

func TestWithdrawAfterAnswerIsAlreadyClosed(t *testing.T) {
	f := newFixture(t)
	ask := f.ask(t, "agent:one", Envelope{Type: "confirm", Title: "Q?", Options: []Option{{Key: "y", Label: "yes"}, {Key: "n", Label: "no"}}})
	if _, err := f.svc.Answer(AnswerInput{ID: ask.ID, Choice: "y"}); err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: ask.ID})
	if err != nil || res.Status != "already_closed" {
		t.Fatalf("res = %+v %v", res, err)
	}
	if _, err := f.svc.Store.ReadMessage(f.svc.Address, "wd-"+ask.ID); err == nil {
		t.Fatal("nothing may be sent for an already closed ask")
	}
}

// The window between the agent's withdraw and the operator view's refresh: an
// answer or dismissal must report already_closed and send nothing to the agent.
func TestAnswerOrDismissInTheWithdrawWindowSendsNothing(t *testing.T) {
	for _, act := range []string{"answer", "dismiss"} {
		t.Run(act, func(t *testing.T) {
			f := newFixture(t)
			ask := f.ask(t, "agent:one", Envelope{Type: "confirm", Title: "Q?", Options: []Option{{Key: "y", Label: "yes"}, {Key: "n", Label: "no"}}, Blocking: true})
			if _, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: ask.ID, Reason: "moot"}); err != nil {
				t.Fatal(err)
			}
			var err error
			if act == "answer" {
				_, err = f.svc.Answer(AnswerInput{ID: ask.ID, Choice: "y"})
			} else {
				_, err = f.svc.Dismiss(ask.ID, "")
			}
			if errCategory(err) != "already_closed" || !strings.Contains(err.Error(), "withdrawn by sender") {
				t.Fatalf("err = %v", err)
			}
			if msgs, _ := f.svc.Store.PendingMessages("agent:one", 10); len(msgs) != 0 {
				t.Fatalf("the agent was sent %+v", msgs)
			}
			if !f.acked(t, ask.ID) {
				t.Fatal("the ask must be closed as withdrawn")
			}
			// A later attempt still says withdrawn by sender.
			_, err = f.svc.Dismiss(ask.ID, "")
			if errCategory(err) != "already_closed" || !strings.Contains(err.Error(), "withdrawn by sender") {
				t.Fatalf("second attempt = %v", err)
			}
			view, _ := f.svc.Thread("agent:one", 0, false)
			if len(view.Messages) != 1 || view.Messages[0].Text != "withdrawn by agent:one: moot" {
				t.Fatalf("history = %+v", view.Messages)
			}
		})
	}
}

func TestWithdrawKillSwitchRefusesWithDisabledError(t *testing.T) {
	f := newFixture(t)
	ask := f.ask(t, "agent:one", confirm("Q?"))
	f.svc.Switch = func() SwitchState { return SwitchState{Reason: "environment AKAGENT_OPERATOR=off"} }
	_, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: ask.ID})
	if errCategory(err) != "disabled" {
		t.Fatalf("err = %v", err)
	}
	f.svc.Switch = nil
	if _, err := f.svc.Store.ReadMessage(f.svc.Address, "wd-"+ask.ID); err == nil {
		t.Fatal("nothing may be written while disabled")
	}
}

func TestWithdrawnAskDoesNotCountAgainstTheOpenCap(t *testing.T) {
	f := newFixture(t)
	var ids []string
	for i := 0; i < MaxOpenPerSender; i++ {
		ids = append(ids, f.ask(t, "agent:one", Envelope{Type: "confirm", Title: "Q", Dedupe: string(rune('a' + i))}).ID)
	}
	if _, err := f.svc.Ask(AskInput{From: "agent:one", Envelope: Envelope{Type: "confirm", Title: "Q", Dedupe: "z"}}); errCategory(err) != "ask_cap_reached" {
		t.Fatalf("cap = %v", err)
	}
	if _, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: ids[0]}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Ask(AskInput{From: "agent:one", Envelope: Envelope{Type: "confirm", Title: "Q", Dedupe: "z"}}); err != nil {
		t.Fatalf("a withdrawn ask must free its slot: %v", err)
	}
}

func TestConcurrentWithdrawsAndRefreshesLoseNothing(t *testing.T) {
	f := newFixture(t)
	var ids []string
	for i := 0; i < 4; i++ {
		ids = append(ids, f.ask(t, "agent:s"+string(rune('a'+i)), Envelope{Type: "confirm", Title: "Q", Dedupe: "d"}).ID)
	}
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := f.svc.Withdraw(WithdrawInput{From: "agent:s" + string(rune('a'+i)), AskID: id, Reason: "r"}); err != nil {
				t.Errorf("withdraw: %v", err)
			}
		}()
		go func() { defer wg.Done(); _, _ = f.svc.List() }()
	}
	wg.Wait()
	if open := f.openIDs(t); len(open) != 0 {
		t.Fatalf("still open: %v", open)
	}
	st, err := f.svc.index().Load()
	if err != nil || st.Corrupt != 0 || len(st.Messages) != 4 {
		t.Fatalf("index = %d records, %d corrupt, %v", len(st.Messages), st.Corrupt, err)
	}
}

func TestWithdrawWithUnwritableIndexStillClosesTheAsk(t *testing.T) {
	f := newFixture(t)
	ask := f.ask(t, "agent:one", confirm("Q?"))
	if _, err := f.svc.Withdraw(WithdrawInput{From: "agent:one", AskID: ask.ID}); err != nil {
		t.Fatal(err)
	}
	// A directory in place of the index file makes it unreadable.
	if err := mkdirAll(f.svc.index().Path()); err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.List()
	if err != nil || len(res.Items) != 0 {
		t.Fatalf("list = %+v %v", res, err)
	}
	if !f.acked(t, ask.ID) {
		t.Fatal("the ask must close even when history cannot be written")
	}
}

func mkdirAll(path string) error { return osMkdirAll(path) }
