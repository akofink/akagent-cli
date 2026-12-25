package app

import (
	"fmt"
	"os"

	"github.com/akofink/akagent-cli/internal/derived"
	"github.com/akofink/akagent-cli/internal/lifecycle"
	"github.com/akofink/akagent-cli/internal/store"
)

// openManagedExecution returns an open managed execution of the task,
// preferring the caller's own attempt as named by AKAGENT_TASK_ID and
// AKAGENT_EXECUTION_ID. own reports whether the returned attempt is that one.
func openManagedExecution(manager *lifecycle.Manager, taskID string) (open *store.Execution, own bool, err error) {
	executions, err := manager.ListExecutions(taskID)
	if err != nil {
		return nil, false, err
	}
	ownID := ""
	if os.Getenv("AKAGENT_TASK_ID") == taskID {
		ownID = os.Getenv("AKAGENT_EXECUTION_ID")
	}
	for i := range executions {
		if derived.ExecutionClosed(executions[i]) || executions[i].Provenance == store.ProvenanceExternal {
			continue
		}
		if ownID != "" && executions[i].ID == ownID {
			return &executions[i], true, nil
		}
		if open == nil {
			open = &executions[i]
		}
	}
	return open, false, nil
}

func closeExecutionHint(taskID string, execution *store.Execution, manifest store.Manifest) string {
	if manifest.Lifecycle == "finished" && (manifest.Condition == "succeeded" || manifest.Condition == "failed") {
		return fmt.Sprintf("`akagent task deliver %s %s --contract <name> --result %s --summary <the task's recorded result, unchanged> --verified`, which also archives the task", taskID, execution.ID, manifest.Condition)
	}
	return fmt.Sprintf("`akagent task execution finish %s %s --caller-id <id> --operation-id <id> --expected-revision %d --contract <name> --result <succeeded|failed>`", taskID, execution.ID, execution.Revision)
}

// finishWarning names an execution that a finish left open. Finish stays
// allowed: a parent may record a child's outcome without owning its attempt.
func finishWarning(manager *lifecycle.Manager, taskID string, manifest store.Manifest) string {
	open, own, err := openManagedExecution(manager, taskID)
	if err != nil || open == nil {
		return ""
	}
	if own {
		return fmt.Sprintf("Your execution %s is still open; finishing the task does not close it. Close it now with %s", open.ID, closeExecutionHint(taskID, open, manifest))
	}
	return fmt.Sprintf("Execution %s is still open; finishing the task does not close it. Its owner closes it, or close it after independently verifying it ended, with %s", open.ID, closeExecutionHint(taskID, open, manifest))
}

// resultWarning tells a caller that closed a managed attempt with a result no
// automatic closeout will match. The completion is already recorded.
func resultWarning(execution store.Execution, result string) string {
	if execution.Provenance == store.ProvenanceExternal || result == "succeeded" || result == "failed" {
		return ""
	}
	return fmt.Sprintf("Execution %s is closed with a result that is neither `succeeded` nor `failed`, so automatic closeout cannot match it and will not clean up this attempt. Tell whoever launched it, or clean up what is verified finished yourself without asking the operator; next time pass `--result succeeded` or `--result failed` and put the description elsewhere", execution.ID)
}

// refuseArchiveOverOwnExecution stops an agent from archiving its task and
// leaving its own attempt recorded as active. Other callers are unaffected.
func refuseArchiveOverOwnExecution(manager *lifecycle.Manager, taskID string) error {
	manifest, err := manager.Inspect(taskID)
	if err != nil {
		return err
	}
	if manifest.ArchiveState == "complete" || (manifest.Lifecycle != "finished" && manifest.Lifecycle != "stopped") {
		return nil
	}
	open, own, err := openManagedExecution(manager, taskID)
	if err != nil || !own {
		return err
	}
	return &store.Error{
		Kind:     store.KindConflict,
		Message:  fmt.Sprintf("Your execution %s of task %s is still open (condition %s); archiving would leave it open", open.ID, taskID, conditionLabel(open.Condition)),
		Recovery: "Close it first with " + closeExecutionHint(taskID, open, manifest),
	}
}
