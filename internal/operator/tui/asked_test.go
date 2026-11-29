package tui

import (
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
)

func TestTaskAddressThatAskedRecentlyIsReachable(t *testing.T) {
	f := newFixture(t)
	f.ask(5*time.Minute, "task:fresh", operator.Envelope{Type: "confirm", Title: "Merge?", Dedupe: "a"})
	f.ask(25*time.Hour, "task:stale", operator.Envelope{Type: "confirm", Title: "Old?", Dedupe: "b"})
	f.ask(5*time.Minute, "agent:other", operator.Envelope{Type: "confirm", Title: "Other?", Dedupe: "c"})
	s := f.session()
	m := s.M
	if !m.reachable("task:fresh") {
		t.Fatal("a task address that asked 5m ago must be reachable")
	}
	if m.reachable("task:stale") {
		t.Fatal("a task address silent for 25h must not be reachable")
	}
	if m.reachable("agent:other") {
		t.Fatal("only task addresses carry the inbox convention")
	}
	if got := m.tagged(Recipient{Addr: "task:fresh"}); got.Tag != TagAsked || got.Asked.IsZero() {
		t.Fatalf("fresh tag = %+v", got)
	}
	if got := m.tagged(Recipient{Addr: "task:stale"}); got.Tag != TagNoListener {
		t.Fatalf("stale tag = %q", got.Tag)
	}
	// A live receiver still wins.
	f.listen("task:fresh")
	s = f.session()
	if got := s.M.tagged(Recipient{Addr: "task:fresh"}); got.Tag != TagListening {
		t.Fatalf("listening tag = %q", got.Tag)
	}
}

func TestDiscoveredAskedWindowBoundary(t *testing.T) {
	f := newFixture(t)
	f.recips = []Recipient{
		{Addr: "task:in-window", Name: "In window", Tag: TagAsked, Asked: fixtureNow.Add(-23 * time.Hour)},
		{Addr: "task:out-window", Name: "Out of window", Tag: TagNoListener, Asked: fixtureNow.Add(-25 * time.Hour)},
	}
	s := f.session()
	s.M.AddRecipients(f.recips)
	if !s.M.reachable("task:in-window") || s.M.reachable("task:out-window") {
		t.Fatalf("window rule: in=%v out=%v", s.M.reachable("task:in-window"), s.M.reachable("task:out-window"))
	}
}

func TestMessageToAskedTaskNeedsNoConfirmAndPickerShowsAge(t *testing.T) {
	f := newFixture(t)
	f.ask(5*time.Minute, "task:fresh", operator.Envelope{Type: "confirm", Title: "Merge?", Dedupe: "a"})
	s := f.session()
	s.keys("M")
	mustContain(t, render(s, 100, 24), "[asked]", "asked 5m ago")
	s.M.beginMessage("task:fresh", "")
	s.keys("go ahead<Enter>")
	if s.M.Mode == ModeConfirm {
		t.Fatal("a recently asked task address needs no confirm")
	}
	if msgs, _ := f.st.PendingMessages("task:fresh", 10); len(msgs) != 1 {
		t.Fatalf("not delivered: %+v", msgs)
	}
}

func TestMessageToSilentTaskStillConfirms(t *testing.T) {
	f := newFixture(t)
	f.ask(25*time.Hour, "task:stale", operator.Envelope{Type: "confirm", Title: "Old?", Dedupe: "b"})
	s := f.session()
	s.M.beginMessage("task:stale", "")
	s.keys("hello<Enter>")
	if s.M.Mode != ModeConfirm {
		t.Fatalf("mode = %v", s.M.Mode)
	}
}
