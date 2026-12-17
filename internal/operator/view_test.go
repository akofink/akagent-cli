package operator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOutcomeSaysWhyAnAskClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		close func(t *testing.T, f *fixture, id string)
		want  Outcome
	}{
		"open": {func(*testing.T, *fixture, string) {}, OutcomeOpen},
		"answered": {func(t *testing.T, f *fixture, id string) {
			if _, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y"}); err != nil {
				t.Fatal(err)
			}
		}, OutcomeClosed},
		"dismissed": {func(t *testing.T, f *fixture, id string) {
			if _, err := f.svc.Dismiss(id, ""); err != nil {
				t.Fatal(err)
			}
		}, OutcomeClosed},
		"withdrawn, not yet refreshed": {func(t *testing.T, f *fixture, id string) {
			if _, err := f.svc.Withdraw(WithdrawInput{From: "agent:a", AskID: id}); err != nil {
				t.Fatal(err)
			}
		}, OutcomeWithdrawn},
		"withdrawn and closed": {func(t *testing.T, f *fixture, id string) {
			if _, err := f.svc.Withdraw(WithdrawInput{From: "agent:a", AskID: id}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.List(); err != nil {
				t.Fatal(err)
			}
		}, OutcomeWithdrawn},
		"expired, not yet refreshed": {func(t *testing.T, f *fixture, id string) {
			f.now = f.now.Add(2 * time.Hour)
		}, OutcomeExpired},
		"expired and closed": {func(t *testing.T, f *fixture, id string) {
			f.now = f.now.Add(2 * time.Hour)
			if _, err := f.svc.List(); err != nil {
				t.Fatal(err)
			}
		}, OutcomeExpired},
		"answered before its expiry passed": {func(t *testing.T, f *fixture, id string) {
			if _, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y"}); err != nil {
				t.Fatal(err)
			}
			f.now = f.now.Add(2 * time.Hour)
		}, OutcomeClosed},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			env := confirm("go?")
			env.Expires = f.now.Add(time.Hour).Format(time.RFC3339)
			id := f.ask(t, "agent:a", env).ID
			tc.close(t, f, id)
			got, err := f.svc.Outcome(id)
			if err != nil || got != tc.want {
				t.Fatalf("outcome = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestOutcomeOfASilentlyExpiredNotice(t *testing.T) {
	f := newFixture(t)
	id := f.ask(t, "agent:a", Envelope{Type: "ack", Title: "fyi", Expires: f.now.Add(time.Hour).Format(time.RFC3339)}).ID
	f.now = f.now.Add(2 * time.Hour)
	if _, err := f.svc.List(); err != nil {
		t.Fatal(err)
	}
	if got, err := f.svc.Outcome(id); err != nil || got != OutcomeExpired {
		t.Fatalf("outcome = %q, %v", got, err)
	}
}

func TestAnswerPrecheckRefusesBeforeAnythingIsSent(t *testing.T) {
	f := newFixture(t)
	id := f.ask(t, "agent:a", confirm("go?")).ID
	refusal := errors.New("not what was drawn")
	if _, err := f.svc.Answer(AnswerInput{ID: id, Choice: "y", Precheck: func() error { return refusal }}); !errors.Is(err, refusal) {
		t.Fatalf("err = %v", err)
	}
	if _, err := f.svc.Store.ReadMessage("agent:a", "ans-"+id); err == nil {
		t.Fatal("a refused answer was sent")
	}
	if got, _ := f.svc.Outcome(id); got != OutcomeOpen {
		t.Fatalf("outcome = %q, want open", got)
	}
}

// A view that reads less than the terminal cannot skip the card check with its
// reader: where it will not read, the answer is refused.
func TestAnswerIsRefusedWhenTheViewWillNotReadTheCard(t *testing.T) {
	dir := t.TempDir()
	card := filepath.Join(dir, "card.md")
	figure := filepath.Join(dir, "plan.svg")
	if err := os.WriteFile(figure, []byte("<svg/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(card, []byte("Ship\n\n![plan](plan.svg)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, refused := range []string{card, figure} {
		f := newFixture(t)
		res, err := f.svc.Ask(AskInput{From: "agent:a", Artifact: card, Envelope: Envelope{Type: "poll", Title: "go?", Options: []Option{{Key: "y", Label: "Yes"}, {Key: "n", Label: "No"}}}})
		if err != nil {
			t.Fatal(err)
		}
		read := func(path string) ([]byte, error) {
			if filepath.Base(path) == filepath.Base(refused) {
				return nil, fmt.Errorf("%s: %w", path, ErrCardFileRefused)
			}
			return os.ReadFile(path)
		}
		if _, err := f.svc.Answer(AnswerInput{ID: res.ID, Choice: "y", ReadCard: read}); !IsCardUnchecked(err) {
			t.Fatalf("with %s refused: %v, want card_unchecked", filepath.Base(refused), err)
		}
		if outcome, err := f.svc.Outcome(res.ID); err != nil || outcome != OutcomeOpen {
			t.Fatalf("the ask is %q, %v", outcome, err)
		}
		// The terminal's check reads both and answers.
		if _, err := f.svc.Answer(AnswerInput{ID: res.ID, Choice: "y"}); err != nil {
			t.Fatal(err)
		}
	}
}
