package lifecycle

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/akofink/akagent-cli/internal/derived"
	"github.com/akofink/akagent-cli/internal/store"
	"github.com/google/uuid"
)

func (m *Manager) CreateExecution(taskID string, request ExecutionRequest) (store.Execution, bool, error) {
	execution, err := m.executionIntent(taskID, request)
	if err != nil {
		return store.Execution{}, false, err
	}
	manifest, err := m.Inspect(taskID)
	if err != nil {
		return store.Execution{}, false, err
	}
	if manifest.Provenance == store.ProvenanceExternal {
		return store.Execution{}, false, externalRecordOperationError("task", taskID)
	}
	return m.createExecution(manifest, execution, nil)
}

// BeginExecution adopts a matching task or records its intent after checking
// that the first attempt is admissible. Existing tasks use the normal
// per-task admission check for new attempts.
func (m *Manager) BeginExecution(taskID, title string, request ExecutionRequest, takeoverFrom string) (store.Manifest, store.Execution, bool, error) {
	execution, err := m.executionIntent(taskID, request)
	if err != nil {
		return store.Manifest{}, store.Execution{}, false, err
	}
	manifest, err := m.Inspect(taskID)
	if store.IsKind(err, store.KindNotFound) {
		if err := execution.Validate(); err != nil {
			return store.Manifest{}, store.Execution{}, false, err
		}
		if err := admitAttempt(taskID, nil, takeoverFrom); err != nil {
			return store.Manifest{}, store.Execution{}, false, err
		}
		created, err := m.CreateRecord(CreateRequest{ID: taskID, Title: title})
		if err != nil {
			return store.Manifest{}, store.Execution{}, false, err
		}
		manifest = created.Manifest
	} else if err != nil {
		return store.Manifest{}, store.Execution{}, false, err
	}
	if manifest.Title != title {
		return store.Manifest{}, store.Execution{}, false, &store.Error{Kind: store.KindConflict, Message: "task inputs conflict with the existing task"}
	}
	if manifest.Provenance == store.ProvenanceExternal {
		return store.Manifest{}, store.Execution{}, false, externalRecordOperationError("task", taskID)
	}
	if derived.TaskTerminal(manifest) {
		return store.Manifest{}, store.Execution{}, false, &store.Error{Kind: store.KindConflict, Message: "Cannot begin a terminal task", Recovery: "Inspect the task and create a new task for new work"}
	}
	current, created, err := m.createExecution(manifest, execution, func(others []store.Execution) error {
		return admitAttempt(taskID, others, takeoverFrom)
	})
	return manifest, current, created, err
}

func admitAttempt(taskID string, others []store.Execution, takeoverFrom string) error {
	found := takeoverFrom == ""
	var open []string
	for _, other := range others {
		switch {
		case other.ID == takeoverFrom:
			found = true
		case derived.ExecutionClosed(other), other.Condition == "waiting" && other.Activity == "handed off":
		default:
			open = append(open, other.ID)
		}
	}
	if !found {
		return &store.Error{Kind: store.KindConflict,
			Message:  fmt.Sprintf("--takeover-from %s is not an execution of task %s", takeoverFrom, taskID),
			Recovery: fmt.Sprintf("Run `akagent task execution list %s` and name the attempt being replaced", taskID)}
	}
	if len(open) == 0 {
		return nil
	}
	return &store.Error{Kind: store.KindConflict,
		Message: fmt.Sprintf("task %s already has an open execution: %s", taskID, strings.Join(open, ", ")),
		Recovery: fmt.Sprintf("Do not start a second attempt on another agent's work. To hand off, %[2]s publishes `akagent task execution publish %[1]s %[2]s --condition waiting --activity 'handed off'` before the successor begins. To replace it, confirm you have authority and repeat this command with `--takeover-from %[2]s`. If it has ended, verify that and close it with `akagent task execution finish %[1]s %[2]s`",
			taskID, open[0])}
}

func (m *Manager) executionIntent(taskID string, request ExecutionRequest) (store.Execution, error) {
	if taskID == "" || request.Target == "" {
		return store.Execution{}, validationError("task ID and execution target are required")
	}
	if request.ID == "" {
		id, err := uuid.NewV7()
		if err != nil {
			return store.Execution{}, errors.New("failed to generate an execution ID")
		}
		request.ID = id.String()
	}
	if request.Label == "" {
		request.Label = request.Target
	}
	if strings.ContainsAny(request.Label, "\r\n") || strings.TrimSpace(request.Label) == "" {
		return store.Execution{}, validationError("execution label must be a non-empty single line")
	}
	return store.Execution{
		ID: request.ID, TaskID: taskID, Label: request.Label, Target: request.Target,
		Command: request.Command, Arguments: append([]string(nil), request.Arguments...),
		Requirements: strings.Join(unique(request.Requirements), ","), ResourceID: request.ResourceID,
		WorkingDirectory: request.WorkingDirectory, Host: request.Host, TmuxPane: request.TmuxPane, TmuxServer: request.TmuxServer, HC: request.HC,
		Lifecycle: "created", Condition: "none", HeartbeatAt: m.now(),
	}, nil
}

func (m *Manager) createExecution(manifest store.Manifest, execution store.Execution, admit func([]store.Execution) error) (store.Execution, bool, error) {
	taskID := execution.TaskID
	created, existing, err := m.Store.CreateExecution(taskID, execution, admit)
	if err != nil {
		return store.Execution{}, false, err
	}
	if created || !slices.Contains(strings.Split(manifest.ExecutionIDs, ","), execution.ID) {
		if _, err := m.Store.UpdateManifest(taskID, func(task *store.Manifest) error {
			task.ExecutionIDs = appendResourceID(task.ExecutionIDs, execution.ID)
			return nil
		}); err != nil {
			return store.Execution{}, false, err
		}
	}
	if created {
		if _, err := m.Store.AppendExecutionEvent(taskID, execution.ID, store.Event{Operation: "create", Outcome: "intent"}); err != nil {
			return store.Execution{}, false, err
		}
	}
	return existing, created, nil
}

func (m *Manager) ListExecutions(taskID string) ([]store.Execution, error) {
	manifest, err := m.Inspect(taskID)
	if err != nil {
		return nil, err
	}
	if manifest.ExecutionIDs == "" {
		return []store.Execution{}, nil
	}
	ids := unique(strings.Split(manifest.ExecutionIDs, ","))
	executions := make([]store.Execution, 0, len(ids))
	for _, id := range ids {
		execution, err := m.Store.ReadExecution(taskID, id)
		if err != nil {
			return nil, err
		}
		executions = append(executions, execution)
	}
	return executions, nil
}

func (m *Manager) InspectExecution(taskID, executionID string) (store.Execution, error) {
	executions, err := m.ListExecutions(taskID)
	if err != nil {
		return store.Execution{}, err
	}
	if executionID == "" {
		if len(executions) != 1 {
			return store.Execution{}, validationError("execution ID is required when a task has multiple executions")
		}
		return executions[0], nil
	}
	for _, execution := range executions {
		if execution.ID == executionID {
			return execution, nil
		}
	}
	return store.Execution{}, &store.Error{Kind: store.KindNotFound, Message: fmt.Sprintf("execution %s not found", executionID)}
}

func (m *Manager) AddExecutionSessionReference(taskID, executionID string, reference store.SessionReference) (store.Execution, error) {
	if reference.Tool == "" || reference.SessionID == "" {
		return store.Execution{}, validationError("session tool and ID are required")
	}
	changed := false
	execution, err := m.Store.UpdateExecution(taskID, executionID, func(execution *store.Execution) error {
		for _, existing := range execution.SessionReferences {
			if existing == reference {
				return nil
			}
		}
		execution.SessionReferences = append(execution.SessionReferences, reference)
		changed = true
		return nil
	})
	if err != nil {
		return store.Execution{}, err
	}
	if changed {
		if _, err := m.Store.AppendExecutionEvent(taskID, executionID, store.Event{Operation: "session_reference", Outcome: "recorded"}); err != nil {
			return store.Execution{}, err
		}
	}
	return execution, nil
}

func (m *Manager) RecordExecutionSessionReference(taskID, executionID string, reference store.SessionReference) (store.Execution, error) {
	return m.AddExecutionSessionReference(taskID, executionID, reference)
}

func (m *Manager) PublishExecution(taskID, executionID, condition, reason, activity string) (store.Execution, error) {
	return m.PublishExecutionRecord(taskID, executionID, condition, reason, activity)
}
