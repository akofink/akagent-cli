package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/akofink/akagent-cli/internal/lifecycle"
	"github.com/akofink/akagent-cli/internal/store"
)

const taskCleanupUsage = "Usage: akagent task cleanup add <task-id> (--pid <pid> | -- <command> [argument]...) | list <task-id> | run <task-id>"

// Overridden by tests.
var (
	cleanupStepTimeout = time.Minute
	listOpenFiles      = runLsof
)

const (
	lsofTimeout    = 10 * time.Second
	maxHoldersList = 20
)

type cleanupStepView struct {
	ID      int    `json:"id"`
	State   string `json:"state"`
	Command string `json:"command"`
	Detail  string `json:"detail,omitempty"`
}

type holderView struct {
	PID     int    `json:"pid"`
	Command string `json:"command"`
	Path    string `json:"path"`
}

// taskCleanupView reports steps and, after a run, the processes that still
// hold the task's worktrees. Holders are information only.
type taskCleanupView struct {
	Steps        []cleanupStepView `json:"steps,omitempty"`
	Holders      []holderView      `json:"holders,omitempty"`
	HoldersTotal int               `json:"holders_total,omitempty"`
	Error        string            `json:"error,omitempty"`
}

type taskCleanupResult struct {
	TaskID  string           `json:"task_id"`
	Cleanup *taskCleanupView `json:"cleanup"`
}

func taskCleanupCommand(args []string, stdout io.Writer, state *store.Store, manager *lifecycle.Manager) int {
	usage := func() int {
		return writeError(stdout, "usage", taskCleanupUsage, false, "Register what undoes something this task started")
	}
	if len(args) < 2 {
		return usage()
	}
	id := args[1]
	switch {
	case args[0] == "add":
		step, err := parseCleanupStep(args[2:])
		if err != nil {
			return lifecycleError(stdout, err)
		}
		added, err := state.AddCleanupStep(id, step)
		if err != nil {
			return lifecycleError(stdout, err)
		}
		return write(stdout, taskCleanupResult{TaskID: id, Cleanup: &taskCleanupView{Steps: viewCleanupSteps([]store.CleanupStep{added})}})
	case args[0] == "list" && len(args) == 2:
		steps, err := state.CleanupSteps(id)
		if err != nil {
			return lifecycleError(stdout, err)
		}
		return write(stdout, taskCleanupResult{TaskID: id, Cleanup: &taskCleanupView{Steps: viewCleanupSteps(steps)}})
	case args[0] == "run" && len(args) == 2:
		if _, err := manager.Inspect(id); err != nil {
			return lifecycleError(stdout, err)
		}
		view := closeTaskCleanup(state, manager, id)
		if view == nil {
			view = &taskCleanupView{}
		}
		code := write(stdout, taskCleanupResult{TaskID: id, Cleanup: view})
		if view.Error != "" {
			return 1
		}
		for _, step := range view.Steps {
			if step.State == store.CleanupFailed {
				return 1
			}
		}
		return code
	}
	return usage()
}

func parseCleanupStep(args []string) (store.CleanupStep, error) {
	usage := &store.Error{Kind: store.KindUsage, Message: taskCleanupUsage, Recovery: "Pass the command after --, or --pid for a process this task started"}
	host, err := os.Hostname()
	if err != nil {
		return store.CleanupStep{}, err
	}
	switch {
	case len(args) == 2 && args[0] == "--pid":
		pid, err := strconv.Atoi(args[1])
		if err != nil || pid <= 1 {
			return store.CleanupStep{}, usage
		}
		start, running := processStart(pid)
		if !running {
			return store.CleanupStep{}, &store.Error{Kind: store.KindNotFound, Message: fmt.Sprintf("Process %d is not running", pid), Recovery: "Register the PID while the process is running"}
		}
		return store.CleanupStep{PID: pid, ProcessStart: start, Host: host}, nil
	case len(args) >= 2 && args[0] == "--" && args[1] != "":
		dir, err := os.Getwd()
		if err != nil {
			return store.CleanupStep{}, err
		}
		return store.CleanupStep{Argv: args[1:], Dir: dir, Host: host}, nil
	}
	return store.CleanupStep{}, usage
}

func viewCleanupSteps(steps []store.CleanupStep) []cleanupStepView {
	views := make([]cleanupStepView, 0, len(steps))
	for _, step := range steps {
		command := strings.Join(step.Argv, " ")
		if step.PID != 0 {
			command = fmt.Sprintf("SIGTERM %d (started %s)", step.PID, step.ProcessStart)
		}
		views = append(views, cleanupStepView{ID: step.ID, State: step.State, Command: command, Detail: step.Detail})
	}
	return views
}

// closeTaskCleanup runs the task's unfinished steps, newest first, then lists
// processes still holding its worktrees. It never fails the caller: the close
// it follows is already recorded, so problems are reported in the view. It
// returns nil when there is nothing to say.
func closeTaskCleanup(state *store.Store, manager *lifecycle.Manager, taskID string) *taskCleanupView {
	var view taskCleanupView
	steps, err := state.CleanupSteps(taskID)
	if err != nil {
		view.Error = err.Error()
	}
	host, _ := os.Hostname()
	var attempted []store.CleanupStep
	for index := len(steps) - 1; index >= 0; index-- {
		step := steps[index]
		if step.State == store.CleanupDone {
			continue
		}
		if step.Host != host {
			step.Detail = "registered on " + step.Host + "; run it there"
			attempted = append(attempted, step)
			continue
		}
		step.State, step.Detail = runCleanupStep(step)
		if err := state.RecordCleanupResult(taskID, step.ID, step.State, step.Detail); err != nil {
			view.Error = err.Error()
		}
		attempted = append(attempted, step)
	}
	if len(attempted) > 0 {
		view.Steps = viewCleanupSteps(attempted)
	}
	if roots := taskWorktrees(manager, taskID); len(roots) > 0 {
		holders, err := worktreeHolders(roots)
		if err != nil {
			view.Error = strings.TrimPrefix(view.Error+"; could not list processes holding the worktree: "+err.Error(), "; ")
		}
		view.HoldersTotal = len(holders)
		view.Holders = holders[:min(len(holders), maxHoldersList)]
	}
	if len(view.Steps) == 0 && len(view.Holders) == 0 && view.Error == "" {
		return nil
	}
	return &view
}

func runCleanupStep(step store.CleanupStep) (state, detail string) {
	if step.PID != 0 {
		start, running := processStart(step.PID)
		switch {
		case !running:
			return store.CleanupDone, "process already gone"
		case start != step.ProcessStart:
			return store.CleanupDone, "PID now belongs to another process; not signalled"
		}
		if err := syscall.Kill(step.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return store.CleanupFailed, err.Error()
		}
		return store.CleanupDone, "sent SIGTERM"
	}
	if info, err := os.Stat(step.Dir); err != nil || !info.IsDir() {
		return store.CleanupFailed, "working directory " + step.Dir + " is gone; run the step by hand"
	}
	ctx, cancel := context.WithTimeout(context.Background(), cleanupStepTimeout)
	defer cancel()
	// Output is discarded: it could hold anything, and stdout is protocol output.
	command := exec.CommandContext(ctx, step.Argv[0], step.Argv[1:]...)
	command.Dir = step.Dir
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	command.WaitDelay = time.Second
	err := command.Run()
	switch {
	case ctx.Err() != nil:
		return store.CleanupFailed, "timed out after " + cleanupStepTimeout.String()
	case err != nil:
		return store.CleanupFailed, err.Error()
	}
	return store.CleanupDone, ""
}

// processStart identifies one incarnation of a PID by its start time.
func processStart(pid int) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	command.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	output, err := command.Output()
	start := strings.Join(strings.Fields(string(output)), " ")
	return start, err == nil && start != ""
}

// taskWorktrees returns the task's recorded worktree paths that still exist.
func taskWorktrees(manager *lifecycle.Manager, taskID string) []string {
	var paths []string
	if manifest, err := manager.Inspect(taskID); err == nil {
		paths = append(paths, manifest.WorktreePath)
	}
	if resources, err := manager.ListResources(taskID); err == nil {
		for _, resource := range resources {
			paths = append(paths, resource.WorktreePath)
		}
	}
	seen := map[string]bool{}
	var roots []string
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			continue
		}
		// lsof reports resolved paths, such as /private/var for /var on macOS.
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || resolved == "/" || seen[resolved] {
			continue
		}
		seen[resolved] = true
		roots = append(roots, resolved)
	}
	return roots
}

func runLsof() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), lsofTimeout)
	defer cancel()
	output, err := exec.CommandContext(ctx, "lsof", "-w", "-n", "-P", "-F", "pRcn").Output()
	if ctx.Err() != nil {
		return nil, errors.New("lsof timed out")
	}
	// lsof exits nonzero when some processes are unreadable but still lists the rest.
	if err != nil && len(output) == 0 {
		return nil, err
	}
	return output, nil
}

// worktreeHolders lists processes with a working directory or open file under
// one of roots, leaving out this command, its children, and its ancestors (the
// closing agent and its shell).
func worktreeHolders(roots []string) ([]holderView, error) {
	output, err := listOpenFiles()
	if err != nil {
		return nil, err
	}
	return parseHolders(output, roots, os.Getpid()), nil
}

func parseHolders(output []byte, roots []string, self int) []holderView {
	parents := map[int]int{}
	found := map[int]holderView{}
	var current holderView
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		value := line[1:]
		switch line[0] {
		case 'p':
			pid, _ := strconv.Atoi(value)
			current = holderView{PID: pid}
		case 'R':
			parents[current.PID], _ = strconv.Atoi(value)
		case 'c':
			current.Command = value
		case 'n':
			if _, ok := found[current.PID]; ok || current.PID == 0 {
				continue
			}
			for _, root := range roots {
				if value == root || strings.HasPrefix(value, root+"/") {
					found[current.PID] = holderView{PID: current.PID, Command: current.Command, Path: value}
					break
				}
			}
		}
	}
	excluded := map[int]bool{}
	for pid := self; pid > 1 && !excluded[pid]; pid = parents[pid] {
		excluded[pid] = true
	}
	holders := make([]holderView, 0, len(found))
	for pid, holder := range found {
		if !excluded[pid] && parents[pid] != self {
			holders = append(holders, holder)
		}
	}
	sort.Slice(holders, func(i, j int) bool { return holders[i].PID < holders[j].PID })
	return holders
}
