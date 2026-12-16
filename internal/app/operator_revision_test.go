package app

import (
	"strings"
	"testing"
)

// The approved ask-revision scope keeps the ID and shows the latest changed fields.
func TestOperatorAskRevision(t *testing.T) {
	setupOperatorTest(t)
	created := opAsk(t, "agent:one", "Ship now?", "--dedupe", "ship", "--detail", "Before checks")
	if created.code != 0 {
		t.Fatal(created.stdout)
	}
	id := jsonOf(t, created)["id"].(string)
	revised := runCommand(t, []string{"operator", "ask", "--from", "agent:one", "--revise", id, "--type", "confirm", "--title", "Ship after checks?", "--detail", "Checks passed", "--format", "json"})
	if revised.code != 0 || jsonOf(t, revised)["id"] != id || jsonOf(t, revised)["status"] != "revised" {
		t.Fatal(revised.stdout)
	}
	list := opList(t)
	asks := list["asks"].([]any)
	if len(asks) != 1 {
		t.Fatalf("asks: %v", asks)
	}
	ask := asks[0].(map[string]any)
	if ask["title"] != "Ship after checks?" || ask["detail"] != "Checks passed" || ask["revision"] != float64(1) || !strings.Contains(ask["changed"].(string), "title") {
		t.Fatalf("ask: %v", ask)
	}
	screen := runCommand(t, []string{"operator", "--keys", "<Enter>", "--size", "80x24"})
	if screen.code != 0 || !strings.Contains(screen.stdout, "changed:") || !strings.Contains(screen.stdout, "Ship after checks?") {
		t.Fatal(screen.stdout)
	}
	answer := runCommand(t, []string{"operator", "answer", id, "--choice", "y"})
	if answer.code != 0 {
		t.Fatal(answer.stdout)
	}
	after := runCommand(t, []string{"operator", "ask", "--from", "agent:one", "--revise", id, "--type", "confirm", "--title", "Ship later?"})
	if after.code == 0 {
		t.Fatal("revised a closed ask")
	}
}

func TestOperatorDismissExpectedRevision(t *testing.T) {
	setupOperatorTest(t)
	id := jsonOf(t, opAsk(t, "agent:one", "Ship now?"))["id"].(string)
	if r := runCommand(t, []string{"operator", "ask", "--from", "agent:one", "--revise", id, "--type", "confirm", "--title", "Ship later?"}); r.code != 0 {
		t.Fatal(r.stdout)
	}
	if r := runCommand(t, []string{"operator", "dismiss", id, "--expected-revision", "latest"}); r.code == 0 || !strings.Contains(r.stdout, "non-negative integer") {
		t.Fatal(r.stdout)
	}
	if r := runCommand(t, []string{"operator", "dismiss", id, "--expected-revision", "0"}); r.code == 0 || !strings.Contains(r.stdout, "changed since it was displayed") {
		t.Fatal(r.stdout)
	}
	if opList(t)["open"] != float64(1) {
		t.Fatal("a refused dismiss closed the ask")
	}
	if r := runCommand(t, []string{"operator", "dismiss", id, "--expected-revision", "1"}); r.code != 0 {
		t.Fatal(r.stdout)
	}
}
