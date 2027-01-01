package tui

import (
	"strings"
	"testing"

	"github.com/akofink/akagent-cli/internal/operator"
)

func notice(f *fixture, from, title, key string) string {
	return f.ask(0, from, operator.Envelope{Type: "ack", Title: title, Dedupe: key})
}

func (f *fixture) replyText(inbox, id string) string {
	m, err := f.st.ReadMessage(inbox, id)
	if err != nil {
		return ""
	}
	return m.Text
}

func TestNoteOnANoticeIsSentByEnterInTheDetail(t *testing.T) {
	f := newFixture(t)
	id := notice(f, "agent:a", "Disk filling", "d")
	s := f.session()
	s.keys("nclean it<Enter>")
	if f.acked(id) {
		t.Fatalf("saving a note sent it: %q", s.M.Message)
	}
	mustContain(t, render(s, 80, 24), "Disk filling", "ack")
	s.keys("<Enter>") // the list Enter opens the detail
	mustContain(t, render(s, 80, 24), "Enter sends your note", "note: clean it")
	s.keys("<Enter>")
	want := `"note":"clean it","no_choice":true}`
	if got := f.replyText("agent:a", "ans-"+id); !strings.HasSuffix(got, want) || !f.acked(id) {
		t.Fatalf("reply = %q (%q)", got, s.M.Message)
	}
}

func TestNoteGoesWithDismiss(t *testing.T) {
	for name, env := range map[string]operator.Envelope{
		"notice":   {Type: "ack", Title: "n"},
		"confirm":  {Type: "confirm", Title: "c"},
		"blocking": {Type: "text", Title: "t", Blocking: true},
	} {
		f := newFixture(t)
		id := f.ask(0, "agent:a", env)
		s := f.session()
		s.keys("nnot now<Enter>x")
		if env.Blocking {
			mustContain(t, render(s, 80, 24), "dismissal and your note")
			s.keys("<Enter>")
		}
		if got := f.replyText("agent:a", "dis-"+id); !strings.Contains(got, `"note":"not now","dismissed":true`) {
			t.Fatalf("%s: reply = %q (%q)", name, got, s.M.Message)
		}
	}
}

func TestNoteAloneAnswersATextAskFromTheDetail(t *testing.T) {
	f := newFixture(t)
	id := f.ask(0, "agent:a", operator.Envelope{Type: "text", Title: "Name?"})
	s := f.session()
	s.keys("nlater<Enter><Enter>")
	mustContain(t, render(s, 80, 24), "Enter sends your note")
	s.keys("<Enter>")
	if got := f.replyText("agent:a", "ans-"+id); !strings.Contains(got, `"note":"later","no_choice":true`) {
		t.Fatalf("reply = %q (%q)", got, s.M.Message)
	}
}

func TestBulkAcknowledgeLeavesANotedNoticeOpen(t *testing.T) {
	f := newFixture(t)
	first, second := notice(f, "agent:a", "one", "a"), notice(f, "agent:a", "two", "b")
	s := f.session()
	s.keys("n") // several notices: pick one by number
	mustContain(t, render(s, 80, 24), "press 1-2 to pick", "1 one", "2 two")
	s.keys("2keep this<Enter>")
	mustContain(t, render(s, 80, 24), "two", "note: keep this")
	s.keys("A") // from the noted notice itself
	if !f.acked(first) || f.acked(second) || !strings.Contains(s.M.Message, "1 with a note left open") {
		t.Fatalf("first %v, second %v, %q", f.acked(first), f.acked(second), s.M.Message)
	}
	s.keys("A")
	if f.acked(second) || !strings.Contains(s.M.Message, "left open") {
		t.Fatalf("A dropped the note: %q", s.M.Message)
	}
	// Clearing the note puts it back among the notices, and one key closes.
	s.keys("n<BS><BS><BS><BS><BS><BS><BS><BS><BS><Enter>x")
	if !f.acked(second) || f.replyText("agent:a", "dis-"+second) != "" || f.replyText("agent:a", "ans-"+second) != "" {
		t.Fatalf("cleared note: %q", s.M.Message)
	}
}

func TestNoteOnARevisedAskIsNotSent(t *testing.T) {
	f := newFixture(t)
	env := operator.Envelope{Type: "ack", Title: "Disk"}
	id := notice(f, "agent:a", "Disk", "d")
	s := f.session()
	revise := func(title string) {
		t.Helper()
		env.Title = title
		if _, err := f.svc.Ask(operator.AskInput{From: "agent:a", Revise: id, Envelope: env}); err != nil {
			t.Fatal(err)
		}
	}

	// Revised after the note was saved: the note is cleared and the view says so.
	s.keys("nfine<Enter><Enter>")
	revise("Disk full")
	s.keys("r")
	if !strings.Contains(s.M.Message, "your note was cleared") || s.M.notes[id] != "" {
		t.Fatalf("%q", s.M.Message)
	}
	mustContain(t, render(s, 80, 24), "agent:a notices", "Disk full")

	// Revised while the note was being typed: neither Enter nor x sends it.
	s.keys("<Esc>nfine")
	revise("Disk gone")
	s.Refresh()
	s.keys("<Enter><Enter>")
	for _, key := range []string{"<Enter>", "x"} {
		s.keys(key)
		if f.acked(id) || !strings.Contains(s.M.Message, "changed since the note was written") {
			t.Fatalf("%s: %q", key, s.M.Message)
		}
	}
}

func TestANoteOnANoticeClosedElsewhereIsReported(t *testing.T) {
	f := newFixture(t)
	id := notice(f, "agent:a", "Disk", "d")
	s := f.session()
	s.keys("nfine<Enter>")
	if _, err := f.svc.AckFYI(""); err != nil {
		t.Fatal(err)
	}
	s.Refresh()
	if !strings.Contains(s.M.Message, "the note was not sent") || s.M.notes[id] != "" {
		t.Fatalf("%q", s.M.Message)
	}
}
