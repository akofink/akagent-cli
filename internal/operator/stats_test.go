package operator

import (
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

func (f *fixture) answer(t *testing.T, id string) {
	t.Helper()
	f.now = f.now.Add(10 * time.Second)
	if _, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y"}); err != nil {
		t.Fatal(err)
	}
}

func yesNo(title string) Envelope {
	return Envelope{Type: "confirm", Title: title, Options: []Option{{Key: "y", Label: "yes"}, {Key: "n", Label: "no"}}}
}

func TestStatsCountsEveryOutcome(t *testing.T) {
	f := newFixture(t)
	ans := f.ask(t, "task:a", yesNo("one"))
	f.answer(t, ans.ID)
	dis := f.ask(t, "task:a", yesNo("two"))
	if _, err := f.svc.Dismiss(dis.ID, ""); err != nil {
		t.Fatal(err)
	}
	wd := f.ask(t, "task:b", yesNo("three"))
	if _, err := f.svc.Withdraw(WithdrawInput{From: "task:b", AskID: wd.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.List(); err != nil { // closes the withdrawal
		t.Fatal(err)
	}
	exp := yesNo("four")
	exp.Blocking = true
	exp.Default = "n"
	exp.Expires = f.now.Add(2 * time.Minute).UTC().Format(time.RFC3339)
	f.ask(t, "task:c", exp)
	f.ask(t, "task:c", yesNo("five")) // stays open
	f.now = f.now.Add(5 * time.Minute)
	if _, err := f.svc.List(); err != nil { // reaps the expired ask
		t.Fatal(err)
	}
	st, err := f.svc.Stats(0)
	if err != nil {
		t.Fatal(err)
	}
	if st.Sent != 5 || st.Answered != 1 || st.Dismissed != 1 || st.Withdrawn != 1 || st.Expired != 1 || st.ExpiredDefault != 1 || st.Open != 1 {
		t.Fatalf("stats = %+v", st)
	}
	if st.MedianSeconds == nil || *st.MedianSeconds != 10 || *st.P90Seconds != 10 {
		t.Fatalf("answer time = %v %v", st.MedianSeconds, st.P90Seconds)
	}
	if st.Window != "all retained" || st.Note == "" || st.Truncated {
		t.Fatalf("window = %+v", st)
	}
	if len(st.Senders) != 3 || st.Senders[0].From != "task:a" && st.Senders[0].From != "task:c" || st.Senders[0].Asks != 2 {
		t.Fatalf("senders = %+v", st.Senders)
	}
}

func TestStatsEmptyAndSinceAndOrdering(t *testing.T) {
	f := newFixture(t)
	st, err := f.svc.Stats(0)
	if err != nil || st.Sent != 0 || st.MedianSeconds != nil || st.Oldest != "" || len(st.Senders) != 0 {
		t.Fatalf("empty = %+v, %v", st, err)
	}
	old := f.ask(t, "task:old", yesNo("old"))
	f.now = f.now.Add(48 * time.Hour)
	f.answer(t, old.ID)
	f.ask(t, "task:new", yesNo("new"))
	st, _ = f.svc.Stats(24 * time.Hour)
	if st.Sent != 1 || st.Open != 1 || st.Answered != 0 || st.Window != "last 24h0m0s" {
		t.Fatalf("since = %+v", st)
	}
	st, _ = f.svc.Stats(0)
	if st.Sent != 2 || st.Answered != 1 || *st.MedianSeconds != 48*3600+10 {
		t.Fatalf("all = %+v", st)
	}
}

func TestStatsPercentilesAndSenderCap(t *testing.T) {
	if got := percentile([]int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, 90); got != 9 {
		t.Fatalf("p90 = %d", got)
	}
	if got := percentile([]int64{7}, 50); got != 7 {
		t.Fatalf("p50 = %d", got)
	}
	f := newFixture(t)
	for i := 0; i < 8; i++ {
		f.ask(t, "task:s"+string(rune('a'+i)), yesNo("q"))
	}
	st, _ := f.svc.Stats(0)
	if len(st.Senders) != MaxStatsSenders || st.Sent != 8 {
		t.Fatalf("senders = %d sent = %d", len(st.Senders), st.Sent)
	}
}

func TestStatsDisabledDoesNotTouchStore(t *testing.T) {
	f := newFixture(t)
	f.svc.Switch = func() SwitchState { return SwitchState{Reason: "off"} }
	if _, err := f.svc.Stats(0); err == nil {
		t.Fatal("stats must refuse while disabled")
	}
	if got := f.svc.RecentAskers(); len(got) != 0 {
		t.Fatalf("askers = %v", got)
	}
}

func TestRecentAskersWindow(t *testing.T) {
	f := newFixture(t)
	for _, c := range []struct {
		id, from string
		age      time.Duration
	}{{"m-1", "task:fresh", time.Hour}, {"m-2", "task:fresh", 5 * time.Minute}, {"m-3", "task:old", 25 * time.Hour}, {"m-4", "agent:x", time.Minute}} {
		if _, _, err := f.svc.Store.CreateMessage(store.Message{ID: c.id, To: f.svc.Address, From: c.from, Text: "hi", CreatedAt: f.now.Add(-c.age)}); err != nil {
			t.Fatal(err)
		}
	}
	got := f.svc.RecentAskers()
	if len(got) != 1 || !got["task:fresh"].Equal(f.now.Add(-5*time.Minute)) {
		t.Fatalf("askers = %v", got)
	}
}

func TestRecipientsTagsAskedTaskAddress(t *testing.T) {
	f := newFixture(t)
	f.ask(t, "task:ghost", yesNo("hello"))
	rs, _ := f.svc.Recipients(&ListenerFinder{Home: t.TempDir(), Now: func() time.Time { return f.now }})
	var found bool
	for _, r := range rs {
		if r.Addr == "task:ghost" {
			found = true
			if r.Tag != TagAsked || r.Asked.IsZero() {
				t.Fatalf("recipient = %+v", r)
			}
		}
	}
	if !found {
		t.Fatalf("asker missing from %+v", rs)
	}
}
