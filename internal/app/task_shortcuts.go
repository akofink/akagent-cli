package app

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/akofink/akagent-cli/internal/derived"
	"github.com/akofink/akagent-cli/internal/lifecycle"
	"github.com/akofink/akagent-cli/internal/store"
)

const beginUsage = "Usage: akagent task begin <task-id> --title <title> --execution-id <id> --command <label> [--host <hostname>] [--tmux-pane <pane>] [--takeover-from <execution-id>]"
const deliverUsage = "Usage: akagent task deliver <task-id> <execution-id> --contract <name> --result <succeeded|failed> --summary <text> <--verified|--dry-run>"

type deliverHelpView struct {
	Usage string   `json:"usage"`
	Notes []string `json:"notes"`
}

var deliverHelp = deliverHelpView{
	Usage: "akagent task deliver <task-id> <execution-id> --contract <name> --result <succeeded|failed> --summary <text> <--verified|--dry-run>",
	Notes: []string{
		"Delivery is final: it closes the execution, finishes and archives the task, and runs registered cleanup steps. A delivered task cannot be reopened or given another result.",
		"--contract is free text naming what was verified, such as implementation or local_publication; any non-empty single line is accepted, so a placeholder is recorded as the real contract.",
		"--result is succeeded or failed.",
		"--dry-run checks the call against the task and writes nothing; --verified is not needed with it.",
	},
}

type deliverDryRunView struct {
	DryRun deliverDryRun `json:"dry_run"`
}

type deliverDryRun struct {
	Task      string `json:"task"`
	Execution string `json:"execution"`
	Contract  string `json:"contract"`
	Result    string `json:"result"`
	Summary   string `json:"summary"`
	Next      string `json:"next"`
}

func shortcutOptions(args []string, allowed map[string]bool) (map[string]string, bool) {
	values := map[string]string{}
	for len(args) > 0 {
		flag := args[0]
		if !allowed[flag] || values[flag] != "" {
			return nil, false
		}
		if flag == "--verified" || flag == "--dry-run" || flag == "--apply" || flag == "--verified-ended" {
			values[flag] = "true"
			args = args[1:]
			continue
		}
		if len(args) < 2 || args[1] == "" {
			return nil, false
		}
		values[flag] = args[1]
		args = args[2:]
	}
	return values, true
}

func taskBegin(args []string, stdout io.Writer, state *store.Store, manager *lifecycle.Manager) int {
	if len(args) < 2 {
		return writeError(stdout, "usage", beginUsage, false, "Provide stable task and execution identities")
	}
	values, ok := shortcutOptions(args[1:], map[string]bool{"--title": true, "--execution-id": true, "--command": true, "--host": true, "--tmux-pane": true, "--takeover-from": true})
	if !ok || values["--title"] == "" || values["--execution-id"] == "" || values["--command"] == "" {
		return writeError(stdout, "usage", beginUsage, false, "Provide title, execution ID, and a non-secret command label")
	}
	host, pane := values["--host"], values["--tmux-pane"]
	if host == "" {
		host, _ = os.Hostname()
	}
	if pane == "" {
		pane = os.Getenv("TMUX_PANE")
	}
	if !validExecutionBinding(host, pane) {
		return writeError(stdout, "usage", beginUsage, false, "Provide a valid hostname and tmux pane ID")
	}
	id := args[0]
	manifest, err := beginTask(manager, id, values["--title"])
	if err != nil {
		return lifecycleError(stdout, err)
	}
	if derived.TaskTerminal(manifest) {
		return writeError(stdout, "conflict", "Cannot begin a terminal task", false, "Inspect the task and create a new task for new work")
	}
	execution, created, err := manager.BeginExecution(id, lifecycle.ExecutionRequest{ID: values["--execution-id"], Target: "external", Command: values["--command"], Host: host, TmuxPane: pane, TmuxServer: bindTmuxServer(host, pane), HC: bindHC(host, pane, values["--execution-id"])}, values["--takeover-from"])
	if err != nil {
		return lifecycleError(stdout, err)
	}
	if derived.ExecutionClosed(execution) {
		return writeError(stdout, "conflict", "Cannot begin a closed execution", false, "Create a successor execution for new work")
	}
	if !created {
		if successor, err := handoffSuccessor(manager, id, execution); err != nil {
			return lifecycleError(stdout, err)
		} else if successor != "" {
			return writeError(stdout, "conflict", fmt.Sprintf("Execution %s is handed off and execution %s of task %s is open; beginning %s again would remove the handed off marker that the handoff needs", execution.ID, successor, id, execution.ID), false,
				fmt.Sprintf("The successor runs `akagent task execution handoff %[1]s %[2]s --successor-execution %[3]s`. If the handoff is abandoned and %[2]s is yours to resume, publish `akagent task execution publish %[1]s %[2]s --condition active` first", id, execution.ID, successor))
		}
	}
	// Only a caller that binds itself owns the execution with its own session.
	// The record is best effort: an attempt without one only misses the note
	// that its session ended.
	if values["--host"] == "" && values["--tmux-pane"] == "" {
		if reference, ok := callerSession(); ok {
			_ = manager.BeginSession(id, execution.ID, reference.Tool, reference.SessionID)
		}
	}
	// Activating a record drops its reason and activity, so keep them first.
	var replaced []replacedView
	for _, record := range []replacedView{
		{Record: "task", Condition: manifest.Condition, Reason: manifest.Reason, Activity: manifest.Activity},
		{Record: "execution:" + execution.ID, Condition: execution.Condition, Reason: execution.Reason, Activity: execution.Activity},
	} {
		if record.Condition == "active" || record.Reason == "" && record.Activity == "" {
			continue
		}
		if err := recordReplaced(state, id, record); err != nil {
			return lifecycleError(stdout, err)
		}
		replaced = append(replaced, record)
	}
	if manifest.Condition != "active" {
		if _, err := manager.PublishRecord(id, "active", "", ""); err != nil {
			return lifecycleError(stdout, err)
		}
	}
	if execution.Condition != "active" {
		if _, err := manager.PublishExecutionRecord(id, execution.ID, "active", "", ""); err != nil {
			return lifecycleError(stdout, err)
		}
	}
	current, err := manager.Inspect(id)
	if err != nil {
		return lifecycleError(stdout, err)
	}
	detail, err := taskDetail(manager, id, current)
	if err != nil {
		return lifecycleError(stdout, err)
	}
	detail.Replaced = replaced
	return write(stdout, detail)
}

// replacedOperation marks the task event that keeps what begin overwrote.
const replacedOperation = "replaced"

type replacedView struct {
	Record    string `json:"record"`
	Condition string `json:"condition"`
	Reason    string `json:"reason"`
	Activity  string `json:"activity"`
}

func recordReplaced(state *store.Store, taskID string, record replacedView) error {
	detail, err := json.Marshal(record)
	if err != nil {
		return err
	}
	_, err = state.AppendEvent(taskID, store.Event{Operation: replacedOperation, Outcome: record.Condition, Detail: string(detail)})
	return err
}

// handoffSuccessor names an open execution that may still need the handed off
// marker of execution, or "" when there is none or execution carries no marker.
func handoffSuccessor(manager *lifecycle.Manager, taskID string, execution store.Execution) (string, error) {
	handedOff := func(e store.Execution) bool { return e.Condition == "waiting" && e.Activity == "handed off" }
	if !handedOff(execution) {
		return "", nil
	}
	others, err := manager.ListExecutions(taskID)
	if err != nil {
		return "", err
	}
	for _, other := range others {
		if other.ID != execution.ID && !derived.ExecutionClosed(other) && !handedOff(other) {
			return other.ID, nil
		}
	}
	return "", nil
}

// beginTask adopts the managed task already recorded under id and title,
// whatever links, metadata, or repository facts it was created with, so a task
// queued ahead of its attempt can begin. Otherwise it creates the task, which
// also reports a different title as a conflict.
func beginTask(manager *lifecycle.Manager, id, title string) (store.Manifest, error) {
	if existing, err := manager.Inspect(id); err == nil && existing.Title == title && existing.Provenance != store.ProvenanceExternal {
		return existing, nil
	}
	created, err := manager.CreateRecord(lifecycle.CreateRequest{ID: id, Title: title})
	return created.Manifest, err
}

func taskDeliver(args []string, stdout io.Writer, state *store.Store, manager *lifecycle.Manager) int {
	if len(args) < 3 {
		return writeError(stdout, "usage", deliverUsage, false, "Verify delivery independently before declaring completion")
	}
	values, ok := shortcutOptions(args[2:], map[string]bool{"--contract": true, "--result": true, "--summary": true, "--verified": true, "--dry-run": true})
	dryRun := values["--dry-run"] == "true"
	if !ok || values["--contract"] == "" || values["--summary"] == "" || values["--verified"] != "true" && !dryRun || values["--result"] != "succeeded" && values["--result"] != "failed" {
		return writeError(stdout, "usage", deliverUsage, false, "Name the verified delivery contract and result; missing panes are not verification. Delivery is final: check a call with --dry-run, or read `akagent task deliver --help`")
	}
	id, executionID := args[0], args[1]
	manifest, err := manager.Inspect(id)
	if err != nil {
		return lifecycleError(stdout, err)
	}
	switch {
	case manifest.Provenance == store.ProvenanceExternal:
		return writeError(stdout, "conflict", "Task "+id+" has external provenance and is not a managed delivery candidate", false, "Complete it through its owning caller with `akagent task external finish`")
	case manifest.Lifecycle == "stopped":
		return writeError(stdout, "conflict", "Task "+id+" is a stopped legacy task and is not a managed delivery candidate", false, "Inspect the task; record any new work as a new task")
	case manifest.ExternalCompletion != nil:
		return writeError(stdout, "conflict", "Task "+id+" already has an external completion and is not a managed delivery candidate", false, "Inspect the existing completion with `akagent task inspect "+id+"`")
	}
	executions, err := manager.ListExecutions(id)
	if err != nil {
		return lifecycleError(stdout, err)
	}
	var selected *store.Execution
	for i := range executions {
		if executions[i].ID == executionID {
			selected = &executions[i]
		} else if !derived.ExecutionClosed(executions[i]) {
			other := executions[i]
			return writeError(stdout, "conflict", fmt.Sprintf("Another execution %s of task %s is still open (condition %s)", other.ID, id, conditionLabel(other.Condition)), false,
				fmt.Sprintf("Deliver only after every other attempt is closed: independently verify %s ended, then close it with `akagent task execution finish %s %s --caller-id <id> --operation-id <id> --expected-revision %d --contract <name> --result <result>`, or with `akagent task execution handoff` when it handed off to this attempt", other.ID, id, other.ID, other.Revision))
		}
	}
	if selected == nil {
		return writeError(stdout, "conflict", fmt.Sprintf("Execution %s is not an execution of task %s", executionID, id), false, "List the task's executions with `akagent task execution list "+id+"` and deliver the attempt you own")
	}
	if selected.Provenance == store.ProvenanceExternal {
		return writeError(stdout, "conflict", fmt.Sprintf("Execution %s has external provenance; deliver completes only a managed attempt", executionID), false, "Close it through its owning caller with `akagent task execution finish`")
	}
	if derived.ExecutionClosed(*selected) && !priorDeliverCompletion(*selected, values["--contract"], values["--result"]) {
		return writeError(stdout, "conflict", fmt.Sprintf("Execution %s is already closed (%s); deliver completes only an open attempt", executionID, store.ClosedExecutionDetail(*selected)), false,
			fmt.Sprintf("When every attempt of task %s is closed, independently verify the outcome, record it with `akagent task finish %s <succeeded|failed> <summary>`, then run `akagent task archive %s`", id, id, id))
	}
	if manifest.Lifecycle == "finished" && (manifest.Result != values["--summary"] || manifest.Condition != values["--result"] && manifest.Condition != "none") {
		return writeError(stdout, "conflict", "Task result differs from delivery", false, "Inspect the existing completion")
	}
	if dryRun {
		if err := store.ValidateCompletion(values["--contract"], values["--result"], "agent"); err != nil {
			return lifecycleError(stdout, err)
		}
		return write(stdout, deliverDryRunView{DryRun: deliverDryRun{Task: id, Execution: executionID, Contract: values["--contract"], Result: values["--result"], Summary: values["--summary"],
			Next: "Nothing was written. Delivery is final; after verifying the outcome, run the same command with --verified in place of --dry-run"}})
	}
	if _, err := manager.CompleteExternalExecution(id, executionID, "agent", "deliver", values["--contract"], values["--result"], selected.Revision); err != nil {
		return lifecycleError(stdout, err)
	}
	if _, err := manager.FinishRecord(id, values["--result"], values["--summary"]); err != nil {
		return lifecycleError(stdout, err)
	}
	if _, err := manager.ArchiveRecord(id, "", ""); err != nil {
		return lifecycleError(stdout, err)
	}
	current, err := manager.Inspect(id)
	if err != nil {
		return lifecycleError(stdout, err)
	}
	detail, err := taskDetail(manager, id, current)
	if err != nil {
		return lifecycleError(stdout, err)
	}
	detail.Cleanup = closeTaskCleanup(state, manager, id)
	return write(stdout, detail)
}

// priorDeliverCompletion reports whether a closed execution carries the same
// completion an earlier deliver would have declared, so a retry stays
// idempotent instead of being refused as closed.
func priorDeliverCompletion(execution store.Execution, contract, result string) bool {
	completion := execution.ExternalCompletion
	return execution.HandoffDisposition == nil && completion != nil && completion.CallerID == "agent" && completion.Contract == contract && completion.Result == result
}

func conditionLabel(condition string) string {
	if condition == "" {
		return "unset"
	}
	return condition
}
