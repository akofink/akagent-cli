package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akofink/akagent-cli/internal/operator"
)

func TestCardRefusalShowsInTheFooter(t *testing.T) {
	for _, tc := range []struct {
		name, open, want string
		edit             func(path string) error
	}{
		{"changed from the list", "", "not answered: card changed; sender must revise it, or x dismisses", func(p string) error { return os.WriteFile(p, []byte("new"), 0o600) }},
		{"changed from the detail", "<Enter>", "not answered: card changed; sender must revise it, or x dismisses", func(p string) error { return os.WriteFile(p, []byte("new"), 0o600) }},
		{"unreadable", "<Enter>", "not answered: card unreadable; sender must revise it, or x dismisses", func(p string) error {
			if err := os.Remove(p); err != nil {
				return err
			}
			return os.Mkdir(p, 0o700)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			card := filepath.Join(t.TempDir(), "card.md")
			if err := os.WriteFile(card, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			res, err := f.svc.Ask(operator.AskInput{From: "agent:a", Artifact: card, Envelope: operator.Envelope{Type: "confirm", Title: "Ship?"}})
			if err != nil {
				t.Fatal(err)
			}
			s := f.session()
			if err := tc.edit(card); err != nil {
				t.Fatal(err)
			}
			s.keys(tc.open)
			before := s.M.Mode
			s.keys("1")
			if f.acked(res.ID) {
				t.Fatal("the ask must stay open")
			}
			if s.M.Mode != before {
				t.Fatalf("the refused ask left the screen: mode %v, was %v", s.M.Mode, before)
			}
			screen := render(s, 80, 24)
			if !strings.Contains(screen, tc.want) {
				t.Fatalf("refusal not on screen:\n%s", screen)
			}
			s.keys("x")
			if !f.acked(res.ID) {
				t.Fatalf("x must dismiss:\n%s", render(s, 80, 24))
			}
		})
	}
}

func TestDismissRefusesARevisionThatIsNotOnScreen(t *testing.T) {
	f := newFixture(t)
	id := f.ask(0, "agent:a", operator.Envelope{Type: "confirm", Title: "Soft?"})
	s := f.session()
	if _, err := f.svc.Ask(operator.AskInput{From: "agent:a", Revise: id, Envelope: operator.Envelope{Type: "confirm", Title: "Changed?"}}); err != nil {
		t.Fatal(err)
	}
	s.keys("x")
	if f.acked(id) || !strings.Contains(s.M.Message, "ask changed; review its latest revision") {
		t.Fatalf("stale dismiss: %q", s.M.Message)
	}
}

// The terminal cannot draw a figure, so the detail view names it and says what it shows.
func TestDetailNamesTheCardsPictures(t *testing.T) {
	f := newFixture(t)
	card := filepath.Join(t.TempDir(), "card.md")
	if err := os.WriteFile(card, []byte("Look\n\n![The login page](login.png)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(card), "login.png"), []byte("\x89PNG\r\n\x1a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Ask(operator.AskInput{From: "agent:a", Artifact: card, Envelope: operator.Envelope{Type: "confirm", Title: "Ship?"}}); err != nil {
		t.Fatal(err)
	}
	s := f.session()
	s.keys("<Enter>")
	if screen := render(s, 160, 40); !strings.Contains(screen, "picture login.png: The login page") {
		t.Fatalf("the picture is not named:\n%s", screen)
	}
}
