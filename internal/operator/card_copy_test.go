package operator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akofink/akagent-cli/internal/store"
)

// cardWorktree writes a card with one figure in a folder that stands for the
// asking task's worktree.
func cardWorktree(t *testing.T) (dir, card string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "worktree")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	card = filepath.Join(dir, "card.md")
	writeCardFile(t, card, "Ship on Friday\n\n![State](state.svg)\n")
	writeCardFile(t, filepath.Join(dir, "state.svg"), "<svg>asked</svg>")
	return dir, card
}

func TestCardOpensAndIsAnsweredAfterItsWorktreeIsRemoved(t *testing.T) {
	f := newFixture(t)
	dir, card := cardWorktree(t)
	id := cardAsk(t, f, card)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	list, err := f.svc.List()
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("list: %+v %v", list, err)
	}
	items := list.Items
	opened, err := os.ReadFile(items[0].Artifact)
	if err != nil || string(opened) != "Ship on Friday\n\n![State](state.svg)\n" {
		t.Fatalf("the card does not open: %q %v", opened, err)
	}
	fig, err := os.ReadFile(filepath.Join(filepath.Dir(items[0].Artifact), "state.svg"))
	if err != nil || string(fig) != "<svg>asked</svg>" {
		t.Fatalf("the figure does not open: %q %v", fig, err)
	}
	if res, err := f.svc.Ask(AskInput{From: "agent:one", ID: id, Artifact: card, Envelope: confirm("Ship on Friday?")}); err != nil || res.Status != "already_open" {
		t.Fatalf("a retry after the worktree is gone: %+v %v", res, err)
	}
	zero := uint64(0)
	if _, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y", ExpectedRevision: &zero}); err != nil {
		t.Fatal(err)
	}
}

func TestKeptCardGuardsTheAnswer(t *testing.T) {
	kept := func(t *testing.T, f *fixture) string {
		list, err := f.svc.List()
		if err != nil || len(list.Items) != 1 {
			t.Fatalf("list: %+v %v", list, err)
		}
		return filepath.Dir(list.Items[0].Artifact)
	}
	for _, tc := range []struct {
		name string
		edit func(t *testing.T, source, copied string)
		is   func(error) bool
	}{
		{"source card edited", func(t *testing.T, source, _ string) {
			writeCardFile(t, filepath.Join(source, "card.md"), "Delete the old bucket\n")
		}, IsCardChanged},
		{"source figure edited", func(t *testing.T, source, _ string) {
			writeCardFile(t, filepath.Join(source, "state.svg"), "<svg>new</svg>")
		}, IsCardChanged},
		{"source figure removed, card still there", func(t *testing.T, source, _ string) {
			if err := os.Remove(filepath.Join(source, "state.svg")); err != nil {
				t.Fatal(err)
			}
		}, IsCardChanged},
		{"copy edited", func(t *testing.T, _, copied string) {
			writeCardFile(t, filepath.Join(copied, "card.md"), "Delete the old bucket\n")
		}, IsCardChanged},
		{"copy removed", func(t *testing.T, _, copied string) {
			if err := os.RemoveAll(copied); err != nil {
				t.Fatal(err)
			}
		}, IsCardUnreadable},
		{"worktree path replaced by a file", func(t *testing.T, source, _ string) {
			if err := os.RemoveAll(source); err != nil {
				t.Fatal(err)
			}
			writeCardFile(t, source, "x")
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			dir, card := cardWorktree(t)
			id := cardAsk(t, f, card)
			tc.edit(t, dir, kept(t, f))
			_, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y"})
			if tc.is == nil {
				if err != nil {
					t.Fatal(err)
				}
			} else if !tc.is(err) {
				t.Fatalf("answer: %v", err)
			}
		})
	}
}

func TestRevisionKeepsTheRevisedCard(t *testing.T) {
	f := newFixture(t)
	dir, card := cardWorktree(t)
	id := cardAsk(t, f, card)
	writeCardFile(t, filepath.Join(dir, "state.svg"), "<svg>revised</svg>")
	res, err := f.svc.Ask(AskInput{From: "agent:one", Revise: id, Artifact: card, Envelope: confirm("Ship on Friday?")})
	if err != nil || res.Status != "revised" {
		t.Fatalf("revise: %+v %v", res, err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	list, err := f.svc.List()
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("list: %+v %v", list, err)
	}
	fig, err := os.ReadFile(filepath.Join(filepath.Dir(list.Items[0].Artifact), "state.svg"))
	if err != nil || string(fig) != "<svg>revised</svg>" {
		t.Fatalf("figure: %q %v", fig, err)
	}
	one := uint64(1)
	if _, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y", ExpectedRevision: &one}); err != nil {
		t.Fatal(err)
	}
}

func TestAskIsRefusedWhenTheCardCannotBeKept(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		prepare    func(t *testing.T, dir, card string)
	}{
		{"card missing", "card.md is missing", func(t *testing.T, _, card string) {
			if err := os.Remove(card); err != nil {
				t.Fatal(err)
			}
		}},
		{"figure missing", "figure state.svg that the card shows is missing", func(t *testing.T, dir, _ string) {
			if err := os.Remove(filepath.Join(dir, "state.svg")); err != nil {
				t.Fatal(err)
			}
		}},
		{"card too large", "larger than the 1 MiB limit", func(t *testing.T, _, card string) {
			writeCardFile(t, card, strings.Repeat("x", maxCopyCardBytes+1))
		}},
		{"figure too large", "larger than the 4 MiB limit", func(t *testing.T, dir, _ string) {
			writeCardFile(t, filepath.Join(dir, "state.svg"), strings.Repeat("x", maxCopyFigureBytes+1))
		}},
		{"figure outside the folder", "from outside its own folder", func(t *testing.T, _, card string) {
			writeCardFile(t, card, "![x](../state.svg)\n")
		}},
		{"too many figures", "more than 32 figures", func(t *testing.T, dir, card string) {
			var b strings.Builder
			for i := 0; i <= maxCopyFigures; i++ {
				name := "f" + strings.Repeat("x", i) + ".svg"
				writeCardFile(t, filepath.Join(dir, name), "<svg/>")
				b.WriteString("![f](" + name + ")\n")
			}
			writeCardFile(t, card, b.String())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			dir, card := cardWorktree(t)
			tc.prepare(t, dir, card)
			_, err := f.svc.Ask(AskInput{From: "agent:one", Artifact: card, Envelope: confirm("Ship on Friday?")})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ask: %v, want %q", err, tc.want)
			}
			if list, lerr := f.svc.List(); lerr != nil || len(list.Items) != 0 {
				t.Fatalf("an ask was stored: %+v %v", list, lerr)
			}
		})
	}
}

// An ask stored before copies were kept opens from the path it names.
func TestOldAskStillOpensFromItsOwnPath(t *testing.T) {
	f := newFixture(t)
	_, card := cardWorktree(t)
	env := confirm("Ship on Friday?")
	text, err := env.Validate()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Store.CreateMessage(store.Message{ID: "ask-old", To: f.svc.Address, From: "agent:one", Text: text, Artifact: card, CardDigest: recordableCardDigest(card)}); err != nil {
		t.Fatal(err)
	}
	list, err := f.svc.List()
	if err != nil || len(list.Items) != 1 || list.Items[0].Artifact != card {
		t.Fatalf("list: %+v %v", list, err)
	}
	if _, err := f.svc.Answer(AnswerInput{ID: "ask-old", Choice: "y"}); err != nil {
		t.Fatal(err)
	}
}
