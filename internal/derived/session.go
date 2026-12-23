package derived

import "github.com/akofink/akagent-cli/internal/store"

// Process states of the session observations on a managed execution. They say
// that the agent session working on the attempt ended or came back, never how
// the work turned out.
const (
	SessionEnded   = "session_ended"
	SessionResumed = "session_resumed"
)

// SessionEnd returns the observation that the execution's agent session ended,
// when no later observation says it was resumed.
func SessionEnd(execution store.Execution) (store.ExternalObservation, bool) {
	for i := len(execution.ExternalObservations) - 1; i >= 0; i-- {
		switch observation := execution.ExternalObservations[i]; observation.ProcessState {
		case SessionEnded:
			return observation, true
		case SessionResumed:
			return store.ExternalObservation{}, false
		}
	}
	return store.ExternalObservation{}, false
}

// ProbeExecution reports the stalled kind for positive evidence that the
// execution's bound terminal no longer runs it, and whether that terminal was
// positively seen running it.
func ProbeExecution(execution store.Execution, runner Runner) (gone, live bool) {
	kind, code := probeStalledExecution(execution, runner)
	return kind != "", kind == "" && code == "live"
}
