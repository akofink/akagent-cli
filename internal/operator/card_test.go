package operator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akofink/akagent-cli/internal/store"
)

func writeCardFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func cardAsk(t *testing.T, f *fixture, artifact string) string {
	t.Helper()
	res, err := f.svc.Ask(AskInput{From: "agent:one", Artifact: artifact, Envelope: confirm("Ship on Friday?")})
	if err != nil {
		t.Fatal(err)
	}
	return res.ID
}

func TestAnswerRefusedWhenCardOrFigureChanged(t *testing.T) {
	const body = "Ship on Friday\n\n![State](state.svg)\n![Later](<later.svg>)\n![Remote](https://example.invalid/x.svg)\n"
	cases := []struct {
		name  string
		edit  func(t *testing.T, dir string)
		is    func(error) bool
		valid bool
	}{
		{name: "unchanged", valid: true},
		{name: "unrelated sibling", valid: true, edit: func(t *testing.T, dir string) {
			writeCardFile(t, filepath.Join(dir, "other.svg"), "x")
		}},
		{name: "card rewritten", is: IsCardChanged, edit: func(t *testing.T, dir string) {
			writeCardFile(t, filepath.Join(dir, "card.md"), body+"AND delete the old bucket\n")
		}},
		{name: "figure rewritten", is: IsCardChanged, edit: func(t *testing.T, dir string) {
			writeCardFile(t, filepath.Join(dir, "state.svg"), "<svg>new</svg>")
		}},
		{name: "figure removed", is: IsCardChanged, edit: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "state.svg")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "figure appeared", is: IsCardChanged, edit: func(t *testing.T, dir string) {
			writeCardFile(t, filepath.Join(dir, "later.svg"), "<svg/>")
		}},
		{name: "card missing", is: IsCardUnreadable, edit: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "card.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "card is a directory", is: IsCardUnreadable, edit: func(t *testing.T, dir string) {
			path := filepath.Join(dir, "card.md")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			// A staged snapshot is read in place; cards kept as copies are
			// covered in card_copy_test.go.
			dir := filepath.Join(f.svc.Store.Root(), snapshotDirName, "s1")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			card := filepath.Join(dir, "card.md")
			writeCardFile(t, card, body)
			writeCardFile(t, filepath.Join(dir, "state.svg"), "<svg/>")
			id := cardAsk(t, f, card)
			if tc.edit != nil {
				tc.edit(t, dir)
			}
			zero := uint64(0)
			_, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y", ExpectedRevision: &zero})
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !tc.is(err) || !strings.Contains(err.(*Error).Recovery, "--revise "+id) {
				t.Fatalf("answer: %#v", err)
			}
			m, rerr := f.svc.Store.ReadMessage(f.svc.Address, id)
			if rerr != nil || m.AckedAt != nil {
				t.Fatalf("the ask must stay open: %+v %v", m, rerr)
			}
			if _, rerr := f.svc.Store.ReadMessage("agent:one", "ans-"+id); !store.IsKind(rerr, store.KindNotFound) {
				t.Fatalf("an answer was stored: %v", rerr)
			}
			if _, derr := f.svc.DismissRevision(id, "", &zero); derr != nil {
				t.Fatalf("the operator must still be able to close it: %v", derr)
			}
		})
	}
}

func TestRevisingRecordsTheCurrentCard(t *testing.T) {
	f := newFixture(t)
	card := filepath.Join(t.TempDir(), "card.md")
	writeCardFile(t, card, "Ship on Friday\n")
	id := cardAsk(t, f, card)
	writeCardFile(t, card, "Ship on Monday\n")
	revise := AskInput{From: "agent:one", Revise: id, Artifact: card, Envelope: confirm("Ship on Friday?")}
	res, err := f.svc.Ask(revise)
	if err != nil || res.Status != "revised" {
		t.Fatalf("revise with only the file changed: %+v %v", res, err)
	}
	m, err := f.svc.Store.ReadMessage(f.svc.Address, id)
	if err != nil || m.Revision != 1 || m.Changed != "card" {
		t.Fatalf("revised ask: %+v %v", m, err)
	}
	if res, err = f.svc.Ask(revise); err != nil || res.Status != "already_open" {
		t.Fatalf("an identical retry must not bump the revision: %+v %v", res, err)
	}
	one := uint64(1)
	if _, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y", ExpectedRevision: &one}); err != nil {
		t.Fatal(err)
	}
}

// An ask retry reports the stored ask; it must not adopt an unread rewrite.
func TestAskRetryDoesNotAdoptARewrittenCard(t *testing.T) {
	f := newFixture(t)
	card := filepath.Join(t.TempDir(), "card.md")
	writeCardFile(t, card, "Ship on Friday\n")
	id := cardAsk(t, f, card)
	writeCardFile(t, card, "Ship on Monday\n")
	res, err := f.svc.Ask(AskInput{From: "agent:one", ID: id, Artifact: card, Envelope: confirm("Ship on Friday?")})
	if err != nil || res.Status != "already_open" {
		t.Fatalf("retry: %+v %v", res, err)
	}
	if _, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y"}); !IsCardChanged(err) {
		t.Fatalf("answer: %v", err)
	}
}

func TestAsksWithoutARecordedCardAreAnswerable(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "never-existed.txt")
	for name, artifact := range map[string]string{"no artifact": "", "url": "https://example.invalid/card", "relative": "cards/one.md", "absent when sent": missing} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			id := cardAsk(t, f, artifact)
			if _, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y"}); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("stored by an older version", func(t *testing.T) {
		f := newFixture(t)
		card := filepath.Join(t.TempDir(), "card.md")
		writeCardFile(t, card, "Ship on Friday\n")
		env := confirm("Ship on Friday?")
		text, err := env.Validate()
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.svc.Store.CreateMessage(store.Message{ID: "ask-old", To: f.svc.Address, From: "agent:one", Text: text, Artifact: card}); err != nil {
			t.Fatal(err)
		}
		writeCardFile(t, card, "rewritten\n")
		if _, err := f.svc.Answer(AnswerInput{ID: "ask-old", Choice: "y"}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDismissRefusesAChangedRevision(t *testing.T) {
	f := newFixture(t)
	notice := f.ask(t, "agent:one", Envelope{Type: "ack", Title: "Backup ran"}).ID
	if _, err := f.svc.Ask(AskInput{From: "agent:one", Revise: notice, Envelope: Envelope{Type: "ack", Title: "Backup failed"}}); err != nil {
		t.Fatal(err)
	}
	zero, one := uint64(0), uint64(1)
	if _, err := f.svc.DismissRevision(notice, "", &zero); !hasCategory(err, "conflict") {
		t.Fatalf("stale dismiss: %v", err)
	}
	if m, err := f.svc.Store.ReadMessage(f.svc.Address, notice); err != nil || m.AckedAt != nil {
		t.Fatalf("the notice must stay open: %+v %v", m, err)
	}
	if _, err := f.svc.DismissRevision(notice, "", &one); err != nil {
		t.Fatal(err)
	}
}
