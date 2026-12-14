package app

import (
	"os"
	"strings"
	"testing"
)

// The approved board workflow requires the displayed revision to guard answers.
func TestOperatorAnswerExpectedRevision(t *testing.T) {
	setupOperatorTest(t)
	created := opAsk(t, "agent:one", "Original?")
	id := jsonOf(t, created)["id"].(string)
	revised := runCommand(t, []string{"operator", "ask", "--from", "agent:one", "--revise", id, "--type", "confirm", "--title", "Revised?"})
	if revised.code != 0 {
		t.Fatal(revised.stdout)
	}
	stale := runCommand(t, []string{"operator", "answer", id, "--choice", "y", "--expected-revision", "0"})
	if stale.code == 0 {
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
	if closed.code == 0 {
		t.Fatal("closed answer succeeded", closed.stdout)
	}
}

// The approved guidance distinguishes an exact armed sender from other callers.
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
}
