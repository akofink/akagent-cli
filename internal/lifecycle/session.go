package lifecycle

import (
	"errors"
	"slices"

	"github.com/akofink/akagent-cli/internal/derived"
	"github.com/akofink/akagent-cli/internal/store"
)

// maxSessionObservations bounds how many ends and resumes a managed execution
// keeps; the oldest is dropped first.
const maxSessionObservations = 64

const maxSessionReferences = 32

// SessionChange names what one session event did to one execution.
type SessionChange struct {
	TaskID      string `json:"task_id"`
	ExecutionID string `json:"execution_id"`
	Change      string `json:"change"`
}

// SessionEvent is an agent session ending or coming back on this host. It
// applies to the open managed executions that reference the session, plus the
// execution named by TaskID and ExecutionID when the agent was launched with
// one.
type SessionEvent struct {
	Tool, SessionID string
	// PreviousSessionID names the session this one continues in the same
	// process, such as after a context clear.
	PreviousSessionID   string
	Reason              string
	TaskID, ExecutionID string
	Host                string
}

// SessionTerminal answers what only the caller's environment and live
// terminal hosts can.
type SessionTerminal struct {
	// OwnedElsewhere reports that another terminal is running the execution, so
	// the ending session does not own it.
	OwnedElsewhere func(store.Execution) bool
	// Rebind returns the execution bound to the caller's terminal, when the
	// terminal it is recorded in no longer runs it.
	Rebind func(execution store.Execution, ended bool) (store.Execution, bool)
}

var errSessionUnchanged = errors.New("session event changes nothing")

// EndSession records that the session ended. It never closes, finishes, or
// publishes anything: the work may be unfinished and the session resumed.
func (m *Manager) EndSession(event SessionEvent, terminal SessionTerminal) ([]SessionChange, error) {
	observation := store.ExternalObservation{
		Source: event.Tool + " session", ObservedAt: m.now(), HostID: event.Host,
		ProcessState: derived.SessionEnded, Detail: event.Reason,
	}
	return m.eachSessionExecution(event, func(execution *store.Execution) []string {
		// An execution already flagged takes no further reference: the session
		// ending now may be an unrelated one the process switched to.
		if _, ended := derived.SessionEnd(*execution); ended || terminal.OwnedElsewhere(*execution) {
			return nil
		}
		addSessionReference(execution, event)
		appendSessionObservation(execution, observation)
		return []string{"ended"}
	})
}

// ResumeSession clears an end recorded for the session, and follows it to the
// terminal it came back in.
func (m *Manager) ResumeSession(event SessionEvent, terminal SessionTerminal) ([]SessionChange, error) {
	observation := store.ExternalObservation{
		Source: event.Tool + " session", ObservedAt: m.now(), HostID: event.Host,
		ProcessState: derived.SessionResumed,
	}
	return m.eachSessionExecution(event, func(execution *store.Execution) []string {
		var changes []string
		if addSessionReference(execution, event) {
			changes = append(changes, "referenced")
		}
		_, ended := derived.SessionEnd(*execution)
		if rebound, ok := terminal.Rebind(*execution, ended); ok {
			*execution = rebound
			changes = append(changes, "rebound")
		}
		if ended {
			appendSessionObservation(execution, observation)
			changes = append(changes, "resumed")
		}
		return changes
	})
}

// BeginSession records the session that began or re-began an execution. A
// session working on it again clears a recorded end.
func (m *Manager) BeginSession(taskID, executionID, tool, sessionID string) error {
	event := SessionEvent{Tool: tool, SessionID: sessionID}
	change := ""
	_, err := m.Store.UpdateExecution(taskID, executionID, func(execution *store.Execution) error {
		if addSessionReference(execution, event) {
			change = "referenced"
		}
		if _, ended := derived.SessionEnd(*execution); ended {
			appendSessionObservation(execution, store.ExternalObservation{
				Source: tool + " session", ObservedAt: m.now(), HostID: execution.Host, ProcessState: derived.SessionResumed,
			})
			change = "resumed"
		}
		if change == "" {
			return errSessionUnchanged
		}
		return nil
	})
	if errors.Is(err, errSessionUnchanged) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = m.Store.AppendExecutionEvent(taskID, executionID, store.Event{Operation: "session", Outcome: change})
	return err
}

func (m *Manager) eachSessionExecution(event SessionEvent, apply func(*store.Execution) []string) ([]SessionChange, error) {
	if event.Tool == "" || event.SessionID == "" || event.Host == "" {
		return nil, validationError("session tool, session ID, and host are required")
	}
	ids, err := m.Store.TaskIDs()
	if err != nil {
		return nil, err
	}
	changes := []SessionChange{}
	var failures []error
	for _, taskID := range ids {
		// One unreadable record must not stop the event from reaching the rest.
		task, err := m.Inspect(taskID)
		if err != nil || derived.TaskTerminal(task) || task.Disposition == "terminal" || task.Provenance == store.ProvenanceExternal {
			continue
		}
		executions, err := m.ListExecutions(taskID)
		if err != nil {
			continue
		}
		for _, candidate := range executions {
			if !sessionOwns(candidate, event) {
				continue
			}
			var applied []string
			_, err := m.Store.UpdateExecution(taskID, candidate.ID, func(execution *store.Execution) error {
				if !sessionOwns(*execution, event) {
					return errSessionUnchanged
				}
				if applied = apply(execution); len(applied) == 0 {
					return errSessionUnchanged
				}
				return nil
			})
			if errors.Is(err, errSessionUnchanged) {
				continue
			}
			if err != nil {
				failures = append(failures, err)
				continue
			}
			for _, change := range applied {
				changes = append(changes, SessionChange{TaskID: taskID, ExecutionID: candidate.ID, Change: change})
				if _, err := m.Store.AppendExecutionEvent(taskID, candidate.ID, store.Event{Operation: "session", Outcome: change}); err != nil {
					failures = append(failures, err)
				}
			}
		}
	}
	return changes, errors.Join(failures...)
}

// sessionOwns limits an event to open managed executions on this host.
func sessionOwns(execution store.Execution, event SessionEvent) bool {
	if derived.ExecutionClosed(execution) || execution.Provenance == store.ProvenanceExternal || execution.Host != event.Host {
		return false
	}
	if execution.TaskID == event.TaskID && execution.ID == event.ExecutionID {
		return true
	}
	return slices.ContainsFunc(execution.SessionReferences, func(reference store.SessionReference) bool {
		return reference.Tool == event.Tool && (reference.SessionID == event.SessionID ||
			event.PreviousSessionID != "" && reference.SessionID == event.PreviousSessionID)
	})
}

func addSessionReference(execution *store.Execution, event SessionEvent) bool {
	for _, reference := range execution.SessionReferences {
		if reference.Tool == event.Tool && reference.SessionID == event.SessionID {
			return false
		}
	}
	references := append(slices.Clone(execution.SessionReferences), store.SessionReference{Tool: event.Tool, SessionID: event.SessionID})
	execution.SessionReferences = references[max(0, len(references)-maxSessionReferences):]
	return true
}

func appendSessionObservation(execution *store.Execution, observation store.ExternalObservation) {
	observations := append(slices.Clone(execution.ExternalObservations), observation)
	execution.ExternalObservations = observations[max(0, len(observations)-maxSessionObservations):]
}
