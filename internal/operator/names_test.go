package operator

import "testing"

func TestPickNameOrder(t *testing.T) {
	full := NameCandidates{HCName: "adoption", TaskTitle: "operator adoption defaults", HCTitle: "Operator adoption defaults", Tab: "tab", Fallback: "Claude Code 8c33ee08", FallbackSource: "cli"}
	cases := []struct {
		mut          func(c *NameCandidates)
		name, source string
	}{
		{func(c *NameCandidates) {}, "adoption", "hc_name"},
		{func(c *NameCandidates) { c.HCName = "" }, "operator adoption defaults", "task"},
		{func(c *NameCandidates) { c.HCName, c.TaskTitle = "", "" }, "Operator adoption defaults", "hc"},
		{func(c *NameCandidates) { c.HCName, c.TaskTitle, c.HCTitle = "", "", "" }, "tab", "tab"},
		{func(c *NameCandidates) { c.HCName, c.TaskTitle, c.HCTitle, c.Tab = "", "", "", "" }, "Claude Code 8c33ee08", "cli"},
	}
	for i, tc := range cases {
		c := full
		tc.mut(&c)
		if n, s := PickName(c); n != tc.name || s != tc.source {
			t.Fatalf("case %d = %q %q", i, n, s)
		}
	}
}

func TestWithLiveOnlyHCNameWins(t *testing.T) {
	base := Name{Raw: "a", Display: "task title", Full: "task title (task t1)", Source: SourceTask, TaskID: "t1"}
	if got := base.WithLive(Listener{Listening: true}); got.Display != "task title" || got.Source != SourceTask {
		t.Fatalf("no hc name must not change the name: %+v", got)
	}
	if got := base.WithLive(Listener{HCName: "adoption"}); got.Source != SourceTask {
		t.Fatalf("a non-listening receiver must not rename: %+v", got)
	}
	got := base.WithLive(Listener{Listening: true, HCName: "adoption", HCTitle: "Operator adoption defaults"})
	if got.Display != "adoption" || got.Source != "hc_name" || got.Full != "adoption (Operator adoption defaults)" || got.Raw != "a" || got.TaskID != "t1" {
		t.Fatalf("name = %+v", got)
	}
	if c := got.Candidates; c.HCName != "adoption" || c.TaskTitle != "task title" || c.HCTitle != "Operator adoption defaults" {
		t.Fatalf("candidates = %+v", c)
	}
}
