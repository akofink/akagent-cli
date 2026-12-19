package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// panesRunner answers tmux list-panes with panes and display-message with server.
type panesRunner struct{ panes, server string }

func (r panesRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name == "tmux" && len(args) > 0 && args[0] == "display-message" {
		if r.server == "" {
			return nil, errors.New("no server")
		}
		return []byte(r.server + "\n"), nil
	}
	if name == "tmux" {
		return []byte(r.panes), nil
	}
	return nil, nil
}

func TestRepairSupersededRequiresLiveSuccessorAndAttestation(t *testing.T) {
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "")
	host, _ := os.Hostname()
	previous := checkRunner
	checkRunner = panesRunner{panes: "%22|@11|10:20|\n"}
	t.Cleanup(func() { checkRunner = previous })
	mustRun(t, []string{"task", "create", "--title", "takeover", "--task-id", "takeover-task"},
		[]string{"task", "execution", "create", "takeover-task", "--execution-id", "old", "--target", "external", "--host", host, "--tmux-pane", "%21"},
		[]string{"task", "begin", "takeover-task", "--title", "takeover", "--execution-id", "new", "--takeover-from", "old", "--command", "pi", "--host", host, "--tmux-pane", "%22"})
	base := []string{"task", "repair", "superseded-execution", "--task-id", "takeover-task", "--execution-id", "old", "--successor-id", "new"}
	if result := runCommand(t, base); result.code != 0 || !strings.Contains(result.stdout, "old,0,") {
		t.Fatalf("preview: %+v", result)
	}
	if result := runCommand(t, append(append([]string{}, base...), "--apply", "--expected-revision", "0", "--contract", "takeover")); result.code == 0 {
		t.Fatalf("accepted missing attestation: %+v", result)
	}
	checkRunner = panesRunner{panes: "%21|@10|10:20|\n%22|@11|10:20|\n"}
	if check := runCommand(t, []string{"task", "check", "takeover-task"}); !strings.Contains(check.stdout, "multiple_live_executions") {
		t.Fatalf("missing duplicate-live finding: %+v", check)
	}
	if result := runCommand(t, base); result.code == 0 {
		t.Fatalf("accepted live predecessor: %+v", result)
	}
	checkRunner = panesRunner{panes: "%22|@11|10:20|\n"}
	apply := append(append([]string{}, base...), "--apply", "--expected-revision", "0", "--contract", "takeover", "--verified-ended")
	mustRun(t, apply)
	if result := runCommand(t, []string{"task", "inspect", "takeover-task"}); !strings.Contains(result.stdout, "result: unverified") {
		t.Fatalf("not closed: %+v", result)
	}
}

func TestRepairTerminalExecutionIsDryRunByDefault(t *testing.T) {
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "")
	mustRun(t, []string{"task", "create", "--title", "finished", "--task-id", "repair-task"},
		[]string{"task", "execution", "create", "repair-task", "--target", "external", "--execution-id", "attempt"},
		[]string{"task", "finish", "repair-task", "succeeded", "work delivered"},
		[]string{"task", "archive", "repair-task"})
	preview := runCommand(t, []string{"task", "repair", "terminal-executions"})
	if preview.code != 0 || !strings.Contains(preview.stdout, "mode: dry_run") || !strings.Contains(preview.stdout, "total: 1") || !strings.Contains(preview.stdout, "repair-task,attempt,0,") {
		t.Fatalf("preview: %+v", preview)
	}
	check := runCommand(t, []string{"task", "check", "--all", "--offline"})
	if !strings.Contains(check.stdout, "needs_action: 1") {
		t.Fatalf("dry run changed records: %+v", check)
	}
	for _, flags := range [][]string{
		{"--apply", "--expected-revision", "0", "--contract", "history"},
		{"--apply", "--expected-revision", "1", "--contract", "history", "--verified-ended"},
	} {
		args := append([]string{"task", "repair", "terminal-executions", "--task-id", "repair-task", "--execution-id", "attempt"}, flags...)
		if result := runCommand(t, args); result.code == 0 {
			t.Fatalf("accepted invalid closure %v", args)
		}
	}
	apply := []string{"task", "repair", "terminal-executions", "--task-id", "repair-task", "--execution-id", "attempt", "--apply", "--expected-revision", "0", "--contract", "historical-attempt", "--verified-ended"}
	mustRun(t, apply)
	check = runCommand(t, []string{"task", "check", "--all", "--offline"})
	if !strings.Contains(check.stdout, "needs_action: 0") {
		t.Fatalf("repair did not close execution: %+v", check)
	}
	if result := runCommand(t, apply); result.code == 0 {
		t.Fatalf("stale revision accepted: %+v", result)
	}
}

func TestRepairDoesNotSelectOpenOrExternallyOwnedTasks(t *testing.T) {
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "")
	mustRun(t, []string{"task", "create", "--title", "ongoing", "--task-id", "open-task"},
		[]string{"task", "execution", "create", "open-task", "--target", "external", "--execution-id", "open-attempt"})
	preview := runCommand(t, []string{"task", "repair", "terminal-executions"})
	if preview.code != 0 || !strings.Contains(preview.stdout, "total: 0") {
		t.Fatalf("selected open task: %+v", preview)
	}
}

func TestRepairSupersededAfterTmuxServerRestartReusesPaneID(t *testing.T) {
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "")
	host, _ := os.Hostname()
	previous := checkRunner
	t.Cleanup(func() { checkRunner = previous })
	// The predecessor was bound to %7 under the first tmux server.
	checkRunner = panesRunner{server: "100:1000"}
	mustRun(t, []string{"task", "create", "--title", "takeover", "--task-id", "reuse-task"},
		[]string{"task", "begin", "reuse-task", "--title", "takeover", "--execution-id", "old", "--command", "pi", "--host", host, "--tmux-pane", "%7"})
	// The tmux server restarts and hands %7 to the successor.
	checkRunner = panesRunner{server: "200:2000", panes: "%7|@1|200:2000|\n"}
	mustRun(t, []string{"task", "begin", "reuse-task", "--title", "takeover", "--execution-id", "new", "--takeover-from", "old", "--command", "pi", "--host", host, "--tmux-pane", "%7"})
	check := runCommand(t, []string{"task", "check", "reuse-task"})
	if !strings.Contains(check.stdout, "pane_reused") || !strings.Contains(check.stdout, "live") {
		t.Fatalf("predecessor and successor not distinguished: %s", check.stdout)
	}
	base := []string{"task", "repair", "superseded-execution", "--task-id", "reuse-task", "--execution-id", "old", "--successor-id", "new"}
	if result := runCommand(t, base); result.code != 0 || !strings.Contains(result.stdout, "old,0,") {
		t.Fatalf("preview: %+v", result)
	}
}

func TestLegacyExecutionWithoutServerIdentityKeepsPaneOnlyBehavior(t *testing.T) {
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "")
	host, _ := os.Hostname()
	previous := checkRunner
	t.Cleanup(func() { checkRunner = previous })
	checkRunner = panesRunner{panes: "%7|@1|200:2000|\n"} // identity lookup fails: nothing recorded
	mustRun(t, []string{"task", "begin", "legacy-task", "--title", "legacy", "--execution-id", "old", "--command", "pi", "--host", host, "--tmux-pane", "%7"})
	if check := runCommand(t, []string{"task", "check", "legacy-task"}); !strings.Contains(check.stdout, "live") || strings.Contains(check.stdout, "pane_reused") {
		t.Fatalf("legacy binding: %s", check.stdout)
	}
}

type hcRunner struct {
	output string
	err    error
}

func (r hcRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name != "hc" || strings.Join(args, " ") != "get --json t9" {
		return nil, errors.New("unexpected command")
	}
	return []byte(r.output), r.err
}

const hcLive = `{"address":"t9","created_ms":1000,"state":"live","foreground":{"name":"claude"}}`

func TestRepairSupersededObservesHCSuccessor(t *testing.T) {
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HC_TERMINAL_ID", "t9")
	host, _ := os.Hostname()
	previous := checkRunner
	checkRunner = hcRunner{output: hcLive}
	t.Cleanup(func() { checkRunner = previous })
	mustRun(t, []string{"task", "create", "--title", "takeover", "--task-id", "hc-task"},
		[]string{"task", "execution", "create", "hc-task", "--execution-id", "old", "--target", "external", "--host", host},
		[]string{"task", "begin", "hc-task", "--title", "takeover", "--execution-id", "new", "--takeover-from", "old", "--command", "claude"})
	if result := runCommand(t, []string{"task", "inspect", "hc-task"}); !strings.Contains(result.stdout, "t9") {
		t.Fatalf("hc binding not recorded: %+v", result)
	}
	// A repeated begin from the same terminal stays idempotent.
	mustRun(t, []string{"task", "begin", "hc-task", "--title", "takeover", "--execution-id", "new", "--takeover-from", "old", "--command", "claude"})
	base := []string{"task", "repair", "superseded-execution", "--task-id", "hc-task", "--execution-id", "old", "--successor-id", "new"}
	if result := runCommand(t, base); result.code != 0 || !strings.Contains(result.stdout, "old,0,") {
		t.Fatalf("live hc successor refused: %+v", result)
	}
	for name, runner := range map[string]hcRunner{
		"unreachable": {err: errors.New("hc down")},
		"malformed":   {output: "{"},
		"reused":      {output: strings.Replace(hcLive, "1000", "2000", 1)},
		"shell":       {output: strings.Replace(hcLive, `"claude"`, `"zsh"`, 1)},
		"finished":    {output: strings.Replace(hcLive, `"live"`, `"finished"`, 1)},
	} {
		checkRunner = runner
		if result := runCommand(t, base); result.code == 0 || !strings.Contains(result.stdout, "Successor is not observed live") {
			t.Fatalf("%s: accepted unverifiable successor: %+v", name, result)
		}
	}
}

func TestBeginInHCTerminalNotLiveStaysUnbound(t *testing.T) {
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HC_TERMINAL_ID", "t9")
	previous := checkRunner
	checkRunner = hcRunner{err: errors.New("hc down")}
	t.Cleanup(func() { checkRunner = previous })
	mustRun(t, []string{"task", "begin", "hc-task", "--title", "x", "--execution-id", "new", "--command", "claude"})
	if result := runCommand(t, []string{"task", "inspect", "hc-task"}); strings.Contains(result.stdout, "t9") {
		t.Fatalf("bound without evidence: %+v", result)
	}
}

// A sandboxed agent (Codex workspace-write) cannot reach hc; its launcher observed the terminal first.
func TestBeginUsesLaunchObservationOnlyWhenHCIsUnreachable(t *testing.T) {
	down := hcRunner{err: errors.New("Operation not permitted")}
	for name, tc := range map[string]struct {
		launch string
		runner hcRunner
		bound  bool
	}{
		"unreachable":     {"t9:new:1000:codex", down, true},
		"other terminal":  {"t8:new:1000:codex", down, false},
		"other execution": {"t9:old:1000:codex", down, false},
		"no foreground":   {"t9:new:1000:", down, false},
		"no created time": {"t9:new::codex", down, false},
		"malformed":       {"t9", down, false},
		"hc says done":    {"t9:new:1000:codex", hcRunner{output: strings.Replace(hcLive, `"live"`, `"finished"`, 1)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			setupTaskCommandTest(t)
			t.Setenv("TMUX_PANE", "")
			t.Setenv("HC_TERMINAL_ID", "t9")
			t.Setenv("AKAGENT_HC_LAUNCH", tc.launch)
			previous := checkRunner
			checkRunner = tc.runner
			t.Cleanup(func() { checkRunner = previous })
			mustRun(t, []string{"task", "begin", "hc-task", "--title", "x", "--execution-id", "new", "--command", "codex"})
			result := runCommand(t, []string{"task", "inspect", "hc-task", "--format", "json"})
			if result.code != 0 {
				t.Fatalf("inspect: %+v", result)
			}
			compact := strings.Join(strings.Fields(result.stdout), "")
			if got := strings.Contains(compact, `"hc":{"terminal":"t9","created_ms":1000,"foreground":"codex"}`); got != tc.bound {
				t.Fatalf("bound=%v, want %v: %s", got, tc.bound, result.stdout)
			}
		})
	}
}
