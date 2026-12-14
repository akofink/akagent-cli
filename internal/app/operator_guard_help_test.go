package app

import (
	"os"
	"strings"
	"testing"
)

// A displayed revision guards an answer against concurrent edits.
func TestOperatorAnswerExpectedRevision(t *testing.T) {
	setupOperatorTest(t)
	created := opAsk(t, "agent:one", "Original?")
	id := jsonOf(t, created)["id"].(string)
	revised := runCommand(t, []string{"operator", "ask", "--from", "agent:one", "--revise", id, "--type", "confirm", "--title", "Revised?"})
	if revised.code != 0 {
		t.Fatal(revised.stdout)
	}
	stale := runCommand(t, []string{"operator", "answer", id, "--choice", "y", "--expected-revision", "0"})
	if stale.code == 0 || !strings.Contains(stale.stdout, "category: conflict") {
		t.Fatal("stale answer succeeded", stale.stdout)
	}
	if len(opList(t)["asks"].([]any)) != 1 {
		t.Fatal("stale answer closed ask")
	}
	t.Setenv("AKAGENT_TASK_ID", "guarded")
	guarded := runCommand(t, []string{"operator", "answer", id, "--choice", "y", "--expected-revision", "1"})
	if guarded.code == 0 || !strings.Contains(guarded.stdout, "refused") {
		t.Fatal(guarded.stdout)
	}
	t.Setenv("AKAGENT_TASK_ID", "")
	answer := runCommand(t, []string{"operator", "answer", id, "--choice", "y", "--expected-revision", "1"})
	if answer.code != 0 {
		t.Fatal(answer.stdout)
	}
	closed := runCommand(t, []string{"operator", "answer", id, "--choice", "n", "--expected-revision", "1"})
	if closed.code == 0 || !strings.Contains(closed.stdout, "category: already_closed") {
		t.Fatal("closed answer did not report closure", closed.stdout)
	}
	initial := opAsk(t, "agent:one", "Unrevised?")
	initialID := jsonOf(t, initial)["id"].(string)
	zero := runCommand(t, []string{"operator", "answer", initialID, "--choice", "y", "--expected-revision", "0"})
	if zero.code != 0 {
		t.Fatal(zero.stdout)
	}
}

// Native wake guidance requires the exact sender's armed receiver.
func TestOperatorAskWakeGuidance(t *testing.T) {
	setupOperatorTest(t)
	adapterReceiver(t, "agent:awake", "pi", "ready", os.Getpid())
	awake := opAsk(t, "agent:awake", "Wake?")
	if awake.code != 0 || !strings.Contains(awake.stdout, "native inbox wake") || strings.Contains(awake.stdout, "message listen") {
		t.Fatal(awake.stdout)
	}
	other := opAsk(t, "agent:other", "Fallback?")
	if other.code != 0 || !strings.Contains(other.stdout, "message listen") {
		t.Fatal(other.stdout)
	}
	adapterReceiver(t, "agent:held", "pi", "unarmed", os.Getpid())
	held := opAsk(t, "agent:held", "Held?")
	if held.code != 0 || !strings.Contains(held.stdout, "message listen") {
		t.Fatal(held.stdout)
	}
	first := opAsk(t, "agent:awake", "Retry?", "--dedupe", "retry")
	id := jsonOf(t, first)["id"].(string)
	if answer := runCommand(t, []string{"operator", "answer", id, "--choice", "y"}); answer.code != 0 {
		t.Fatal(answer.stdout)
	}
	retry := opAsk(t, "agent:awake", "Retry?", "--dedupe", "retry")
	if retry.code != 0 || jsonOf(t, retry)["status"] != "already_closed" || !strings.Contains(retry.stdout, "message listen") || strings.Contains(retry.stdout, "native inbox wake") {
		t.Fatal(retry.stdout)
	}
}
