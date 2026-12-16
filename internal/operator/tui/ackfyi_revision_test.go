package tui

import (
	"strings"
	"testing"

	"github.com/akofink/akagent-cli/internal/operator"
)

func TestAckSenderLeavesANoticeRevisedAfterItWasDrawn(t *testing.T) {
	f := newFixture(t)
	id := f.ask(0, "agent:a", operator.Envelope{Type: "ack", Title: "Disk is fine"})
	s := f.session()
	if _, err := f.svc.Ask(operator.AskInput{From: "agent:a", Revise: id, Envelope: operator.Envelope{Type: "ack", Title: "Disk is failing"}}); err != nil {
		t.Fatal(err)
	}
	s.keys("A")
	if f.acked(id) || !strings.Contains(s.M.Message, "ask changed; review its latest revision") {
		t.Fatalf("a revised notice must stay open: acked=%v message=%q", f.acked(id), s.M.Message)
	}
	s.keys("A")
	if !f.acked(id) {
		t.Fatalf("the redrawn notice must be acknowledged: %q", s.M.Message)
	}
}
