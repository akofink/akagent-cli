package store

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Cleanup step states. A failed step is tried again by the next run.
const (
	CleanupPending = "pending"
	CleanupDone    = "done"
	CleanupFailed  = "failed"
)

const (
	cleanupSchemaVersion = 1
	maxCleanupSteps      = 64
	maxCleanupArgs       = 64
	maxCleanupArgBytes   = 4096
)

// CleanupStep is one caller-registered action to run when a task closes. It
// is either an argument vector run without a shell in Dir, or a SIGTERM to PID
// guarded by the process start time recorded at registration.
type CleanupStep struct {
	ID           int      `json:"id"`
	Argv         []string `json:"argv,omitempty"`
	Dir          string   `json:"dir,omitempty"`
	PID          int      `json:"pid,omitempty"`
	ProcessStart string   `json:"process_start,omitempty"`
	Host         string   `json:"host"`
	State        string   `json:"state"`
	Detail       string   `json:"detail,omitempty"`
}

type cleanupFile struct {
	SchemaVersion int           `json:"schema_version"`
	Steps         []CleanupStep `json:"steps"`
}

func (s *Store) cleanupPath(taskID string) string {
	return filepath.Join(s.taskDir(taskID), "cleanup.json")
}

func (s *Store) readCleanupLocked(taskID string) ([]CleanupStep, error) {
	path := s.cleanupPath(taskID)
	data, err := s.readOwnedFile(path)
	if IsKind(err, KindNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var file cleanupFile
	if err := json.Unmarshal(data, &file); err != nil || file.SchemaVersion != cleanupSchemaVersion {
		return nil, newError(KindInternal, fmt.Sprintf("Cleanup steps at %s are malformed", path), "Inspect the file and repair or remove it")
	}
	return file.Steps, nil
}

func (s *Store) writeCleanupLocked(taskID string, steps []CleanupStep) error {
	data, err := json.MarshalIndent(cleanupFile{SchemaVersion: cleanupSchemaVersion, Steps: steps}, "", "  ")
	if err != nil {
		return internalError("encode cleanup steps", "Retry the operation")
	}
	return s.atomicallyWrite(s.cleanupPath(taskID), append(data, '\n'))
}

// CleanupSteps returns a task's registered steps in registration order.
func (s *Store) CleanupSteps(taskID string) ([]CleanupStep, error) {
	if _, err := s.ReadManifest(taskID); err != nil {
		return nil, err
	}
	var steps []CleanupStep
	err := s.WithLock(taskID, func() (err error) {
		steps, err = s.readCleanupLocked(taskID)
		return err
	})
	return steps, err
}

// AddCleanupStep registers a pending step on an open task. Registering a step
// that is already pending or failed returns the existing one.
func (s *Store) AddCleanupStep(taskID string, step CleanupStep) (CleanupStep, error) {
	if len(step.Argv) > maxCleanupArgs {
		return CleanupStep{}, newError(KindUsage, "Cleanup command has too many arguments", "Put the steps in a script and register the script")
	}
	for _, argument := range step.Argv {
		if len(argument) > maxCleanupArgBytes {
			return CleanupStep{}, newError(KindUsage, "Cleanup command argument is too long", "Put the steps in a script and register the script")
		}
	}
	if credentialText.MatchString(strings.Join(step.Argv, " ")) {
		return CleanupStep{}, newError(KindUsage, "Cleanup command looks like it holds a credential", "Keep credential values out of akagent; let the command read them itself")
	}
	var result CleanupStep
	err := s.WithLock(taskID, func() error {
		envelope, err := s.ReadManifest(taskID)
		if err != nil {
			return err
		}
		manifest, err := envelope.DecodeManifest()
		if err != nil {
			return err
		}
		if manifest.Lifecycle == "finished" || manifest.Lifecycle == "stopped" || manifest.ExternalCompletion != nil {
			return newError(KindConflict, fmt.Sprintf("Task %s is already closed, so nothing would run the step", taskID), "Run the cleanup now instead")
		}
		steps, err := s.readCleanupLocked(taskID)
		if err != nil {
			return err
		}
		next := 1
		for _, existing := range steps {
			if existing.State != CleanupDone && existing.Host == step.Host && existing.Dir == step.Dir && existing.PID == step.PID && existing.ProcessStart == step.ProcessStart && slices.Equal(existing.Argv, step.Argv) {
				result = existing
				return nil
			}
			next = max(next, existing.ID+1)
		}
		if len(steps) >= maxCleanupSteps {
			return newError(KindUsage, fmt.Sprintf("Task %s already has %d cleanup steps", taskID, maxCleanupSteps), "Put the steps in a script and register the script")
		}
		step.ID, step.State, step.Detail = next, CleanupPending, ""
		result = step
		return s.writeCleanupLocked(taskID, append(steps, step))
	})
	return result, err
}

// RecordCleanupResult stores the outcome of one attempted step.
func (s *Store) RecordCleanupResult(taskID string, stepID int, state, detail string) error {
	return s.WithLock(taskID, func() error {
		steps, err := s.readCleanupLocked(taskID)
		if err != nil {
			return err
		}
		for index := range steps {
			if steps[index].ID == stepID {
				steps[index].State, steps[index].Detail = state, detail
				return s.writeCleanupLocked(taskID, steps)
			}
		}
		return newError(KindNotFound, fmt.Sprintf("Task %s has no cleanup step %d", taskID, stepID), "List the steps with `akagent task cleanup list`")
	})
}
