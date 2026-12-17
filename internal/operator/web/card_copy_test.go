package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKeptCardIsDrawnAndAnsweredAfterItsWorktreeIsRemoved(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(t.TempDir(), "worktree")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(dir, "plan.svg"), figureSVG)
	card := filepath.Join(dir, "plan.md")
	f.write(card, "Ship on Friday\n\n![The plan](plan.svg)\n")
	id := f.ask(card, poll("go?"))
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	c := f.card(id)
	if c.Problem != "" || !strings.Contains(c.HTML, "Ship on Friday") || !strings.Contains(c.HTML, "data:image/svg+xml;base64,") {
		t.Fatalf("card: %+v", c)
	}
	if got := f.answer(c, nil); !got.OK {
		t.Fatalf("answer: %+v", got)
	}
}
