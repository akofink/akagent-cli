package operator

import (
	"sync"
	"testing"
)

// The approved ask-revision scope must not answer an earlier revision as the latest one.
func TestRevisionRejectsStaleAnswer(t *testing.T) {
	f := newFixture(t)
	ask := f.ask(t, "agent:one", confirm("Ship now?"))
	old := uint64(0)
	if _, err := f.svc.Ask(AskInput{From: "agent:one", Revise: ask.ID, Envelope: confirm("Ship after checks?")}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Answer(AnswerInput{ID: ask.ID, Choice: "y", ExpectedRevision: &old}); err == nil {
		t.Fatal("stale answer accepted")
	}
	list, err := f.svc.List()
	if err != nil || len(list.Items) != 1 || list.Items[0].Title != "Ship after checks?" {
		t.Fatalf("list: %+v %v", list, err)
	}
}

// Concurrent revisions and answers must not report a successful answer to a superseded ask.
func TestRevisionConcurrentAnswer(t *testing.T) {
	f := newFixture(t)
	ask := f.ask(t, "agent:one", confirm("Ship now?"))
	old := uint64(0)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	var reviseErr, answerErr error
	go func() {
		defer wg.Done()
		<-start
		_, reviseErr = f.svc.Ask(AskInput{From: "agent:one", Revise: ask.ID, Envelope: confirm("Ship after checks?")})
	}()
	go func() {
		defer wg.Done()
		<-start
		_, answerErr = f.svc.Answer(AnswerInput{ID: ask.ID, Choice: "y", ExpectedRevision: &old})
	}()
	close(start)
	wg.Wait()
	if (reviseErr == nil) == (answerErr == nil) {
		t.Fatalf("expected exactly one success: revise=%v answer=%v", reviseErr, answerErr)
	}
}
