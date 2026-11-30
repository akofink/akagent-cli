package app

import (
	"strings"
	"testing"
)

func TestOperatorAskDefaultsSenderToTaskID(t *testing.T) {
	setupOperatorTest(t)
	t.Setenv("AKAGENT_TASK_ID", "01abc-task")
	r := runCommand(t, []string{"operator", "ask", "--type", "confirm", "--title", "Merge PR 5?", "--blocking", "--option", "y=yes", "--option", "n=no", "--recommended", "n", "--dedupe", "pr5", "--format", "json"})
	v := jsonOf(t, r)
	if r.code != 0 || v["from"] != "task:01abc-task" || v["id"] != "ask-task-01abc-task-pr5" {
		t.Fatalf("ask = (%d, %s)", r.code, r.stdout)
	}
	help := v["help"].(string)
	for _, want := range []string{"akagent message listen --inbox task:01abc-task --wait 5m", "akagent message ack", "reply-to ask-task-01abc-task-pr5", "akagent operator withdraw ask-task-01abc-task-pr5"} {
		if !strings.Contains(help, want) {
			t.Fatalf("help lacks %q: %s", want, help)
		}
	}
	// An explicit --from wins over the environment default.
	r = runCommand(t, []string{"operator", "ask", "--from", "agent:one", "--type", "confirm", "--title", "Other?", "--option", "y=yes", "--option", "n=no", "--format", "json"})
	if jsonOf(t, r)["from"] != "agent:one" {
		t.Fatalf("explicit from = %s", r.stdout)
	}
	// Withdraw defaults the same way and the same-sender check holds.
	r = runCommand(t, []string{"operator", "withdraw", "ask-task-01abc-task-pr5", "--reason", "moot", "--format", "json"})
	if v := jsonOf(t, r); r.code != 0 || v["status"] != "withdrawn" || v["from"] != "task:01abc-task" {
		t.Fatalf("withdraw = (%d, %s)", r.code, r.stdout)
	}
	t.Setenv("AKAGENT_TASK_ID", "someone-else")
	other := runCommand(t, []string{"operator", "ask", "--type", "confirm", "--title", "Mine", "--option", "y=yes", "--option", "n=no", "--dedupe", "x", "--format", "json"})
	if r := runCommand(t, []string{"operator", "withdraw", jsonOf(t, other)["id"].(string), "--from", "task:01abc-task"}); r.code != 1 || !strings.Contains(r.stdout, "category: refused") {
		t.Fatalf("cross-sender withdraw = (%d, %s)", r.code, r.stdout)
	}
	// The operator's answer lands in task:<id> and is readable without the adapter.
	t.Setenv("AKAGENT_TASK_ID", "")
	t.Setenv("AKAGENT_EXECUTION_ID", "")
	ask := runCommand(t, []string{"operator", "ask", "--from", "task:01abc-task", "--type", "confirm", "--title", "Ship?", "--option", "y=yes", "--option", "n=no", "--dedupe", "ship", "--format", "json"})
	id := jsonOf(t, ask)["id"].(string)
	if a := runCommand(t, []string{"operator", "answer", id, "--choice", "y"}); a.code != 0 {
		t.Fatalf("answer = (%d, %s)", a.code, a.stdout)
	}
	if got := runCommand(t, []string{"message", "read", "ans-" + id, "--inbox", "task:01abc-task", "--format", "json"}); got.code != 0 || !strings.Contains(got.stdout, `\"choice\":\"y\"`) && !strings.Contains(got.stdout, `"choice":"y"`) {
		t.Fatalf("task inbox = (%d, %s)", got.code, got.stdout)
	}
}

func TestOperatorAskWithoutSenderOrTaskIDIsUsageError(t *testing.T) {
	setupOperatorTest(t)
	for _, args := range [][]string{
		{"operator", "ask", "--type", "confirm", "--title", "x"},
		{"operator", "withdraw", "ask-agent-one-x"},
	} {
		r := runCommand(t, args)
		if r.code != 2 || !strings.Contains(r.stdout, "category: usage") || !strings.Contains(r.stdout, "AKAGENT_TASK_ID") {
			t.Fatalf("%v = (%d, %s)", args, r.code, r.stdout)
		}
	}
	// An id that cannot form an address is not used as a default.
	t.Setenv("AKAGENT_TASK_ID", "bad id!")
	if r := runCommand(t, []string{"operator", "ask", "--type", "confirm", "--title", "x"}); r.code != 2 || !strings.Contains(r.stdout, "category: usage") {
		t.Fatalf("bad task id = (%d, %s)", r.code, r.stdout)
	}
}

func TestOperatorStatusStats(t *testing.T) {
	setupOperatorTest(t)
	one := opAskArgs(t, "task:one", "confirm", "A?", "--option", "y=yes", "--option", "n=no", "--dedupe", "a")
	opAskArgs(t, "task:one", "confirm", "B?", "--option", "y=yes", "--option", "n=no", "--dedupe", "b")
	if r := runCommand(t, []string{"operator", "answer", one, "--choice", "y"}); r.code != 0 {
		t.Fatalf("answer = %s", r.stdout)
	}
	r := runCommand(t, []string{"operator", "status", "--format", "json"})
	st := jsonOf(t, r)["operator"].(map[string]any)["stats"].(map[string]any)
	if st["sent"].(float64) != 2 || st["answered"].(float64) != 1 || st["open"].(float64) != 1 || st["window"] != "all retained" {
		t.Fatalf("stats = %v", st)
	}
	if top := st["top_senders"].([]any); len(top) != 1 || top[0].(map[string]any)["from"] != "task:one" {
		t.Fatalf("top = %v", top)
	}
	if r := runCommand(t, []string{"operator", "status", "--since", "7d", "--format", "json"}); r.code != 0 || !strings.Contains(r.stdout, `"window":"last 168h0m0s"`) {
		t.Fatalf("since = (%d, %s)", r.code, r.stdout)
	}
	for _, bad := range []string{"0d", "5s", "abc", "9999d"} {
		if r := runCommand(t, []string{"operator", "status", "--since", bad}); r.code != 2 || !strings.Contains(r.stdout, "category: usage") {
			t.Fatalf("--since %s = (%d, %s)", bad, r.code, r.stdout)
		}
	}
	if r := runCommand(t, []string{"operator", "status"}); r.code != 0 || !strings.Contains(r.stdout, "stats") || !strings.Contains(r.stdout, "median_answer_seconds") {
		t.Fatalf("toon = (%d, %s)", r.code, r.stdout)
	}
}

func TestOperatorStatusDisabledPrintsNoCounters(t *testing.T) {
	setupOperatorTest(t)
	opAskArgs(t, "task:one", "confirm", "A?", "--option", "y=yes", "--option", "n=no", "--dedupe", "a")
	t.Setenv("AKAGENT_OPERATOR", "off")
	r := runCommand(t, []string{"operator", "status", "--format", "json"})
	if r.code != 0 || strings.Contains(r.stdout, "stats") || strings.Contains(r.stdout, `"enabled":true`) {
		t.Fatalf("disabled status = (%d, %s)", r.code, r.stdout)
	}
}
