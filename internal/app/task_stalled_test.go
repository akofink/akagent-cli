package app

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/derived"
	"github.com/akofink/akagent-cli/internal/store"
	"golang.org/x/sys/unix"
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
	needs, both := &[]string{"dep"}, &[]string{"dep", "other"}
	done := map[string]string{"dep": "succeeded"}
	tests := []struct {
		name       string
		task       store.Manifest
		executions []store.Execution
		runner     scriptedRunner
		last       time.Time
		outcomes   map[string]string
		want       []string
	}{
		{name: "live and old", executions: []store.Execution{tmux}, runner: live, last: old},
		{name: "live with cleared need", task: store.Manifest{Needs: needs}, executions: []store.Execution{tmux}, runner: live, last: fresh, outcomes: done},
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
		{name: "need cleared", task: store.Manifest{Needs: needs}, last: old, outcomes: done, want: []string{"wait_cleared"}},
		{name: "need open", task: store.Manifest{Needs: needs}, last: fresh},
		{name: "need failed", task: store.Manifest{Needs: needs}, last: fresh, outcomes: map[string]string{"dep": "failed"}, want: []string{"wait_failed"}},
		{name: "need unverified", task: store.Manifest{Needs: needs}, last: fresh, outcomes: map[string]string{"dep": "unverified"}, want: []string{"wait_unverified"}},
		{name: "one of two done", task: store.Manifest{Needs: both}, last: fresh, outcomes: done},
		{name: "both done", task: store.Manifest{Needs: both}, last: fresh, outcomes: map[string]string{"dep": "succeeded", "other": "succeeded"}, want: []string{"wait_cleared"}},
		{name: "failed beside open", task: store.Manifest{Needs: both}, last: fresh, outcomes: map[string]string{"dep": "failed"}, want: []string{"wait_failed"}},
		{name: "failed beside done", task: store.Manifest{Needs: both}, last: fresh, outcomes: map[string]string{"dep": "succeeded", "other": "failed"}, want: []string{"wait_failed"}},
		{name: "unverified beside open", task: store.Manifest{Needs: both}, last: fresh, outcomes: map[string]string{"dep": "unverified"}, want: []string{"wait_unverified"}},
		{name: "need missing", task: store.Manifest{Needs: needs}, last: fresh, outcomes: map[string]string{"dep": "missing"}, want: []string{"wait_unverified"}},
		{name: "missing beside open", task: store.Manifest{Needs: both}, last: fresh, outcomes: map[string]string{"dep": "missing"}, want: []string{"wait_unverified"}},
		{name: "failed beside missing", task: store.Manifest{Needs: both}, last: fresh, outcomes: map[string]string{"dep": "missing", "other": "failed"}, want: []string{"wait_failed"}},
		{name: "deferred and old", task: store.Manifest{Disposition: "deferred", Needs: needs}, last: old, outcomes: done},
		{name: "deferred with dead attempt", task: store.Manifest{Disposition: "deferred"}, executions: []store.Execution{tmux}, runner: scriptedRunner{output: "%1|@1|1:2|\n"}, last: old, want: []string{"execution_gone"}},
		{name: "finished", task: store.Manifest{Lifecycle: "finished"}, executions: []store.Execution{tmux}, last: old},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			snapshot := derived.StalledSnapshot{
				Snapshot:     derived.Snapshot{TaskID: "task", Task: test.task, Executions: test.executions},
				LastActivity: test.last,
				NeedOutcome: func(id string) string {
					if outcome := test.outcomes[id]; outcome != "" {
						return outcome
					}
					return derived.NeedOpen
				},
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
	// An open need is silent; one with no record is reported as missing, not as outstanding work.
	if report := run(); report.Checked != 3 || report.Total != 1 || report.Stalled[0].TaskID != "orphan" || report.Stalled[0].Kind != "wait_unverified" || report.Stalled[0].Detail != "needed work has no task record: never-created" {
		t.Fatalf("open and missing needs: %+v", report)
	}
	mustRun(t, []string{"task", "finish", "blocker", "succeeded", "delivered"})
	before := runCommand(t, []string{"task", "events", "waiter"})
	report := run()
	if report.Checked != 2 || report.Total != 2 || report.Stalled[0].TaskID != "orphan" || report.Stalled[1].TaskID != "waiter" || report.Stalled[1].Kind != "wait_cleared" || report.Stalled[1].LastActivity == "" {
		t.Fatalf("cleared need: %+v", report)
	}
	if after := runCommand(t, []string{"task", "events", "waiter"}); after.stdout != before.stdout {
		t.Fatalf("stalled wrote events:\n%s\n%s", before.stdout, after.stdout)
	}
	time.Sleep(5 * time.Millisecond)
	mustRun(t, []string{"task", "create", "--title", "quiet", "--task-id", "quiet"})
	time.Sleep(5 * time.Millisecond)
	if report := run("--idle", "1ms"); report.Total != 3 || report.Stalled[1].TaskID != "quiet" || report.Stalled[1].Kind != "idle" {
		t.Fatalf("idle: %+v", report)
	}
	text := runCommand(t, []string{"task", "stalled"})
	if text.code != 0 || !strings.Contains(text.stdout, "wait_cleared") {
		t.Fatalf("toon: %+v", text)
	}
}

func TestTaskOutcome(t *testing.T) {
	completed := func(result string) *store.ExternalCompletion { return &store.ExternalCompletion{Result: result} }
	for _, test := range []struct {
		name string
		task store.Manifest
		want string
	}{
		{"created", store.Manifest{Lifecycle: "created", Condition: "none"}, "open"},
		{"published failed but not finished", store.Manifest{Lifecycle: "created", Condition: "failed"}, "open"},
		{"finished succeeded", store.Manifest{Lifecycle: "finished", Condition: "succeeded"}, "succeeded"},
		{"archived succeeded", store.Manifest{Lifecycle: "finished", Condition: "succeeded", ArchiveState: "complete"}, "succeeded"},
		{"finished failed", store.Manifest{Lifecycle: "finished", Condition: "failed"}, "failed"},
		{"finished without outcome", store.Manifest{Lifecycle: "finished", Condition: "none"}, "unverified"},
		{"externally succeeded", store.Manifest{ExternalCompletion: completed("succeeded")}, "succeeded"},
		{"externally failed", store.Manifest{ExternalCompletion: completed("failed")}, "failed"},
		{"externally unverified", store.Manifest{ExternalCompletion: completed("unverified")}, "unverified"},
		{"stopped", store.Manifest{Lifecycle: "stopped"}, "unverified"},
		{"closed by disposition", store.Manifest{Lifecycle: "created", Disposition: "terminal"}, "unverified"},
	} {
		if got := derived.TaskOutcome(test.task); got != test.want {
			t.Errorf("%s: outcome = %s, want %s", test.name, got, test.want)
		}
	}
}

func TestTaskBeginAdoptsQueuedTask(t *testing.T) {
	setupCheckTest(t)
	mustRun(t,
		[]string{"task", "create", "--title", "first", "--task-id", "first"},
		[]string{"task", "create", "--title", "second", "--task-id", "second"},
		[]string{"task", "create", "--title", "queued", "--task-id", "queued", "--needs", "first", "--needs", "second", "--parent", "first", "--metadata", "queue.prompt=/notes/prompt.md"},
	)
	kinds := func() string {
		t.Helper()
		result := runCommand(t, []string{"task", "stalled", "--format", "json"})
		var report derived.StalledReport
		if result.code != 0 || json.Unmarshal([]byte(result.stdout), &report) != nil {
			t.Fatalf("stalled: %+v", result)
		}
		var found []string
		for _, row := range report.Stalled {
			if row.TaskID == "queued" {
				found = append(found, row.Kind)
			}
		}
		return strings.Join(found, ",")
	}
	mustRun(t, []string{"task", "finish", "first", "succeeded", "delivered"})
	if got := kinds(); got != "" {
		t.Fatalf("one of two needs done: %s", got)
	}
	mustRun(t, []string{"task", "finish", "second", "succeeded", "delivered"})
	if got := kinds(); got != "wait_cleared" {
		t.Fatalf("both needs done: %s", got)
	}
	begin := []string{"task", "begin", "queued", "--title", "queued", "--execution-id", "queued-01", "--command", "test"}
	if result := runCommand(t, []string{"task", "begin", "queued", "--title", "other", "--execution-id", "queued-01", "--command", "test"}); result.code == 0 || !strings.Contains(result.stdout, "conflict") {
		t.Fatalf("different title: %+v", result)
	}
	mustRun(t, begin, begin)
	result := runCommand(t, []string{"task", "inspect", "queued", "--format", "json"})
	var detail struct {
		Task struct {
			Status   string            `json:"status"`
			Parent   string            `json:"parent"`
			Needs    []string          `json:"needs"`
			Metadata map[string]string `json:"metadata"`
		} `json:"task"`
	}
	if result.code != 0 || json.Unmarshal([]byte(result.stdout), &detail) != nil {
		t.Fatalf("inspect: %+v", result)
	}
	if detail.Task.Status != "active" || detail.Task.Parent != "first" || !reflect.DeepEqual(detail.Task.Needs, []string{"first", "second"}) || detail.Task.Metadata["queue.prompt"] != "/notes/prompt.md" {
		t.Fatalf("begun task lost its links: %s", result.stdout)
	}
}

func TestTaskStalledReportsFailedNeed(t *testing.T) {
	setupCheckTest(t)
	mustRun(t,
		[]string{"task", "create", "--title", "first", "--task-id", "first"},
		[]string{"task", "create", "--title", "queued", "--task-id", "queued", "--needs", "first"},
		[]string{"task", "finish", "first", "failed", "tests failed"},
	)
	result := runCommand(t, []string{"task", "stalled", "--format", "json"})
	var report derived.StalledReport
	if result.code != 0 || json.Unmarshal([]byte(result.stdout), &report) != nil {
		t.Fatalf("stalled: %+v", result)
	}
	if report.Total != 1 || report.Stalled[0].Kind != "wait_failed" || report.Stalled[0].Detail != "needed work failed: first" {
		t.Fatalf("failed need: %+v", report)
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

func TestTaskStalledReportsDeadWatchers(t *testing.T) {
	setupCheckTest(t)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	lockFile := func(name string) *os.File {
		t.Helper()
		file, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		return file
	}
	record := func(host, lock, wait string) string {
		t.Helper()
		value, err := json.Marshal(map[string]string{"host": host, "lock": lock, "wait": wait})
		if err != nil {
			t.Fatal(err)
		}
		return string(value)
	}
	dead := lockFile("dead").Name()
	live := lockFile("live")
	if err := unix.Flock(int(live.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"task", "update", "waiter"}
	for key, value := range map[string]string{
		"watch.dead":       record(host, dead, "approval of PR 12"),
		"watch.live":       record(host, live.Name(), "approval of PR 13"),
		"watch.closed":     "closed",
		"watch.remote":     record(host+"-elsewhere", dead, "approval of PR 14"),
		"watch.no-file":    record(host, filepath.Join(dir, "absent"), "approval of PR 15"),
		"watch.directory":  record(host, dir, "approval of PR 16"),
		"watch.fifo":       record(host, fifo, "approval of PR 17"),
		"watch.relative":   record(host, "dead", "approval of PR 18"),
		"watch.no-host":    record("", dead, "approval of PR 19"),
		"watch.malformed":  "{",
		"unrelated.record": record(host, dead, "not a watcher"),
	} {
		args = append(args, "--metadata", key+"="+value)
	}
	mustRun(t, []string{"task", "create", "--title", "waiter", "--task-id", "waiter"}, args)
	run := func() derived.StalledReport {
		t.Helper()
		result := runCommand(t, []string{"task", "stalled", "--format", "json"})
		var report derived.StalledReport
		if result.code != 0 || json.Unmarshal([]byte(result.stdout), &report) != nil {
			t.Fatalf("stalled: %+v", result)
		}
		return report
	}
	details := func(report derived.StalledReport) []string {
		t.Helper()
		var found []string
		for _, row := range report.Stalled {
			if row.TaskID != "waiter" || row.Kind != "watcher_dead" {
				t.Fatalf("unexpected row: %+v", row)
			}
			found = append(found, row.Detail)
		}
		return found
	}
	before := runCommand(t, []string{"task", "events", "waiter"})
	if got, want := details(run()), []string{"watch.dead waiting for approval of PR 12"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("details = %v, want %v", got, want)
	}
	if after := runCommand(t, []string{"task", "events", "waiter"}); after.stdout != before.stdout {
		t.Fatalf("stalled wrote events:\n%s\n%s", before.stdout, after.stdout)
	}

	// The same watcher is reported once its process releases the lock.
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}
	if got, want := details(run()), []string{"watch.dead waiting for approval of PR 12", "watch.live waiting for approval of PR 13"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after exit: details = %v, want %v", got, want)
	}

	// Deferring the task does not hide a dead watcher; closing the wait does.
	mustRun(t, []string{"task", "disposition", "waiter", "deferred", "--reason", "parked"})
	if got := details(run()); len(got) != 2 {
		t.Fatalf("deferred: %v", got)
	}
	mustRun(t, []string{"task", "update", "waiter", "--metadata", "watch.dead=closed", "--metadata", "watch.live=closed"})
	if report := run(); report.Total != 0 {
		t.Fatalf("closed: %+v", report)
	}
}
