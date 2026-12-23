package app

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/akofink/akagent-cli/internal/derived"
	"github.com/akofink/akagent-cli/internal/store"
)

// hcHost answers `hc get` for each terminal named with its foreground program;
// every other terminal is not found.
type hcHost map[string]string

func (h hcHost) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name == "hc" && len(args) == 3 && h[args[2]] != "" {
		return []byte(`{"address":"` + args[2] + `","created_ms":5,"state":"live","foreground":{"name":"` + h[args[2]] + `"}}`), nil
	}
	return nil, &exec.ExitError{Stderr: []byte(`{"error":{"kind":"not_found"}}`)}
}

func setupSessionTest(t *testing.T, terminals hcHost) {
	t.Helper()
	setupTaskCommandTest(t)
	previousRunner, previousAncestors := checkRunner, ancestorPIDs
	checkRunner, ancestorPIDs = terminals, func() []int { return []int{4242} }
	t.Cleanup(func() { checkRunner, ancestorPIDs = previousRunner, previousAncestors })
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HC_TERMINAL_ID", "t1")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s1")
	t.Setenv("CLAUDE_PID", "4242")
}

func beginArgs(task string) []string {
	return []string{"task", "begin", task, "--title", task, "--execution-id", task + "-run", "--command", "agent"}
}

func sessionEvent(t *testing.T, args ...string) []string {
	t.Helper()
	result := runCommand(t, append([]string{"task", "execution", "session"}, args...))
	if result.code != 0 {
		t.Fatalf("%v: %+v", args, result)
	}
	var changed []string
	for _, line := range strings.Split(result.stdout, "\n") {
		// TOON rows are `task,execution,change`.
		if fields := strings.Split(strings.TrimSpace(line), ","); len(fields) == 3 && !strings.Contains(line, ":") {
			changed = append(changed, fields[0]+" "+fields[2])
		}
	}
	return changed
}

func stalledKinds(t *testing.T) []string {
	t.Helper()
	result := runCommand(t, []string{"task", "stalled", "--format", "json"})
	var report derived.StalledReport
	if result.code != 0 || json.Unmarshal([]byte(result.stdout), &report) != nil {
		t.Fatalf("stalled: %+v", result)
	}
	var kinds []string
	for _, row := range report.Stalled {
		kinds = append(kinds, row.TaskID+" "+row.Kind)
	}
	return kinds
}

func storedExecution(t *testing.T, task string) store.Execution {
	t.Helper()
	state, err := store.Open()
	if err != nil {
		t.Fatal(err)
	}
	execution, err := state.ReadExecution(task, task+"-run")
	if err != nil {
		t.Fatal(err)
	}
	return execution
}

func sessions(execution store.Execution) []string {
	var ids []string
	for _, reference := range execution.SessionReferences {
		ids = append(ids, reference.SessionID)
	}
	return ids
}

func want(t *testing.T, what string, got, expected []string) {
	t.Helper()
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("%s = %q, want %q", what, got, expected)
	}
}

func TestSessionEndAndResume(t *testing.T) {
	setupSessionTest(t, hcHost{"t1": "claude"})
	mustRun(t, beginArgs("mine"))
	want(t, "recorded sessions", sessions(storedExecution(t, "mine")), []string{"s1"})
	// A repeated begin still matches after the session was recorded.
	mustRun(t, beginArgs("mine"))
	want(t, "stalled while live", stalledKinds(t), nil)

	end := []string{"end", "--tool", "claude", "--session-id", "s1", "--reason", "prompt_input_exit"}
	want(t, "end", sessionEvent(t, end...), []string{"mine ended"})
	want(t, "second end", sessionEvent(t, end...), nil)
	// The terminal still shows the agent program; the record outranks it.
	want(t, "stalled after end", stalledKinds(t), []string{"mine session_ended"})
	ended := storedExecution(t, "mine")
	if ended.Condition != "active" || ended.Lifecycle != "created" || derived.ExecutionClosed(ended) {
		t.Fatalf("ending a session closed or republished the execution: %+v", ended)
	}
	if inspect := runCommand(t, []string{"task", "inspect", "mine"}); !strings.Contains(inspect.stdout, derived.SessionEnded) || !strings.Contains(inspect.stdout, "prompt_input_exit") {
		t.Fatalf("inspect does not show the end: %s", inspect.stdout)
	}

	want(t, "resume", sessionEvent(t, "resume", "--tool", "claude", "--session-id", "s1"), []string{"mine resumed"})
	want(t, "second resume", sessionEvent(t, "resume", "--tool", "claude", "--session-id", "s1"), nil)
	want(t, "stalled after resume", stalledKinds(t), nil)
	mustRun(t, []string{"task", "deliver", "mine", "mine-run", "--contract", "test", "--result", "succeeded", "--summary", "done", "--verified"})
}

func TestBeginByANewSessionClearsTheEnd(t *testing.T) {
	setupSessionTest(t, hcHost{"t1": "claude"})
	mustRun(t, beginArgs("mine"))
	sessionEvent(t, "end", "--tool", "claude", "--session-id", "s1")
	// A fresh agent in the same terminal picks the attempt up again.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s2")
	mustRun(t, beginArgs("mine"))
	want(t, "stalled", stalledKinds(t), nil)
	want(t, "sessions", sessions(storedExecution(t, "mine")), []string{"s1", "s2"})
}

func TestAFlaggedExecutionTakesNoUnrelatedSession(t *testing.T) {
	setupSessionTest(t, hcHost{"t1": "claude"})
	mustRun(t, beginArgs("mine"))
	launch := []string{"--task-id", "mine", "--execution-id", "mine-run"}
	sessionEvent(t, append([]string{"end", "--tool", "claude", "--session-id", "s1"}, launch...)...)
	// The process switched to another conversation and then quit.
	want(t, "second end", sessionEvent(t, append([]string{"end", "--tool", "claude", "--session-id", "s9"}, launch...)...), nil)
	want(t, "sessions", sessions(storedExecution(t, "mine")), []string{"s1"})
	want(t, "unrelated resume", sessionEvent(t, "resume", "--tool", "claude", "--session-id", "s9"), nil)
}

func TestSessionResumeFollowsTheTerminal(t *testing.T) {
	terminals := hcHost{"t1": "claude"}
	setupSessionTest(t, terminals)
	mustRun(t, beginArgs("mine"))

	// Quit to a shell, then resume in another terminal.
	sessionEvent(t, "end", "--tool", "claude", "--session-id", "s1")
	terminals["t1"], terminals["t2"] = "zsh", "claude"
	t.Setenv("HC_TERMINAL_ID", "t2")
	want(t, "resume elsewhere", sessionEvent(t, "resume", "--tool", "claude", "--session-id", "s1"), []string{"mine rebound", "mine resumed"})
	want(t, "stalled", stalledKinds(t), nil)
	if hc := storedExecution(t, "mine").HC; hc == nil || hc.Terminal != "t2" {
		t.Fatalf("binding = %+v", hc)
	}

	// Killed without a hook: the dead binding alone moves the execution.
	delete(terminals, "t2")
	terminals["t3"] = "claude"
	t.Setenv("HC_TERMINAL_ID", "t3")
	want(t, "resume after kill", sessionEvent(t, "resume", "--tool", "claude", "--session-id", "s1"), []string{"mine rebound"})

	// A second copy of the session does not take over, or end, a running one.
	terminals["t4"] = "claude"
	t.Setenv("HC_TERMINAL_ID", "t4")
	want(t, "second copy resumes", sessionEvent(t, "resume", "--tool", "claude", "--session-id", "s1"), nil)
	want(t, "second copy ends", sessionEvent(t, "end", "--tool", "claude", "--session-id", "s1"), nil)

	// Outside any terminal host there is nothing to bind to.
	t.Setenv("HC_TERMINAL_ID", "t3")
	sessionEvent(t, "end", "--tool", "claude", "--session-id", "s1")
	t.Setenv("HC_TERMINAL_ID", "")
	want(t, "resume unhosted", sessionEvent(t, "resume", "--tool", "claude", "--session-id", "s1"), []string{"mine rebound", "mine resumed"})
	if hc := storedExecution(t, "mine").HC; hc != nil {
		t.Fatalf("binding = %+v", hc)
	}
}

func TestSessionEventsReachOnlyOwnedExecutions(t *testing.T) {
	setupSessionTest(t, hcHost{"t1": "claude"})
	mustRun(t, beginArgs("mine"), beginArgs("closed"), beginArgs("delivered"))
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s2")
	mustRun(t, beginArgs("other"))
	mustRun(t,
		[]string{"task", "execution", "finish", "closed", "closed-run", "--caller-id", "c", "--operation-id", "o", "--expected-revision", "0", "--contract", "test", "--result", "failed"},
		[]string{"task", "deliver", "delivered", "delivered-run", "--contract", "test", "--result", "succeeded", "--summary", "done", "--verified"},
		// A binding the caller names belongs to someone else's process.
		append(beginArgs("remote"), "--host", "elsewhere"),
	)
	if got := sessions(storedExecution(t, "remote")); got != nil {
		t.Fatalf("recorded a session for a named binding: %q", got)
	}
	want(t, "end", sessionEvent(t, "end", "--tool", "claude", "--session-id", "s1"), []string{"mine ended"})
	want(t, "unknown session", sessionEvent(t, "end", "--tool", "claude", "--session-id", "s9"), nil)
	want(t, "other tool", sessionEvent(t, "end", "--tool", "codex", "--session-id", "s2"), nil)
}

func TestSessionLaunchExecutionAndContinuation(t *testing.T) {
	setupSessionTest(t, hcHost{"t1": "claude"})
	// The launcher began the execution before the agent process existed.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	mustRun(t, beginArgs("child"))
	launch := []string{"--task-id", "child", "--execution-id", "child-run"}
	want(t, "launch end", sessionEvent(t, append([]string{"end", "--tool", "claude", "--session-id", "s1"}, launch...)...), []string{"child ended"})
	// The end recorded the session, so a resume needs no launch environment.
	want(t, "resume", sessionEvent(t, "resume", "--tool", "claude", "--session-id", "s1"), []string{"child resumed"})

	// After a context clear the same process goes on as a new session.
	want(t, "continuation", sessionEvent(t, "resume", "--tool", "claude", "--session-id", "s2", "--previous-session-id", "s1"), []string{"child referenced"})
	want(t, "end of continuation", sessionEvent(t, "end", "--tool", "claude", "--session-id", "s2"), []string{"child ended"})
}

func TestCallerSessionNeedsAnAncestorProcess(t *testing.T) {
	setupSessionTest(t, hcHost{"t1": "claude"})
	// A terminal server started from a session passes its variables on.
	t.Setenv("CLAUDE_PID", "99")
	mustRun(t, beginArgs("leaked"))
	if got := sessions(storedExecution(t, "leaked")); got != nil {
		t.Fatalf("recorded an inherited session: %q", got)
	}
}

func TestAncestorsOf(t *testing.T) {
	table := "  1     0\n 10     1\n 20    10\n 30    20\nbad line here\n"
	if got := ancestorsOf(30, table); !slices.Equal(got, []int{20, 10}) {
		t.Fatalf("ancestors = %v", got)
	}
	if got := ancestorsOf(os.Getpid(), ""); got != nil {
		t.Fatalf("ancestors without a table = %v", got)
	}
}

func TestSessionUsage(t *testing.T) {
	setupTaskCommandTest(t)
	for _, args := range [][]string{
		{"end"}, {"end", "--tool", "claude"}, {"resume", "--session-id", "s"},
		{"end", "--tool", "claude", "--session-id", "s", "--task-id", "only"},
		{"end", "--tool", "claude", "--session-id", "s", "--previous-session-id", "p"},
		{"resume", "--tool", "claude", "--session-id", "s\n"},
	} {
		if result := runCommand(t, append([]string{"task", "execution", "session"}, args...)); result.code == 0 {
			t.Errorf("%q succeeded: %s", args, result.stdout)
		}
	}
}
