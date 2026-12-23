package app

import (
	"context"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/akofink/akagent-cli/internal/derived"
	"github.com/akofink/akagent-cli/internal/lifecycle"
	"github.com/akofink/akagent-cli/internal/store"
)

const sessionProbeTimeout = 5 * time.Second

type sessionChangeView struct {
	Changes []lifecycle.SessionChange `json:"changes"`
	Total   int                       `json:"total"`
}

// taskExecutionSessionEvent records that an agent session ended or came back.
// A provider hook calls it from inside the session's own terminal.
func taskExecutionSessionEvent(action string, args []string, stdout io.Writer, manager *lifecycle.Manager) int {
	synopsis, extra := taskExecutionSessionEndSynopsis, "--reason"
	if action == "resume" {
		synopsis, extra = taskExecutionSessionResumeSynopsis, "--previous-session-id"
	}
	values, ok := shortcutOptions(args, map[string]bool{"--tool": true, "--session-id": true, extra: true, "--task-id": true, "--execution-id": true})
	if !ok || values["--tool"] == "" || values["--session-id"] == "" || (values["--task-id"] == "") != (values["--execution-id"] == "") {
		return writeError(stdout, "usage", synopsis, false, "Name the session, and its launch task and execution together when it has them")
	}
	for _, value := range values {
		if len(value) > 256 || strings.ContainsAny(value, "\r\n\x00") {
			return writeError(stdout, "usage", synopsis, false, "Provide bounded non-secret single-line values")
		}
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		return writeError(stdout, "internal", "The hostname is unavailable", false, "Retry on the owning host")
	}
	event := lifecycle.SessionEvent{
		Tool: values["--tool"], SessionID: values["--session-id"], PreviousSessionID: values["--previous-session-id"],
		Reason: values["--reason"], TaskID: values["--task-id"], ExecutionID: values["--execution-id"], Host: host,
	}
	terminal := callerTerminal(host)
	var changes []lifecycle.SessionChange
	if action == "resume" {
		changes, err = manager.ResumeSession(event, terminal)
	} else {
		changes, err = manager.EndSession(event, terminal)
	}
	if err != nil {
		return lifecycleError(stdout, err)
	}
	return write(stdout, sessionChangeView{Changes: changes, Total: len(changes)})
}

func callerTerminal(host string) lifecycle.SessionTerminal {
	pane, hc := os.Getenv("TMUX_PANE"), os.Getenv("HC_TERMINAL_ID")
	if !validExecutionBinding(host, pane) {
		pane = ""
	}
	bound := func(execution store.Execution) bool {
		switch {
		case execution.TmuxPane != "":
			return execution.TmuxPane == pane
		case execution.HC != nil:
			return pane == "" && execution.HC.Terminal == hc
		default:
			return true
		}
	}
	return lifecycle.SessionTerminal{
		OwnedElsewhere: func(execution store.Execution) bool {
			if bound(execution) {
				return false
			}
			_, live := derived.ProbeExecution(execution, checkRunner)
			return live
		},
		Rebind: func(execution store.Execution, ended bool) (store.Execution, bool) {
			if !ended {
				if gone, _ := derived.ProbeExecution(execution, checkRunner); !gone {
					return execution, false
				}
			}
			rebound := execution
			rebound.TmuxPane, rebound.TmuxServer = pane, bindTmuxServer(host, pane)
			rebound.HC = bindHC(host, pane, execution.ID)
			// A terminal that cannot be read now says nothing about the old one.
			if pane == "" && hc != "" && rebound.HC == nil {
				return execution, false
			}
			same := rebound.TmuxPane == execution.TmuxPane && rebound.TmuxServer == execution.TmuxServer &&
				(rebound.HC == nil) == (execution.HC == nil) && (rebound.HC == nil || *rebound.HC == *execution.HC)
			return rebound, !same
		},
	}
}

// callerSession is the Claude Code session running this command. The session
// variable is inherited by anything started from such a session, including
// terminal servers, so the named process must also be an ancestor.
func callerSession() (store.SessionReference, bool) {
	session := os.Getenv("CLAUDE_CODE_SESSION_ID")
	pid, err := strconv.Atoi(os.Getenv("CLAUDE_PID"))
	if session == "" || err != nil || pid <= 1 || !slices.Contains(ancestorPIDs(), pid) {
		return store.SessionReference{}, false
	}
	return store.SessionReference{Tool: "claude", SessionID: session}, true
}

// ancestorPIDs lists this process's ancestors, nearest first. It is a variable
// so tests can name a process tree.
var ancestorPIDs = func() []int {
	ctx, cancel := context.WithTimeout(context.Background(), sessionProbeTimeout)
	defer cancel()
	output, err := checkRunner.Run(ctx, "ps", "-A", "-o", "pid=,ppid=")
	if err != nil {
		return nil
	}
	return ancestorsOf(os.Getpid(), string(output))
}

func ancestorsOf(pid int, table string) []int {
	parents := map[int]int{}
	for _, line := range strings.Split(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		child, childErr := strconv.Atoi(fields[0])
		parent, parentErr := strconv.Atoi(fields[1])
		if childErr == nil && parentErr == nil {
			parents[child] = parent
		}
	}
	var chain []int
	for len(chain) < 32 {
		parent, ok := parents[pid]
		if !ok || parent <= 1 {
			break
		}
		chain, pid = append(chain, parent), parent
	}
	return chain
}
