package app

import (
	"bytes"
	"strings"
	"testing"

	"github.com/akofink/akagent-cli/internal/operator"
)

func TestOperatorAckFYIExpectedRevision(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("AKAGENT_OPERATOR", "")
	t.Setenv("AKAGENT_TASK_ID", "")
	t.Setenv("AKAGENT_EXECUTION_ID", "")
	t.Setenv("AGENT_INBOX_MODE", "")
	svc, err := openOperator()
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.Ask(operator.AskInput{From: "agent:a", Envelope: operator.Envelope{Type: "ack", Title: "Disk is fine"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Ask(operator.AskInput{From: "agent:a", Revise: res.ID, Envelope: operator.Envelope{Type: "ack", Title: "Disk is failing"}}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string) {
		var out bytes.Buffer
		code := Run(append([]string{"operator", "ack-fyi"}, args...), &out)
		return code, out.String()
	}
	if code, out := run("--expected-revision", res.ID+"=0"); code != 0 || !strings.Contains(out, "acked: 0") || !strings.Contains(out, "changed") {
		t.Fatalf("stale revision: %d\n%s", code, out)
	}
	if code, out := run("--expected-revision", res.ID); code != 2 {
		t.Fatalf("malformed flag: %d\n%s", code, out)
	}
	if code, out := run("--expected-revision", res.ID+"=1"); code != 0 || !strings.Contains(out, "acked: 1") {
		t.Fatalf("current revision: %d\n%s", code, out)
	}
}
