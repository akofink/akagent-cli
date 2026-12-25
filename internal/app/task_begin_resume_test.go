package app

import (
	"strings"
	"testing"
)

func TestBeginKeepsTheReasonAndActivityItReplaces(t *testing.T) {
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "")
	begin := []string{"task", "begin", "resumed", "--title", "work", "--execution-id", "attempt", "--command", "pi"}
	mustRun(t, begin,
		[]string{"task", "publish", "resumed", "--condition", "blocked", "--reason", "needs review", "--activity", "asked owner"},
		[]string{"task", "execution", "publish", "resumed", "attempt", "--condition", "waiting", "--activity", "handed off"})
	got := runCommand(t, begin)
	for _, want := range []string{"replaced[2]", "needs review", "asked owner", "handed off"} {
		if got.code != 0 || !strings.Contains(got.stdout, want) {
			t.Fatalf("begin does not print %q: %+v", want, got)
		}
	}
	events := runCommand(t, []string{"task", "events", "resumed"})
	for _, want := range []string{"replaced", "needs review", "asked owner", "handed off"} {
		if events.code != 0 || !strings.Contains(events.stdout, want) {
			t.Fatalf("events do not keep %q: %+v", want, events)
		}
	}
	if again := runCommand(t, begin); again.code != 0 || strings.Contains(again.stdout, "replaced[") {
		t.Fatalf("retry reported a replacement: %+v", again)
	}
}

func TestBeginDoesNotConsumeAHandoffASuccessorIsUsing(t *testing.T) {
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "")
	begin := func(id string) []string {
		return []string{"task", "begin", "baton", "--title", "work", "--execution-id", id, "--command", "pi"}
	}
	mustRun(t, begin("old"),
		[]string{"task", "execution", "publish", "baton", "old", "--condition", "waiting", "--activity", "handed off"},
		begin("new"))
	got := runCommand(t, begin("old"))
	if got.code != 1 || !strings.Contains(got.stdout, "handed off") || !strings.Contains(got.stdout, "new") {
		t.Fatalf("predecessor consumed the handoff: %+v", got)
	}
	mustRun(t, []string{"task", "execution", "handoff", "baton", "old", "--successor-execution", "new", "--operation-id", "h", "--expected-revision", "0", "--takeover-verified", "--predecessor-closed"})
}
