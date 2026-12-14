package app

import (
	"encoding/json"
	"testing"

	"github.com/akofink/akagent-cli/internal/derived"
)

// The approved task-link scope requires optional links in views and stale missing links.
func TestTaskLinksInViewsAndCheck(t *testing.T) {
	setupCheckTest(t)
	mustRun(t, []string{"task", "create", "--task-id", "plan", "--title", "Plan"}, []string{"task", "create", "--task-id", "board", "--title", "Board", "--parent", "plan", "--needs", "cards", "--found-from", "plan"})
	for _, args := range [][]string{{"task", "inspect", "board", "--format", "json"}, {"task", "list", "--all", "--format", "json"}} {
		r := runCommand(t, args)
		if r.code != 0 {
			t.Fatal(r.stdout)
		}
		var data struct {
			Task  taskView   `json:"task"`
			Tasks []taskView `json:"tasks"`
		}
		if err := json.Unmarshal([]byte(r.stdout), &data); err != nil {
			t.Fatal(err)
		}
		task := data.Task
		if len(data.Tasks) > 0 {
			for _, v := range data.Tasks {
				if v.ID == "board" {
					task = v
				}
			}
		}
		if task.Parent != "plan" || task.FoundFrom != "plan" || len(task.Needs) != 1 || task.Needs[0] != "cards" {
			t.Fatalf("links: %+v", task)
		}
	}
	r := runCommand(t, []string{"task", "check", "board", "--offline", "--format", "json"})
	if r.code != 0 {
		t.Fatal(r.stdout)
	}
	var report derived.Report
	if err := json.Unmarshal([]byte(r.stdout), &report); err != nil {
		t.Fatal(err)
	}
	if report.Summary.Stale != 1 || report.Summary.NeedsAction != 1 {
		t.Fatalf("report: %+v", report)
	}
	found := false
	for _, f := range report.Task {
		if f.State == "stale" && f.Detail == "needs: cards" {
			found = true
		}
	}
	if !found {
		t.Fatalf("report: %+v", report)
	}
}
