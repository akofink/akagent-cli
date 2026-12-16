package operator

import (
	"reflect"
	"testing"
)

func TestAckFYIRevisionsLeavesRevisedAndUndisplayedNoticesOpen(t *testing.T) {
	f := newFixture(t)
	svc := f.svc
	ask := func(title string) string {
		t.Helper()
		return f.ask(t, "agent:a", Envelope{Type: "ack", Title: title}).ID
	}
	kept, revised := ask("kept"), ask("revised")
	displayed := map[string]uint64{kept: 0, revised: 0}
	if _, err := svc.Ask(AskInput{From: "agent:a", Revise: revised, Envelope: Envelope{Type: "ack", Title: "now says more"}}); err != nil {
		t.Fatal(err)
	}
	later := ask("arrived after the screen was drawn")
	res, err := svc.AckFYIRevisions("agent:a", displayed)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.IDs, []string{kept}) || !reflect.DeepEqual(res.Changed, []string{revised}) || res.Remaining != 2 {
		t.Fatalf("result = %+v", res)
	}
	for _, id := range []string{revised, later} {
		if out, oerr := svc.Outcome(id); oerr != nil || out != OutcomeOpen {
			t.Fatalf("%s: outcome %q, %v; want open", id, out, oerr)
		}
	}
	res, err = svc.AckFYIRevisions("agent:a", map[string]uint64{revised: 1})
	if err != nil || !reflect.DeepEqual(res.IDs, []string{revised}) || len(res.Changed) != 0 {
		t.Fatalf("ack at the current revision = %+v, %v", res, err)
	}
}
