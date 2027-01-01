package operator

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/akofink/akagent-cli/internal/store"
)

// replyOf decodes the answer or dismissal agent:one received.
func (f *fixture) replyOf(t *testing.T, id string) answerBody {
	t.Helper()
	m, err := f.svc.Store.ReadMessage("agent:one", id)
	if err != nil || !strings.HasPrefix(m.Text, AnswerTag) {
		t.Fatalf("reply %s = %+v, %v", id, m, err)
	}
	var b answerBody
	if err := json.Unmarshal([]byte(strings.TrimPrefix(m.Text, AnswerTag)), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCommentsAreStoredAndRenderedIntoTheNote(t *testing.T) {
	f := newFixture(t)
	id := f.ask(t, "agent:one", confirm("ship?")).ID
	comments := []Comment{{Quote: "  rollout\r\non Friday\r\rat noon \n", Text: " wait "}, {Quote: "> old", Text: "two\nlines"}}
	if _, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y", Note: "  typed  ", Comments: comments}); err != nil {
		t.Fatal(err)
	}
	got := f.replyOf(t, "ans-"+id)
	want := "typed\n\n> rollout\n> on Friday\n> \n> at noon\nComment: wait\n\n> > old\nComment: two\nlines"
	if got.Note != want || got.Choice != "y" || got.NoChoice {
		t.Fatalf("note = %q, want %q (%+v)", got.Note, want, got)
	}
	if len(got.Comments) != 2 || got.Comments[0] != (Comment{Quote: "rollout\r\non Friday\r\rat noon", Text: "wait"}) {
		t.Fatalf("comments = %#v", got.Comments)
	}

	// Without comments the note is stored exactly as given.
	id = f.ask(t, "agent:one", confirm("again?")).ID
	if _, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y", Note: "  spaced  "}); err != nil {
		t.Fatal(err)
	}
	if text, err := f.svc.Store.ReadMessage("agent:one", "ans-"+id); err != nil || text.Text != AnswerTag+`{"ask":"`+id+`","choice":"y","note":"  spaced  "}` {
		t.Fatalf("reply = %q, %v", text.Text, err)
	}
}

func TestNoteOrCommentsAloneAnswerEveryAskType(t *testing.T) {
	f := newFixture(t)
	comment := []Comment{{Quote: "q", Text: "c"}}
	ids := map[string]string{
		"text":    f.ask(t, "agent:one", Envelope{Type: "text", Title: "t"}).ID,
		"provide": f.ask(t, "agent:one", Envelope{Type: "provide", Title: "p"}).ID,
		"ack":     f.ask(t, "agent:one", Envelope{Type: "ack", Title: "a"}).ID,
		"confirm": f.ask(t, "agent:one", confirm("c")).ID,
	}
	if _, _, err := f.svc.Store.CreateMessage(store.Message{ID: "ask-raw", To: "operator:test", From: "agent:one", Text: AskTag + "{broken", CreatedAt: f.now}); err != nil {
		t.Fatal(err)
	}
	ids["malformed"] = "ask-raw"
	for name, id := range ids {
		in := AnswerInput{ID: id, Comments: comment}
		if name == "text" || name == "ack" {
			in = AnswerInput{ID: id, Note: "words"}
		}
		if _, err := f.svc.Answer(in); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := f.replyOf(t, "ans-"+id)
		if !got.NoChoice || got.Choice != "" || got.Text != "" || got.Note == "" {
			t.Fatalf("%s: %+v", name, got)
		}
		if outcome, err := f.svc.Outcome(id); err != nil || outcome != OutcomeClosed {
			t.Fatalf("%s: outcome = %q, %v", name, outcome, err)
		}
		// The ask is closed, so nothing is stored twice.
		if _, err := f.svc.Answer(in); err == nil {
			t.Fatalf("%s: answered twice", name)
		}
	}
}

func TestAckAnswerNeedsWordsAndTakesNoChoice(t *testing.T) {
	f := newFixture(t)
	id := f.ask(t, "agent:one", Envelope{Type: "ack", Title: "a"}).ID
	for name, in := range map[string]AnswerInput{
		"nothing": {ID: id},
		"blank":   {ID: id, Note: "  "},
		"choice":  {ID: id, Choice: "y"},
		"choices": {ID: id, Choices: []string{"y"}, Note: "n"},
		"text":    {ID: id, Text: "t", Comments: []Comment{{Quote: "q", Text: "c"}}},
	} {
		if _, err := f.svc.Answer(in); !hasCategory(err, "usage") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	stale := uint64(1)
	if _, err := f.svc.Answer(AnswerInput{ID: id, Note: "n", ExpectedRevision: &stale}); !hasCategory(err, "conflict") {
		t.Fatalf("stale ack answer = %v", err)
	}
	if _, err := f.svc.Store.ReadMessage("agent:one", "ans-"+id); err == nil {
		t.Fatal("a refused answer sent something")
	}
}

func TestDismissingAnAckRepliesOnlyWithWords(t *testing.T) {
	f := newFixture(t)
	notice := func() string { return f.ask(t, "agent:one", Envelope{Type: "ack", Title: "a"}).ID }

	quiet := notice()
	res, err := f.svc.DismissRevision(quiet, "  ", nil)
	if err != nil || res.Replied {
		t.Fatalf("quiet dismiss = %+v, %v", res, err)
	}
	if _, err := f.svc.Store.ReadMessage("agent:one", "dis-"+quiet); err == nil {
		t.Fatal("a notice dismissed with no words got a reply")
	}

	noted := notice()
	if res, err = f.svc.Dismiss(noted, "seen"); err != nil || !res.Replied || res.ReplyID != "dis-"+noted {
		t.Fatalf("noted dismiss = %+v, %v", res, err)
	}
	if got := f.replyOf(t, res.ReplyID); !got.Dismissed || got.Note != "seen" || got.Comments != nil {
		t.Fatalf("reply = %+v", got)
	}

	commented := notice()
	if res, err = f.svc.DismissRevision(commented, "", nil, Comment{Quote: "q", Text: "c"}); err != nil || !res.Replied {
		t.Fatalf("commented dismiss = %+v, %v", res, err)
	}
	if got := f.replyOf(t, res.ReplyID); !got.Dismissed || got.Note != "> q\nComment: c" || len(got.Comments) != 1 {
		t.Fatalf("reply = %+v", got)
	}
}

func TestCommentLimits(t *testing.T) {
	f := newFixture(t)
	id := f.ask(t, "agent:one", confirm("go?")).ID
	repeat := func(n int, c Comment) (out []Comment) {
		for range n {
			out = append(out, c)
		}
		return out
	}
	long := func(n int) string { return strings.Repeat("x", n) }
	for _, test := range []struct {
		name     string
		note     string
		comments []Comment
		want     string
	}{
		{"note", long(1025), nil, "--note is 1025 bytes; the limit is 1024"},
		{"count", "", repeat(21, Comment{"q", "c"}), "21 comments; the limit is 20"},
		{"quote", "", []Comment{{long(2049), "c"}}, "quote of comment 1 is 2049 bytes; the limit is 2048"},
		{"text", "", []Comment{{"q", long(1025)}}, "text of comment 1 is 1025 bytes; the limit is 1024"},
		{"total", "", append(repeat(2, Comment{long(2048), long(512)}), Comment{"q", "c"}), "5122 bytes together; the limit is 5120"},
		{"empty quote", "", []Comment{{" ", "c"}}, "needs both a quote and a text"},
		{"empty text", "", []Comment{{"q", "\n"}}, "needs both a quote and a text"},
		// Each short line gains a prefix, and > takes six bytes in JSON.
		{"encoded", "", repeat(2, Comment{strings.Repeat(">\n", 1024), long(400)}), "bytes encoded; the limit is 16384"},
	} {
		in := AnswerInput{ID: id, Choice: "y", Note: test.note, Comments: test.comments}
		if _, err := f.svc.Answer(in); !hasCategory(err, "usage") || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("%s: %v, want %q", test.name, err, test.want)
		}
		if _, err := f.svc.DismissRevision(id, test.note, nil, test.comments...); !hasCategory(err, "usage") || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("%s dismiss: %v, want %q", test.name, err, test.want)
		}
	}
	if outcome, err := f.svc.Outcome(id); err != nil || outcome != OutcomeOpen {
		t.Fatalf("a refused reply closed the ask: %q, %v", outcome, err)
	}
	// Exactly at every limit is accepted.
	full := append(repeat(2, Comment{long(2048), long(512)}), repeat(18, Comment{"q", "c"})...)
	full[0].Quote = long(2012)
	total := 0
	for _, c := range full {
		total += len(c.Quote) + len(c.Text)
	}
	if total != MaxCommentsBytes || len(full) != MaxComments {
		t.Fatalf("test setup: %d comments, %d bytes", len(full), total)
	}
	if _, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y", Note: long(1024), Comments: full}); err != nil {
		t.Fatal(err)
	}
}
