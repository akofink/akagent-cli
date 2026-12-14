package app

import (
	"strings"
	"testing"
)

// The approved status guidance separates closed notices from reply acknowledgements.
func TestOperatorNoticeAndReplyAcknowledgements(t *testing.T) {
	setupOperatorTest(t)
	notice := opAskArgs(t, "task:one", "ack", "Notice", "--kind", "fyi", "--dedupe", "notice")
	if r := runCommand(t, []string{"operator", "dismiss", notice}); r.code != 0 {
		t.Fatal(r.stdout)
	}
	ask := opAskArgs(t, "task:one", "confirm", "Question", "--option", "y=yes", "--option", "n=no", "--dedupe", "question")
	if r := runCommand(t, []string{"operator", "answer", ask, "--choice", "y"}); r.code != 0 {
		t.Fatal(r.stdout)
	}
	status := runCommand(t, []string{"operator", "status", "--format", "json"})
	stats := jsonOf(t, status)["operator"].(map[string]any)["stats"].(map[string]any)
	if stats["acknowledged"] != float64(1) || stats["answered"] != float64(1) {
		t.Fatalf("stats: %v", stats)
	}
	reply := "ans-" + ask
	before := runCommand(t, []string{"message", "read", reply, "--inbox", "task:one", "--format", "json"})
	if before.code != 0 || strings.Contains(before.stdout, `"acked_by":"task:one"`) {
		t.Fatal(before.stdout)
	}
	if r := runCommand(t, []string{"message", "ack", reply, "--inbox", "task:one", "--by", "task:one"}); r.code != 0 {
		t.Fatal(r.stdout)
	}
	after := runCommand(t, []string{"message", "read", reply, "--inbox", "task:one", "--format", "json"})
	if after.code != 0 || !strings.Contains(after.stdout, `"acked_by":"task:one"`) {
		t.Fatal(after.stdout)
	}
	status = runCommand(t, []string{"operator", "status", "--format", "json"})
	stats = jsonOf(t, status)["operator"].(map[string]any)["stats"].(map[string]any)
	if stats["acknowledged"] != float64(1) || stats["answered"] != float64(1) {
		t.Fatalf("stats after reply ack: %v", stats)
	}
}
