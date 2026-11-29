package operator

import (
	"sort"
	"time"

	"github.com/akofink/akagent-cli/internal/lifecycle"
)

// Suggestion tiers, best first.
const (
	TierActive   = 0
	TierWaiting  = 1
	TierFinished = 2
)

// Bounds that keep recipient discovery fast.
const (
	// FinishedWindow is how long a finished task stays suggested.
	FinishedWindow = 48 * time.Hour
	// MaxSuggestions caps the discovered recipients.
	MaxSuggestions = 15
	// maxTaskScan caps how many task manifests are read.
	maxTaskScan = 600
	// maxExecutionScan caps how many tasks get their executions read.
	maxExecutionScan = 60
)

// Suggestion is one recipient candidate derived from an akagent task.
type Suggestion struct {
	Addr   string // task:<id>, the inbox convention; task records carry no inbox address
	Task   string
	Title  string
	Status string // active, waiting, blocked, finished, failed, stopped
	Tier   int
	At     time.Time // last activity or completion time
}

// Suggest ranks tasks as message recipients by akagent task status: tasks with
// an active execution first, then waiting or blocked tasks, then tasks
// finished within FinishedWindow. Within a tier the most recent first. It
// reads task manifests only (plus executions of at most maxExecutionScan open
// tasks) and never fails the caller: unreadable records are skipped.
func (s *Service) Suggest() []Suggestion {
	if s.guard() != nil {
		return nil
	}
	ids, err := s.Store.TaskIDs()
	if err != nil {
		return nil
	}
	if len(ids) > maxTaskScan {
		ids = ids[len(ids)-maxTaskScan:]
	}
	now := s.now()
	var out []Suggestion
	execScans := 0
	for _, id := range ids {
		env, err := s.Store.ReadManifest(id)
		if err != nil {
			continue
		}
		man, err := env.DecodeManifest()
		if err != nil {
			continue
		}
		addr := "task:" + id
		if !ValidAddress(addr) {
			continue
		}
		status := lifecycle.Status(man, now, lifecycle.DefaultHeartbeatTimeout)
		at := man.HeartbeatAt
		if at.IsZero() || env.ObservedAt.After(at) {
			at = env.ObservedAt
		}
		sg := Suggestion{Addr: addr, Task: id, Title: Neutralize(oneLine(man.Title), maxTitleDisplay), Status: status, At: at.UTC()}
		switch status {
		case "active":
			sg.Tier = TierActive
		case "waiting", "blocked":
			sg.Tier = TierWaiting
		case "finished", "failed", "stopped":
			if now.Sub(at) > FinishedWindow {
				continue
			}
			sg.Tier = TierFinished
		default:
			// created, starting, unknown: an open task may still have a live
			// execution; look at a bounded number of them.
			if man.ArchiveState == "complete" || man.ExternalCompletion != nil || execScans >= maxExecutionScan {
				continue
			}
			execScans++
			if !s.hasActiveExecution(id, now) {
				continue
			}
			sg.Status, sg.Tier = "active", TierActive
		}
		out = append(out, sg)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Tier != out[j].Tier {
			return out[i].Tier < out[j].Tier
		}
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}
		return out[i].Task < out[j].Task
	})
	if len(out) > MaxSuggestions {
		out = out[:MaxSuggestions]
	}
	return out
}

func (s *Service) hasActiveExecution(taskID string, now time.Time) bool {
	ids, err := s.Store.ExecutionIDs(taskID)
	if err != nil {
		return false
	}
	for i, id := range ids {
		if i >= 8 {
			break
		}
		ex, err := s.Store.ReadExecution(taskID, id)
		if err == nil && lifecycle.ExecutionStatus(ex, now, lifecycle.DefaultHeartbeatTimeout) == "active" {
			return true
		}
	}
	return false
}
