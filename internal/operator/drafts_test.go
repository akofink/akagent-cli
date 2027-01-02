package operator

import "testing"

func TestDraftsKeepOtherKeys(t *testing.T) {
	s := newFixture(t).svc
	if err := s.SaveDrafts(map[string]string{"message:a": "one", "note:b": "two"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveDrafts(map[string]string{"message:a": ""}); err != nil {
		t.Fatal(err)
	}
	if got := s.Drafts(); len(got) != 1 || got["note:b"] != "two" {
		t.Fatalf("drafts = %v", got)
	}
}
