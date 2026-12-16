package app

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

func setupCleanupTest(t *testing.T) string {
	t.Helper()
	setupTaskCommandTest(t)
	dir := t.TempDir()
	t.Chdir(dir)
	runExpect(t, 0, "task", "begin", "work", "--title", "Work", "--execution-id", "work-1", "--command", "test")
	return dir
}

func runExpect(t *testing.T, code int, args ...string) string {
	t.Helper()
	result := runCommand(t, args)
	if result.code != code {
		t.Fatalf("%v: exit %d, want %d\n%s", args, result.code, code, result.stdout)
	}
	return result.stdout
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestDeliverRunsCleanupStepsNewestFirst(t *testing.T) {
	dir := setupCleanupTest(t)
	runExpect(t, 0, "task", "cleanup", "add", "work", "--", "sh", "-c", "echo first >> order")
	runExpect(t, 0, "task", "cleanup", "add", "work", "--", "sh", "-c", "echo second >> order")
	if exists(filepath.Join(dir, "order")) {
		t.Fatal("a step ran before the task closed")
	}
	t.Chdir(t.TempDir())
	output := runExpect(t, 0, "task", "deliver", "work", "work-1", "--contract", "test", "--result", "succeeded", "--summary", "ok", "--verified")
	if !strings.Contains(output, "cleanup:") {
		t.Fatalf("deliver did not report cleanup:\n%s", output)
	}
	order, err := os.ReadFile(filepath.Join(dir, "order"))
	if err != nil || string(order) != "second\nfirst\n" {
		t.Fatalf("order = %q, %v", order, err)
	}
	output = runExpect(t, 0, "task", "deliver", "work", "work-1", "--contract", "test", "--result", "succeeded", "--summary", "ok", "--verified")
	if strings.Contains(output, "cleanup:") {
		t.Fatalf("a delivery retry reported cleanup again:\n%s", output)
	}
	order, _ = os.ReadFile(filepath.Join(dir, "order"))
	if string(order) != "second\nfirst\n" {
		t.Fatalf("finished steps ran again: %q", order)
	}
}

func TestFailedCleanupStepDoesNotFailTheCloseAndCanBeRetried(t *testing.T) {
	dir := setupCleanupTest(t)
	runExpect(t, 0, "task", "cleanup", "add", "work", "--", "sh", "-c", "test -f ready")
	output := runExpect(t, 0, "task", "finish", "work", "succeeded", "done")
	if !strings.Contains(output, "failed") || !strings.Contains(output, "exit status 1") {
		t.Fatalf("finish did not report the failed step:\n%s", output)
	}
	runExpect(t, 1, "task", "cleanup", "run", "work")
	if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	runExpect(t, 0, "task", "cleanup", "run", "work")
	if output := runExpect(t, 0, "task", "cleanup", "list", "work"); !strings.Contains(output, "done") {
		t.Fatalf("step is not done after a successful retry:\n%s", output)
	}
}

func TestCleanupStepFailsWhenItsDirectoryIsGone(t *testing.T) {
	setupCleanupTest(t)
	gone := filepath.Join(t.TempDir(), "gone")
	if err := os.Mkdir(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(gone)
	runExpect(t, 0, "task", "cleanup", "add", "work", "--", "true")
	t.Chdir(t.TempDir())
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if output := runExpect(t, 1, "task", "cleanup", "run", "work"); !strings.Contains(output, "is gone") {
		t.Fatalf("unexpected output:\n%s", output)
	}
}

func TestCleanupStepTimeout(t *testing.T) {
	setupCleanupTest(t)
	previous := cleanupStepTimeout
	cleanupStepTimeout = 200 * time.Millisecond
	t.Cleanup(func() { cleanupStepTimeout = previous })
	runExpect(t, 0, "task", "cleanup", "add", "work", "--", "sleep", "30")
	started := time.Now()
	if output := runExpect(t, 1, "task", "cleanup", "run", "work"); !strings.Contains(output, "timed out") {
		t.Fatalf("unexpected output:\n%s", output)
	}
	if time.Since(started) > 10*time.Second {
		t.Fatal("the step was not stopped at its timeout")
	}
}

func TestCleanupAdd(t *testing.T) {
	setupCleanupTest(t)
	runExpect(t, 0, "task", "cleanup", "add", "work", "--", "true")
	runExpect(t, 0, "task", "cleanup", "add", "work", "--", "true")
	state, err := store.Open()
	if err != nil {
		t.Fatal(err)
	}
	if steps, err := state.CleanupSteps("work"); err != nil || len(steps) != 1 {
		t.Fatalf("a repeated add is not idempotent: %v, %v", steps, err)
	}
	runExpect(t, 2, "task", "cleanup", "add", "work", "--")
	runExpect(t, 2, "task", "cleanup", "add", "work", "--pid", "1")
	secret := "ghp_" + strings.Repeat("a", 30)
	if output := runExpect(t, 2, "task", "cleanup", "add", "work", "--", "curl", secret); strings.Contains(output, secret) {
		t.Fatalf("the refused credential was echoed:\n%s", output)
	}
	runExpect(t, 1, "task", "cleanup", "add", "missing", "--", "true")
	runExpect(t, 0, "task", "finish", "work", "succeeded", "done")
	if output := runExpect(t, 1, "task", "cleanup", "add", "work", "--", "true"); !strings.Contains(output, "already closed") {
		t.Fatalf("unexpected output:\n%s", output)
	}
}

func TestCleanupSkipsStepsFromAnotherHost(t *testing.T) {
	dir := setupCleanupTest(t)
	state, err := store.Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.AddCleanupStep("work", store.CleanupStep{Argv: []string{"touch", "ran"}, Dir: dir, Host: "some-other-host"}); err != nil {
		t.Fatal(err)
	}
	if output := runExpect(t, 0, "task", "cleanup", "run", "work"); !strings.Contains(output, "run it there") {
		t.Fatalf("unexpected output:\n%s", output)
	}
	if exists(filepath.Join(dir, "ran")) {
		t.Fatal("a step registered on another host ran here")
	}
}

func TestCleanupPIDStep(t *testing.T) {
	setupCleanupTest(t)
	process := exec.Command("sleep", "60")
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- process.Wait() }()
	t.Cleanup(func() { _ = process.Process.Kill() })
	pid := process.Process.Pid

	start, running := processStart(pid)
	if !running {
		t.Fatal("cannot read the start time of a running process")
	}
	if state, detail := runCleanupStep(store.CleanupStep{PID: pid, ProcessStart: start + " earlier"}); state != store.CleanupDone || !strings.Contains(detail, "not signalled") {
		t.Fatalf("reused PID: %s, %s", state, detail)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("a process with a different start time was signalled: %v", err)
	}

	runExpect(t, 0, "task", "cleanup", "add", "work", "--pid", strconv.Itoa(pid))
	if output := runExpect(t, 0, "task", "cleanup", "run", "work"); !strings.Contains(output, "sent SIGTERM") {
		t.Fatalf("unexpected output:\n%s", output)
	}
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the registered process did not receive SIGTERM")
	}
	if state, detail := runCleanupStep(store.CleanupStep{PID: pid, ProcessStart: start}); state != store.CleanupDone || detail != "process already gone" {
		t.Fatalf("exited PID: %s, %s", state, detail)
	}
}

func TestParseHolders(t *testing.T) {
	output := strings.Join([]string{
		"p10", "R1", "czsh", "fcwd", "n/work/tree", // ancestor: the agent's shell
		"p20", "R10", "cakagent", "fcwd", "n/work/tree", // this command
		"p21", "R20", "clsof", "fcwd", "n/work/tree", // its child
		"p30", "R1", "cnode", "fcwd", "n/elsewhere", "f12", "n/work/tree/log", "f13", "n/work/tree/other",
		"p40", "R1", "cvim", "fcwd", "n/work/tree-sibling",
		"p50", "R30", "cwatch", "fcwd", "n/work/tree/sub dir",
	}, "\n")
	got := parseHolders([]byte(output), []string{"/work/tree"}, 20)
	want := []holderView{{PID: 30, Command: "node", Path: "/work/tree/log"}, {PID: 50, Command: "watch", Path: "/work/tree/sub dir"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("holders = %#v, want %#v", got, want)
	}
}

func TestCloseReportsWorktreeHolders(t *testing.T) {
	setupCleanupTest(t)
	worktree, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runExpect(t, 0, "task", "resource", "create", "work", "--repository", "repo", "--worktree", worktree)
	previous := listOpenFiles
	t.Cleanup(func() { listOpenFiles = previous })
	listOpenFiles = func() ([]byte, error) {
		return []byte("p999999999\nR1\ncleftover-server\nfcwd\nn" + worktree + "\n"), nil
	}
	if output := runExpect(t, 0, "task", "cleanup", "run", "work"); !strings.Contains(output, "leftover-server") || !strings.Contains(output, "999999999") {
		t.Fatalf("holder not reported:\n%s", output)
	}
	listOpenFiles = func() ([]byte, error) { return nil, errors.New("lsof is missing") }
	if output := runExpect(t, 0, "task", "finish", "work", "succeeded", "done"); !strings.Contains(output, "lsof is missing") || !strings.Contains(output, "succeeded") {
		t.Fatalf("a failed listing should be reported without failing the close:\n%s", output)
	}
}
