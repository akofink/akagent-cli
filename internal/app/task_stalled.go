package app

import (
	"io"
	"time"

	"github.com/akofink/akagent-cli/internal/derived"
	"github.com/akofink/akagent-cli/internal/lifecycle"
	"github.com/akofink/akagent-cli/internal/store"
)

const taskStalledUsage = "Usage: akagent task stalled [--idle <duration>] [--format <toon|json>]"

const defaultStalledIdle = 72 * time.Hour

func taskStalledCommand(args []string, stdout io.Writer, state *store.Store, manager *lifecycle.Manager) int {
	var format string
	idle := time.Duration(0)
	for len(args) > 0 {
		if len(args) < 2 {
			return writeError(stdout, "usage", taskStalledUsage, false, "Run without flags for the default list")
		}
		switch {
		case args[0] == "--format" && format == "" && (args[1] == "toon" || args[1] == "json"):
			format = args[1]
		case args[0] == "--idle" && idle == 0:
			value, err := time.ParseDuration(args[1])
			if err != nil || value <= 0 {
				return writeError(stdout, "usage", taskStalledUsage, false, "Pass a positive duration such as --idle 24h")
			}
			idle = value
		default:
			return writeError(stdout, "usage", taskStalledUsage, false, "Run without flags for the default list")
		}
		args = args[2:]
	}
	if idle == 0 {
		idle = defaultStalledIdle
	}
	ids, err := state.TaskIDs()
	if err != nil {
		return lifecycleError(stdout, err)
	}
	needOutcome := func(id string) string {
		task, err := manager.Inspect(id)
		if store.IsKind(err, store.KindNotFound) {
			return derived.NeedMissing
		}
		if err != nil {
			return derived.NeedOpen
		}
		return derived.TaskOutcome(task)
	}
	snapshots := make([]derived.StalledSnapshot, 0, len(ids))
	for _, id := range ids {
		snapshot, err := stalledSnapshot(state, manager, id)
		if err != nil {
			snapshot = derived.StalledSnapshot{Snapshot: derived.Snapshot{TaskID: id, Unreadable: true}}
		}
		snapshot.NeedOutcome = needOutcome
		snapshots = append(snapshots, snapshot)
	}
	result := derived.Stalled(snapshots, checkRunner, derived.StalledOptions{Now: time.Now(), Idle: idle})
	if format == "json" {
		return writeJSON(stdout, result)
	}
	return write(stdout, result)
}

func stalledSnapshot(state *store.Store, manager *lifecycle.Manager, taskID string) (derived.StalledSnapshot, error) {
	task, err := manager.Inspect(taskID)
	if err != nil {
		return derived.StalledSnapshot{}, err
	}
	snapshot := derived.StalledSnapshot{Snapshot: derived.Snapshot{TaskID: taskID, Task: task}}
	// Terminal tasks produce no rows, so skip their execution and event reads.
	if derived.TaskTerminal(task) || task.Disposition == "terminal" {
		return snapshot, nil
	}
	snapshot.Executions, err = manager.ListExecutions(taskID)
	if err != nil {
		return derived.StalledSnapshot{}, err
	}
	events, err := state.ReadEvents(taskID)
	if err != nil {
		return derived.StalledSnapshot{}, err
	}
	for _, execution := range snapshot.Executions {
		executionEvents, err := state.ReadExecutionEvents(taskID, execution.ID)
		if err != nil {
			return derived.StalledSnapshot{}, err
		}
		events = append(events, executionEvents...)
	}
	for _, event := range events {
		if event.ObservedAt.After(snapshot.LastActivity) {
			snapshot.LastActivity = event.ObservedAt
		}
	}
	if task.HeartbeatAt.After(snapshot.LastActivity) {
		snapshot.LastActivity = task.HeartbeatAt
	}
	return snapshot, nil
}
