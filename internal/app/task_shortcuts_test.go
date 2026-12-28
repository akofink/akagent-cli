package app

import (
	"os"
	"strings"
	"testing"

	"github.com/akofink/akagent-cli/internal/store"
)

func TestBeginAndDeliverWithResourceAndRetry(t *testing.T) {
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "%13")
	begin := []string{"task", "begin", "lean-task", "--title", "Lean work", "--execution-id", "attempt", "--command", "pi"}
	mustRun(t, begin)
	mustRun(t, []string{"task", "resource", "create", "lean-task", "--resource-id", "repo", "--repository", "demo", "--branch", "agent/lean", "--worktree", "/abs/lean"})
	mustRun(t, begin)
	before := runCommand(t, []string{"task", "inspect", "lean-task", "--format", "json"})
	if !strings.Contains(before.stdout, `"tmux_pane":"%13"`) || !strings.Contains(before.stdout, `"condition":"active"`) {
		t.Fatalf("begin: %s", before.stdout)
	}
	mustRun(t, []string{"task", "publish", "lean-task", "--condition", "blocked", "--reason", "waiting on review"})
	deliver := []string{"task", "deliver", "lean-task", "attempt", "--contract", "implementation", "--result", "succeeded", "--summary", "PR merged and verified", "--verified"}
	mustRun(t, deliver)
	inspection := runCommand(t, []string{"task", "inspect", "lean-task", "--format", "json"})
	if inspection.code != 0 || strings.Contains(inspection.stdout, `"reason":"waiting on review"`) || !strings.Contains(inspection.stdout, `"condition":"succeeded"`) {
		t.Fatalf("delivered task retained blocked reason: %+v", inspection)
	}
	mustRun(t, deliver)
	result := runCommand(t, []string{"task", "check", "lean-task", "--offline"})
	if result.code != 0 || strings.Contains(result.stdout, "task_terminal") || !strings.Contains(result.stdout, `"execution:attempt",current,closed`) {
		t.Fatalf("delivery: %+v", result)
	}
	if result := runCommand(t, begin); result.code != 1 {
		t.Fatalf("terminal begin accepted: %+v", result)
	}
}

func TestBeginAndDeliverRejectConflicts(t *testing.T) {
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "")
	begin := []string{"task", "begin", "shortcut-task", "--title", "work", "--execution-id", "attempt", "--command", "pi"}
	mustRun(t, begin)
	for _, args := range [][]string{
		{"task", "begin", "shortcut-task", "--title", "different", "--execution-id", "attempt", "--command", "pi"},
		{"task", "deliver", "shortcut-task", "attempt", "--contract", "test", "--result", "succeeded", "--summary", "done"},
		{"task", "deliver", "shortcut-task", "attempt", "--contract", "test", "--result", "succeeded", "--summary", "done", "--verified", "--verified"},
	} {
		if got := runCommand(t, args); got.code == 0 {
			t.Fatalf("accepted conflict or unverified completion: %v", args)
		}
	}
	mustRun(t, []string{"task", "execution", "create", "shortcut-task", "--execution-id", "other", "--target", "external"})
	if got := runCommand(t, []string{"task", "deliver", "shortcut-task", "attempt", "--contract", "test", "--result", "succeeded", "--summary", "done", "--verified"}); got.code != 1 {
		t.Fatalf("accepted open successor: %+v", got)
	}
}

func TestDeliverResumesAfterExecutionClose(t *testing.T) {
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "")
	mustRun(t, []string{"task", "begin", "partial-task", "--title", "work", "--execution-id", "attempt", "--command", "pi"},
		[]string{"task", "execution", "finish", "partial-task", "attempt", "--caller-id", "agent", "--operation-id", "deliver", "--expected-revision", "0", "--contract", "implementation", "--result", "succeeded"})
	mustRun(t, []string{"task", "deliver", "partial-task", "attempt", "--contract", "implementation", "--result", "succeeded", "--summary", "verified", "--verified"})
}

func TestBeginRefusesSecondOpenAttempt(t *testing.T) {
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "")
	begin := func(id string, extra ...string) []string {
		return append([]string{"task", "begin", "guarded", "--title", "work", "--execution-id", id, "--command", "pi"}, extra...)
	}
	refused := func(args []string, want ...string) {
		t.Helper()
		got := runCommand(t, args)
		for _, text := range want {
			if got.code != 1 || !strings.Contains(got.stdout, text) {
				t.Fatalf("%v: want refusal naming %q, got %+v", args, text, got)
			}
		}
	}
	mustRun(t, begin("first"))
	mustRun(t, begin("first"))
	refused(begin("second"), "open execution: first", "handed off", "--takeover-from first")
	if got := runCommand(t, []string{"task", "inspect", "guarded", "--format", "json"}); strings.Contains(got.stdout, "second") {
		t.Fatalf("refused attempt was recorded: %s", got.stdout)
	}
	refused(begin("second", "--takeover-from", "missing"), "not an execution")
	mustRun(t, begin("second", "--takeover-from", "first"))
	mustRun(t, begin("second"))
	// One named takeover does not cover a second open attempt.
	refused(begin("third", "--takeover-from", "first"), "open execution: second")
	// A published handoff admits the successor without the flag.
	mustRun(t, []string{"task", "execution", "publish", "guarded", "first", "--condition", "waiting", "--activity", "handed off"},
		[]string{"task", "execution", "publish", "guarded", "second", "--condition", "waiting", "--activity", "handed off"},
		begin("third"),
		[]string{"task", "execution", "handoff", "guarded", "second", "--successor-execution", "third", "--operation-id", "baton", "--expected-revision", "0", "--takeover-verified", "--predecessor-closed"})
	refused(begin("fourth"), "open execution: third")
	mustRun(t, []string{"task", "execution", "finish", "guarded", "third", "--caller-id", "agent", "--operation-id", "ended", "--expected-revision", "0", "--contract", "implementation", "--result", "unverified"},
		begin("fourth"))
}

func TestRefusedFirstBeginLeavesNoTask(t *testing.T) {
	for _, tc := range []struct {
		name, execution, message string
		extra                    []string
		code                     int
	}{
		{name: "invalid execution ID", execution: "bad id", message: "Invalid execution ID", code: 2},
		{name: "missing takeover", execution: "attempt", message: "--takeover-from missing is not an execution of task fresh",
			extra: []string{"--takeover-from", "missing"}, code: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t, nil)
			begin := []string{"task", "begin", "fresh", "--title", "Fresh work", "--execution-id", tc.execution, "--command", "pi"}
			result := runCommand(t, append(begin, tc.extra...))
			if result.code != tc.code || !strings.Contains(result.stdout, tc.message) {
				t.Fatalf("want exit %d and %q, got %+v", tc.code, tc.message, result)
			}
			if after := w.read(); !equalFiles(w.current.files, after.files) {
				t.Fatalf("refused begin changed the store: %s", differences(w.current.files, after.files))
			}
		})
	}
}

func TestEndedTaskGuards(t *testing.T) {
	w := newWorld(t, nil)
	mustRun(t,
		[]string{"task", "begin", "ended", "--title", "Work", "--execution-id", "first", "--command", "pi"},
		[]string{"task", "execution", "create", "ended", "--execution-id", "second", "--target", "external"},
		[]string{"task", "finish", "ended", "succeeded", "done"},
	)
	create := []string{"task", "execution", "create", "ended", "--execution-id", "late", "--target", "external"}
	refused := func(args []string, message string) {
		t.Helper()
		before := w.read()
		result := runCommand(t, args)
		if result.code != 1 || !strings.Contains(result.stdout, message) ||
			!strings.Contains(result.stdout, "Create a new task with `akagent task begin` to continue the work") {
			t.Fatalf("%v: expected conflict with %q and recovery, got %+v", args, message, result)
		}
		if after := w.read(); !equalFiles(before.files, after.files) {
			t.Fatalf("refused %v changed the store: %s", args, differences(before.files, after.files))
		}
	}
	refused(create, "Cannot create an execution for terminal task ended")
	mustRun(t, []string{"task", "archive", "ended"})
	refused(create, "Cannot create an execution for terminal task ended")
	refused([]string{"task", "publish", "ended", "--condition", "active"}, "Cannot publish archived task ended as active")
	refused([]string{"task", "disposition", "ended", "in-flight", "--reason", "resume"}, "Cannot set archived task ended to in-flight")
}

func TestTerminalTaskExecutionCreateCanRepairPartialWrite(t *testing.T) {
	w := newWorld(t, nil)
	mustRun(t, []string{"task", "create", "--task-id", "partial", "--title", "Partial work"})
	// The execution file made it to disk, but the task index did not.
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.state.CreateExecution("partial", store.Execution{
		ID: "attempt", TaskID: "partial", Target: "tool", Label: "tool", Host: host, Lifecycle: "created", Condition: "none",
	}, nil); err != nil {
		t.Fatal(err)
	}
	mustRun(t, []string{"task", "finish", "partial", "succeeded", "done"})
	retry := []string{"task", "execution", "create", "partial", "--execution-id", "attempt", "--target", "tool"}
	requireContains(t, "wrong inputs", runCommand(t, append(retry, "--command", "different")), 1,
		"Cannot create an execution for terminal task partial")
	mustRun(t, retry)
	requireContains(t, "repaired index", runCommand(t, []string{"task", "execution", "inspect", "partial", "attempt"}), 0, "id: attempt")
	requireContains(t, "already indexed", runCommand(t, retry), 1, "Cannot create an execution for terminal task partial")
}
