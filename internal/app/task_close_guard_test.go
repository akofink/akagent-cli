package app

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func beginOwnedTask(t *testing.T) {
	t.Helper()
	setupTaskCommandTest(t)
	t.Setenv("TMUX_PANE", "")
	t.Setenv("AKAGENT_TASK_ID", "owned-task")
	t.Setenv("AKAGENT_EXECUTION_ID", "owned-01")
	mustRun(t, []string{"task", "begin", "owned-task", "--title", "work", "--execution-id", "owned-01", "--command", "pi"})
}

func TestFinishWarnsWhileExecutionIsOpen(t *testing.T) {
	beginOwnedTask(t)
	got := runCommand(t, []string{"task", "finish", "owned-task", "succeeded", "report published"})
	if got.code != 0 {
		t.Fatalf("finish refused: %+v", got)
	}
	for _, want := range []string{"warning:", "Your execution owned-01", "still open", "akagent task deliver owned-task owned-01", "--result succeeded"} {
		if !strings.Contains(got.stdout, want) {
			t.Fatalf("finish output lacks %q:\n%s", want, got.stdout)
		}
	}
}

func TestFinishWarnsAboutAnotherCallersOpenExecution(t *testing.T) {
	beginOwnedTask(t)
	t.Setenv("AKAGENT_TASK_ID", "parent-task")
	t.Setenv("AKAGENT_EXECUTION_ID", "parent-01")
	got := runCommand(t, []string{"task", "finish", "owned-task", "failed", "child ended"})
	if got.code != 0 || !strings.Contains(got.stdout, "Execution owned-01") || !strings.Contains(got.stdout, "still open") || strings.Contains(got.stdout, "Your execution") {
		t.Fatalf("finish by another caller: %+v", got)
	}
}

func TestFinishWithoutOpenExecutionDoesNotWarn(t *testing.T) {
	setupTaskCommandTest(t)
	mustRun(t, []string{"task", "create", "--title", "queued", "--task-id", "queued-task"})
	got := runCommand(t, []string{"task", "finish", "queued-task", "failed", "dropped"})
	if got.code != 0 || strings.Contains(got.stdout, "warning") {
		t.Fatalf("finish without executions: %+v", got)
	}
}

func TestArchiveRefusesWhileCallersOwnExecutionIsOpen(t *testing.T) {
	beginOwnedTask(t)
	mustRun(t, []string{"task", "finish", "owned-task", "succeeded", "report published"})
	before := storeSnapshot(t)
	got := runCommand(t, []string{"task", "archive", "owned-task"})
	if got.code != 1 || !strings.Contains(got.stdout, "category: conflict") || !strings.Contains(got.stdout, "owned-01") || !strings.Contains(got.stdout, "akagent task deliver owned-task owned-01") {
		t.Fatalf("archive with own execution open: %+v", got)
	}
	if after := storeSnapshot(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("refused archive changed the store")
	}
	// The recovery the refusal names closes the execution and archives the task.
	mustRun(t, []string{"task", "deliver", "owned-task", "owned-01", "--contract", "local_publication", "--result", "succeeded", "--summary", "report published", "--verified"})
	inspection := runCommand(t, []string{"task", "inspect", "owned-task", "--format", "json"})
	if !strings.Contains(inspection.stdout, `"archive_state":"complete"`) || !strings.Contains(inspection.stdout, `"status":"finished"`) || !strings.Contains(inspection.stdout, `"result":"succeeded"`) {
		t.Fatalf("recovery did not close and archive: %+v", inspection)
	}
	mustRun(t, []string{"task", "archive", "owned-task"})
}

func TestArchiveByAnotherCallerKeepsExistingBehavior(t *testing.T) {
	for _, env := range [][2]string{{"", ""}, {"parent-task", "parent-01"}, {"parent-task", "owned-01"}, {"owned-task", "other-01"}} {
		t.Run(env[0]+"/"+env[1], func(t *testing.T) {
			beginOwnedTask(t)
			t.Setenv("AKAGENT_TASK_ID", env[0])
			t.Setenv("AKAGENT_EXECUTION_ID", env[1])
			mustRun(t, []string{"task", "finish", "owned-task", "failed", "child ended"}, []string{"task", "archive", "owned-task"})
		})
	}
}

func TestArchiveAllowedOnceOwnExecutionIsFinished(t *testing.T) {
	beginOwnedTask(t)
	mustRun(t,
		[]string{"task", "execution", "finish", "owned-task", "owned-01", "--caller-id", "agent", "--operation-id", "close", "--expected-revision", "0", "--contract", "notes", "--result", "succeeded"},
		[]string{"task", "finish", "owned-task", "succeeded", "done"},
		[]string{"task", "archive", "owned-task"})
}

func TestDeliverDryRunWritesNothing(t *testing.T) {
	beginOwnedTask(t)
	before := storeSnapshot(t)
	for _, extra := range [][]string{{"--dry-run"}, {"--dry-run", "--verified"}} {
		args := append([]string{"task", "deliver", "owned-task", "owned-01", "--contract", "probe", "--result", "succeeded", "--summary", "probe"}, extra...)
		got := runCommand(t, args)
		if got.code != 0 || !strings.Contains(got.stdout, "dry_run:") || !strings.Contains(got.stdout, "contract: probe") {
			t.Fatalf("dry run %v: %+v", extra, got)
		}
		if after := storeSnapshot(t); !reflect.DeepEqual(before, after) {
			t.Fatalf("dry run %v changed the store", extra)
		}
	}
	mustRun(t, []string{"task", "deliver", "owned-task", "owned-01", "--contract", "implementation", "--result", "succeeded", "--summary", "verified", "--verified"})
}

func TestDeliverDryRunRefusesWhatDeliverRefuses(t *testing.T) {
	beginOwnedTask(t)
	base := func(execution, contract, result string) []string {
		return []string{"task", "deliver", "owned-task", execution, "--contract", contract, "--result", result, "--summary", "probe", "--dry-run"}
	}
	before := storeSnapshot(t)
	for name, args := range map[string][]string{
		"unknown result":     base("owned-01", "probe", "probe"),
		"unknown execution":  base("missing-01", "probe", "succeeded"),
		"multiline contract": base("owned-01", "two\nlines", "succeeded"),
		"blank contract":     base("owned-01", "   ", "succeeded"),
	} {
		if got := runCommand(t, args); got.code == 0 {
			t.Fatalf("%s accepted: %+v", name, got)
		}
	}
	if after := storeSnapshot(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("refused dry runs changed the store")
	}
	mustRun(t, []string{"task", "execution", "create", "owned-task", "--execution-id", "owned-02", "--target", "external"})
	if got := runCommand(t, base("owned-01", "probe", "succeeded")); got.code != 1 || !strings.Contains(got.stdout, "owned-02") {
		t.Fatalf("dry run with another open execution: %+v", got)
	}
}

func TestDeliverHelpSaysContractIsFreeTextAndDeliveryIsFinal(t *testing.T) {
	setupTaskCommandTest(t)
	got := runCommand(t, []string{"task", "deliver", "--help"})
	if got.code != 0 {
		t.Fatalf("help: %+v", got)
	}
	for _, want := range []string{"free text", "final", "--dry-run"} {
		if !strings.Contains(got.stdout, want) {
			t.Fatalf("help lacks %q:\n%s", want, got.stdout)
		}
	}
}

// storeSnapshot reads every record file in the test's private store, leaving
// out lock files, which readers may create.
func storeSnapshot(t *testing.T) map[string]string {
	t.Helper()
	root := filepath.Join(os.Getenv("XDG_STATE_HOME"), "akagent")
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || strings.Contains(entry.Name(), "lock") {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = string(data)
		return err
	})
	if err != nil || len(files) == 0 {
		t.Fatalf("snapshot %s: %v (%d files)", root, err, len(files))
	}
	return files
}

func TestExecutionFinishWarnsAboutAResultCloseoutCannotMatch(t *testing.T) {
	for _, result := range []string{"merged and installed", "Succeeded", "done"} {
		t.Run(result, func(t *testing.T) {
			beginOwnedTask(t)
			got := runCommand(t, []string{"task", "execution", "finish", "owned-task", "owned-01", "--caller-id", "agent", "--operation-id", "close", "--expected-revision", "0", "--contract", "delivery", "--result", result})
			if got.code != 0 {
				t.Fatalf("finish refused: %+v", got)
			}
			for _, want := range []string{"warning:", "owned-01", "succeeded", "failed", "closeout"} {
				if !strings.Contains(got.stdout, want) {
					t.Fatalf("finish output lacks %q:\n%s", want, got.stdout)
				}
			}
		})
	}
}

func TestExecutionFinishDoesNotWarnAboutARecognizedResult(t *testing.T) {
	for _, result := range []string{"succeeded", "failed"} {
		t.Run(result, func(t *testing.T) {
			beginOwnedTask(t)
			got := runCommand(t, []string{"task", "execution", "finish", "owned-task", "owned-01", "--caller-id", "agent", "--operation-id", "close", "--expected-revision", "0", "--contract", "delivery", "--result", result})
			if got.code != 0 || strings.Contains(got.stdout, "warning") {
				t.Fatalf("finish with %s: %+v", result, got)
			}
		})
	}
}
