package app

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/derived"
	"github.com/akofink/akagent-cli/internal/store"
)

type scriptedRunner struct {
	output string
	stderr string
}

func (r scriptedRunner) Run(context.Context, string, ...string) ([]byte, error) {
	if r.stderr != "" {
		return nil, &exec.ExitError{Stderr: []byte(r.stderr)}
	}
	return []byte(r.output), nil
}

func TestStalledRules(t *testing.T) {
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	fresh, old := now.Add(-time.Hour), now.Add(-5*24*time.Hour)
	tmux := store.Execution{ID: "a", Host: host, TmuxPane: "%44"}
	hc := store.Execution{ID: "a", Host: host, HC: &store.HCBinding{Terminal: "t9", CreatedMS: 5, Foreground: "claude"}}
	remote := store.Execution{ID: "a", Host: host + "-elsewhere", TmuxPane: "%44"}
	closed := store.Execution{ID: "a", Lifecycle: "finished"}
	live := scriptedRunner{output: "%44|@1|1:2|\n"}
	hcLive := func(foreground string) scriptedRunner {
		return scriptedRunner{output: `{"address":"t9","created_ms":5,"state":"live","foreground":{"name":"` + foreground + `"}}`}
	}
	needs := &[]string{"dep"}
	tests := []struct {
		name       string
		task       store.Manifest
		executions []store.Execution
		runner     scriptedRunner
		last       time.Time
		needDone   bool
		want       []string
	}{
		{name: "live and old", executions: []store.Execution{tmux}, runner: live, last: old},
		{name: "live with cleared need", task: store.Manifest{Needs: needs}, executions: []store.Execution{tmux}, runner: live, last: fresh, needDone: true},
		{name: "pane absent", executions: []store.Execution{tmux}, runner: scriptedRunner{output: "%1|@1|1:2|\n"}, last: fresh, want: []string{"execution_gone"}},
		{name: "no tmux server", executions: []store.Execution{tmux}, runner: scriptedRunner{stderr: "no server running on /tmp/tmux-501/default\n"}, last: fresh, want: []string{"execution_gone"}},
		{name: "no tmux socket", executions: []store.Execution{tmux}, runner: scriptedRunner{stderr: "error connecting to /tmp/x (No such file or directory)\n"}, last: fresh, want: []string{"execution_gone"}},
		{name: "tmux permission failure", executions: []store.Execution{tmux}, runner: scriptedRunner{stderr: "error connecting to /tmp/x (Permission denied)\n"}, last: fresh},
		{name: "pane done", executions: []store.Execution{tmux}, runner: scriptedRunner{output: "%44|@1|1:2|done\n"}, last: fresh, want: []string{"agent_not_running"}},
		{name: "hc live", executions: []store.Execution{hc}, runner: hcLive("claude"), last: old},
		{name: "hc shell", executions: []store.Execution{hc}, runner: hcLive("zsh"), last: fresh, want: []string{"agent_not_running"}},
		{name: "hc ended", executions: []store.Execution{hc}, runner: scriptedRunner{output: `{"address":"t9","created_ms":5,"state":"exited"}`}, last: fresh, want: []string{"execution_gone"}},
		{name: "hc not found", executions: []store.Execution{hc}, runner: scriptedRunner{stderr: `{"error":{"kind":"not_found"}}`}, last: fresh, want: []string{"execution_gone"}},
		{name: "hc other failure", executions: []store.Execution{hc}, runner: scriptedRunner{stderr: `{"error":{"kind":"unavailable"}}`}, last: fresh},
		{name: "remote fresh", executions: []store.Execution{remote}, last: fresh},
		{name: "remote old", executions: []store.Execution{remote}, last: old, want: []string{"idle"}},
		{name: "active without open execution", task: store.Manifest{Condition: "active"}, executions: []store.Execution{closed}, last: fresh, want: []string{"no_open_execution"}},
		{name: "never started, fresh", last: fresh},
		{name: "never started, old", last: old, want: []string{"idle"}},
		{name: "unknown activity", want: nil},
		{name: "need cleared", task: store.Manifest{Needs: needs}, last: old, needDone: true, want: []string{"wait_cleared"}},
		{name: "need open", task: store.Manifest{Needs: needs}, last: fresh},
		{name: "deferred and old", task: store.Manifest{Disposition: "deferred", Needs: needs}, last: old, needDone: true},
		{name: "deferred with dead attempt", task: store.Manifest{Disposition: "deferred"}, executions: []store.Execution{tmux}, runner: scriptedRunner{output: "%1|@1|1:2|\n"}, last: old, want: []string{"execution_gone"}},
		{name: "finished", task: store.Manifest{Lifecycle: "finished"}, executions: []store.Execution{tmux}, last: old},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			snapshot := derived.StalledSnapshot{
				Snapshot:     derived.Snapshot{TaskID: "task", Task: test.task, Executions: test.executions},
				LastActivity: test.last,
				NeedTerminal: func(string) bool { return test.needDone },
			}
			report := derived.Stalled([]derived.StalledSnapshot{snapshot}, test.runner, derived.StalledOptions{Now: now, Idle: 72 * time.Hour})
			var kinds []string
			for _, row := range report.Stalled {
				kinds = append(kinds, row.Kind)
			}
			if !reflect.DeepEqual(kinds, test.want) {
				t.Fatalf("kinds = %v, want %v (%+v)", kinds, test.want, report)
			}
		})
	}
}

func TestTaskStalledCommandIsReadOnly(t *testing.T) {
	setupCheckTest(t)
	mustRun(t,
		[]string{"task", "create", "--title", "blocker", "--task-id", "blocker"},
		[]string{"task", "create", "--title", "waiter", "--task-id", "waiter", "--needs", "blocker"},
		[]string{"task", "create", "--title", "orphan", "--task-id", "orphan", "--needs", "never-created"},
	)
	run := func(args ...string) derived.StalledReport {
		t.Helper()
		result := runCommand(t, append([]string{"task", "stalled", "--format", "json"}, args...))
		var report derived.StalledReport
		if result.code != 0 || json.Unmarshal([]byte(result.stdout), &report) != nil {
			t.Fatalf("%v: %+v", args, result)
		}
		return report
	}
	if report := run(); report.Checked != 3 || report.Total != 0 {
		t.Fatalf("open need: %+v", report)
	}
	mustRun(t, []string{"task", "finish", "blocker", "succeeded", "delivered"})
	before := runCommand(t, []string{"task", "events", "waiter"})
	report := run()
	if report.Checked != 2 || report.Total != 1 || report.Stalled[0].TaskID != "waiter" || report.Stalled[0].Kind != "wait_cleared" || report.Stalled[0].LastActivity == "" {
		t.Fatalf("cleared need: %+v", report)
	}
	if after := runCommand(t, []string{"task", "events", "waiter"}); after.stdout != before.stdout {
		t.Fatalf("stalled wrote events:\n%s\n%s", before.stdout, after.stdout)
	}
	time.Sleep(5 * time.Millisecond)
	if report := run("--idle", "1ms"); report.Total != 2 || report.Stalled[0].TaskID != "orphan" || report.Stalled[0].Kind != "idle" {
		t.Fatalf("idle: %+v", report)
	}
	text := runCommand(t, []string{"task", "stalled"})
	if text.code != 0 || !strings.Contains(text.stdout, "wait_cleared") {
		t.Fatalf("toon: %+v", text)
	}
}

func TestTaskStalledUsage(t *testing.T) {
	setupCheckTest(t)
	for _, args := range [][]string{
		{"task", "stalled", "extra"},
		{"task", "stalled", "--idle"},
		{"task", "stalled", "--idle", "soon"},
		{"task", "stalled", "--idle", "-1h"},
		{"task", "stalled", "--format", "xml"},
	} {
		if result := runCommand(t, args); result.code != 2 || !strings.Contains(result.stdout, "task stalled") {
			t.Fatalf("%v: %+v", args, result)
		}
	}
}
