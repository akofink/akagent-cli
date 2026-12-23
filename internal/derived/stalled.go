package derived

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

// Stalled-work kinds: work that is still open in the records and that no
// event-driven wake will report, because what should have happened did not.
const (
	StalledExecutionGone   = "execution_gone"
	StalledAgentNotRunning = "agent_not_running"
	StalledNoOpenExecution = "no_open_execution"
	StalledWaitCleared     = "wait_cleared"
	StalledWaitFailed      = "wait_failed"
	StalledWaitUnverified  = "wait_unverified"
	StalledIdle            = "idle"
	StalledWatcherDead     = "watcher_dead"
	StalledSessionEnded    = "session_ended"
)

// How a linked task that another task needs currently stands.
const (
	NeedOpen       = "open"
	NeedSucceeded  = "succeeded"
	NeedFailed     = "failed"
	NeedUnverified = "unverified"
	NeedMissing    = "missing"
)

// TaskOutcome classifies a task as a prerequisite. Only a recorded success is
// NeedSucceeded; work that ended some other way is never reported as done.
func TaskOutcome(task store.Manifest) string {
	outcome := ""
	switch {
	case task.ExternalCompletion != nil:
		outcome = task.ExternalCompletion.Result
	case task.Lifecycle == "finished":
		outcome = task.Condition
	case !TaskTerminal(task) && task.Disposition != "terminal":
		return NeedOpen
	}
	if outcome == NeedSucceeded || outcome == NeedFailed {
		return outcome
	}
	return NeedUnverified
}

// StalledRow is one reason one non-terminal task may have stopped.
type StalledRow struct {
	TaskID       string `json:"task_id"`
	Kind         string `json:"kind"`
	Detail       string `json:"detail"`
	LastActivity string `json:"last_activity"`
	Action       string `json:"action"`
}

type StalledReport struct {
	Checked    int          `json:"checked"`
	Total      int          `json:"total"`
	Unreadable []string     `json:"unreadable,omitempty"`
	Stalled    []StalledRow `json:"stalled"`
}

// StalledSnapshot is the cached state of one task plus the facts the stalled
// rules need beyond a check snapshot.
type StalledSnapshot struct {
	Snapshot
	// LastActivity is the newest recorded task or execution event.
	LastActivity time.Time
	// NeedOutcome classifies a linked task with TaskOutcome. A task with no
	// record is NeedMissing; one that cannot be read is NeedOpen.
	NeedOutcome func(id string) string
}

type StalledOptions struct {
	Now  time.Time
	Idle time.Duration
}

// Stalled lists non-terminal work that may have stopped. Like Check, it never
// mutates records or live systems, and no row is evidence of completion.
func Stalled(snapshots []StalledSnapshot, runner Runner, options StalledOptions) StalledReport {
	ordered := append([]StalledSnapshot(nil), snapshots...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].TaskID < ordered[j].TaskID })
	report := StalledReport{Stalled: []StalledRow{}}
	for _, snapshot := range ordered {
		if snapshot.Unreadable {
			report.Unreadable = append(report.Unreadable, snapshot.TaskID)
			continue
		}
		if TaskTerminal(snapshot.Task) || snapshot.Task.Disposition == "terminal" {
			continue
		}
		report.Checked++
		report.Stalled = append(report.Stalled, stalledRows(snapshot, runner, options)...)
	}
	report.Total = len(report.Stalled)
	return report
}

func stalledRows(snapshot StalledSnapshot, runner Runner, options StalledOptions) []StalledRow {
	last := ""
	if !snapshot.LastActivity.IsZero() {
		last = snapshot.LastActivity.UTC().Format(time.RFC3339)
	}
	row := func(kind, detail, action string) StalledRow {
		return StalledRow{TaskID: snapshot.TaskID, Kind: kind, Detail: detail, LastActivity: last, Action: action}
	}
	var rows []StalledRow
	executions := append([]store.Execution(nil), snapshot.Executions...)
	sort.Slice(executions, func(i, j int) bool { return executions[i].ID < executions[j].ID })
	open, live := 0, 0
	for _, execution := range executions {
		if ExecutionClosed(execution) {
			continue
		}
		open++
		// A recorded end outranks the terminal probe: the terminal may run another
		// program's agent by now, or the execution may be bound to no terminal.
		if end, ended := SessionEnd(execution); ended {
			detail := execution.ID + " agent session ended " + end.ObservedAt.UTC().Format(time.RFC3339)
			if end.Detail != "" {
				detail += " (" + end.Detail + ")"
			}
			rows = append(rows, row(StalledSessionEnded, detail, "Resume that session, or verify it ended and close its execution"))
			continue
		}
		kind, code := probeStalledExecution(execution, runner)
		switch kind {
		case "":
			if code == "live" {
				live++
			}
		case StalledExecutionGone:
			rows = append(rows, row(kind, execution.ID+" "+code, "Verify the attempt ended and recover its work, then close or replace the execution"))
		case StalledAgentNotRunning:
			rows = append(rows, row(kind, execution.ID+" "+code, "Inspect the terminal; resume the agent or close its execution"))
		}
	}
	// A live agent does not cover for its watcher, so these precede the live check.
	if snapshot.Task.Metadata != nil {
		for _, detail := range deadWatchers(*snapshot.Task.Metadata) {
			rows = append(rows, row(StalledWatcherDead, detail, "Check whether the wait is over; restart the watcher, or close the wait by setting this metadata key to closed"))
		}
	}
	// Deferred work is parked on purpose: only a dead attempt or watcher is worth a row.
	if snapshot.Task.Disposition == "deferred" {
		return rows
	}
	if snapshot.Task.Condition == "active" && len(executions) > 0 && open == 0 {
		rows = append(rows, row(StalledNoOpenExecution, "task is active with every execution closed", "Resume with a new execution or finish the task against its contract"))
	}
	if live > 0 {
		return rows
	}
	if needs := snapshot.Task.Needs; needs != nil && len(*needs) > 0 && snapshot.NeedOutcome != nil {
		grouped := map[string][]string{}
		for _, id := range *needs {
			outcome := snapshot.NeedOutcome(id)
			grouped[outcome] = append(grouped[outcome], id)
		}
		// Work that can no longer succeed as recorded is reported at once;
		// success only when nothing is left.
		var unknown []string
		if ids := grouped[NeedUnverified]; len(ids) > 0 {
			unknown = append(unknown, "needed work ended without a recorded success: "+strings.Join(ids, " "))
		}
		if ids := grouped[NeedMissing]; len(ids) > 0 {
			unknown = append(unknown, "needed work has no task record: "+strings.Join(ids, " "))
		}
		switch {
		case len(grouped[NeedFailed]) > 0:
			rows = append(rows, row(StalledWaitFailed, "needed work failed: "+strings.Join(grouped[NeedFailed], " "), "Not ready to start: read how the needed work failed, then replace it, replan, or close this task"))
		case len(unknown) > 0:
			rows = append(rows, row(StalledWaitUnverified, strings.Join(unknown, "; "), "Not known to be ready: verify how the needed work ended before starting this task"))
		case len(grouped[NeedOpen]) > 0:
		default:
			rows = append(rows, row(StalledWaitCleared, "needs "+strings.Join(*needs, " ")+", all succeeded", "Start or resume this task, or close it"))
		}
	}
	if len(rows) == 0 && !snapshot.LastActivity.IsZero() && options.Now.Sub(snapshot.LastActivity) >= options.Idle {
		detail := "no recorded activity for " + idleFor(options.Now.Sub(snapshot.LastActivity))
		if open > 0 {
			detail += "; open execution not confirmed live"
		}
		rows = append(rows, row(StalledIdle, detail, "Ask the owner for a next action, defer the task, or close it"))
	}
	return rows
}

func idleFor(age time.Duration) string {
	if age >= 48*time.Hour {
		return strconv.Itoa(int(age/(24*time.Hour))) + "d"
	}
	return age.Truncate(time.Hour).String()
}

// probeStalledExecution returns a stalled kind for positive evidence that an
// open execution stopped, and the terminal finding code. It goes one step
// further than Check in two cases Check leaves unknown: tmux answering that no
// server is running, and hc answering that the terminal does not exist.
func probeStalledExecution(execution store.Execution, runner Runner) (kind, code string) {
	ctx, cancel := context.WithTimeout(context.Background(), resourceTimeout)
	defer cancel()
	recorder := &errorRecorder{Runner: runner}
	var result Finding
	if execution.HC != nil && execution.TmuxPane == "" {
		result = checkHC(ctx, recorder, execution)
	} else {
		result = checkTmux(ctx, recorder, execution)
	}
	switch result.Code {
	case "no_live_pane", "pane_reused", "hc_terminal_reused", "hc_terminal_ended":
		return StalledExecutionGone, result.Code
	case "foreground_changed", "agent_done":
		return StalledAgentNotRunning, result.Code
	case "tmux_unavailable":
		if noTmuxServer(recorder.stderr) {
			return StalledExecutionGone, "no_tmux_server"
		}
	case "hc_unavailable":
		if hcNotFound(recorder.stderr) {
			return StalledExecutionGone, "hc_terminal_not_found"
		}
	}
	return "", result.Code
}

// errorRecorder keeps a failed command's stderr for classification. The text
// is matched against known answers and never copied into output.
type errorRecorder struct {
	Runner
	stderr string
}

func (r *errorRecorder) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	output, err := r.Runner.Run(ctx, name, args...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		r.stderr = string(exit.Stderr)
	}
	return output, err
}

func noTmuxServer(stderr string) bool {
	text := strings.TrimSpace(stderr)
	return strings.HasPrefix(text, "no server running on ") ||
		strings.HasPrefix(text, "error connecting to ") && strings.HasSuffix(text, "(No such file or directory)")
}

func hcNotFound(stderr string) bool {
	var raw struct {
		Error struct {
			Kind string `json:"kind"`
		} `json:"error"`
	}
	return json.Unmarshal([]byte(stderr), &raw) == nil && raw.Error.Kind == "not_found"
}
