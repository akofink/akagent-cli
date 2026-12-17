package update

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func TestExecuteWithTimeoutStopsHungCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell timeout test is Unix-specific")
	}
	_, err := executeWithTimeout(20*time.Millisecond, t.TempDir(), nil, "sleep", "5")
	if err == nil || !strings.Contains(err.Error(), "signal: killed") {
		t.Fatalf("executeWithTimeout() error = %v, want killed process", err)
	}
}

func TestSanitizedGoEnvironmentRemovesAmbientToolchainSettings(t *testing.T) {
	t.Setenv("GOROOT", "/wrong/go")
	t.Setenv("GOTOOLDIR", "/wrong/tool")
	t.Setenv("GOENV", "/wrong/env")
	t.Setenv("GOTOOLCHAIN", "go1.25.0+auto")

	environment := sanitizedGoEnvironment()
	if hasEnvironmentKey(environment, "GOROOT") || hasEnvironmentKey(environment, "GOTOOLDIR") {
		t.Fatalf("sanitized environment retains toolchain paths: %q", environment)
	}
	if !hasEnvironment(environment, "GOENV=off") || !hasEnvironment(environment, "GOTOOLCHAIN=auto") || hasEnvironment(environment, "GOTOOLCHAIN=go1.25.0+auto") {
		t.Fatalf("sanitized environment = %q", environment)
	}
}

func hasEnvironment(environment []string, wanted string) bool {
	for _, entry := range environment {
		if entry == wanted {
			return true
		}
	}
	return false
}

func hasEnvironmentKey(environment []string, wanted string) bool {
	prefix := wanted + "="
	for _, entry := range environment {
		if len(entry) >= len(prefix) && entry[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

func TestRunUpdatesSourceAndReplacesBinary(t *testing.T) {
	sourceDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(sourceDir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	installDir := t.TempDir()
	executable := filepath.Join(installDir, "akagent")
	if err := os.WriteFile(executable, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}

	runner := successfulUpdateRunner(t)

	result, updateErr := run(sourceDir, executable, runner)
	if updateErr != nil {
		t.Fatalf("run() error = %#v", updateErr)
	}
	if !result.SourceChanged || result.SourceBefore != "before" || result.SourceAfter != "after" || !result.Reinstalled {
		t.Fatalf("run() result = %#v", result)
	}
	installed, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if string(installed) != "new" {
		t.Fatalf("installed binary = %q, want new", installed)
	}
}

func successfulUpdateRunner(t *testing.T) commandRunner {
	t.Helper()
	revisions := []string{"before\n", "after\n"}
	return func(_ string, env []string, name string, args ...string) ([]byte, error) {
		command := append([]string{name}, args...)
		switch {
		case reflect.DeepEqual(command, []string{"git", "status", "--porcelain"}):
			return nil, nil
		case reflect.DeepEqual(command, []string{"git", "branch", "--show-current"}):
			return []byte("main\n"), nil
		case reflect.DeepEqual(command, []string{"git", "rev-parse", "HEAD"}):
			revision := revisions[0]
			revisions = revisions[1:]
			return []byte(revision), nil
		case reflect.DeepEqual(command, []string{"git", "fetch", "origin"}):
			return nil, nil
		case reflect.DeepEqual(command, []string{"git", "merge", "--ff-only", "origin/main"}):
			return nil, nil
		case len(command) == 6 && reflect.DeepEqual(command[:4], []string{"git", "worktree", "add", "--detach"}):
			return nil, os.MkdirAll(command[4], 0o700)
		case len(command) == 5 && reflect.DeepEqual(command[:4], []string{"git", "worktree", "remove", "--force"}):
			return nil, nil
		case reflect.DeepEqual(command, []string{"go", "env", "GOROOT"}):
			return nil, nil
		case len(command) == 7 && reflect.DeepEqual(command[:3], []string{"go", "build", "-ldflags"}):
			if !hasEnvironment(env, "GOENV=off") || !hasEnvironment(env, "GOTOOLCHAIN=auto") || hasEnvironmentKey(env, "GOROOT") || hasEnvironmentKey(env, "GOTOOLDIR") {
				t.Fatalf("go build environment = %q", env)
			}
			if command[3] != buildRevisionFlag+"after" || command[4] != "-o" {
				t.Fatalf("go build args = %q", command)
			}
			return nil, os.WriteFile(command[5], []byte("new"), 0o600)
		default:
			return nil, errors.New("unexpected command")
		}
	}
}

func TestRunReplacesSymlinkTargetAndKeepsAlias(t *testing.T) {
	sourceDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(sourceDir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	installDir := t.TempDir()
	target := filepath.Join(installDir, "akagent")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(installDir, "aka")
	if err := os.Symlink("akagent", alias); err != nil {
		t.Fatal(err)
	}

	result, updateErr := run(sourceDir, alias, successfulUpdateRunner(t))
	if updateErr != nil {
		t.Fatalf("run() error = %#v", updateErr)
	}
	resolvedTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	if result.Installed != resolvedTarget {
		t.Fatalf("installed = %q, want %q", result.Installed, resolvedTarget)
	}
	link, err := os.Readlink(alias)
	if err != nil || link != "akagent" {
		t.Fatalf("alias link = %q, %v; want akagent", link, err)
	}
	installed, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(installed) != "new" {
		t.Fatalf("installed binary = %q, want new", installed)
	}
}

func TestRunRefusesDirtySource(t *testing.T) {
	sourceDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(sourceDir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	runner := func(_ string, _ []string, _ string, _ ...string) ([]byte, error) {
		return []byte(" M internal/app/app.go\n"), nil
	}

	_, updateErr := run(sourceDir, filepath.Join(t.TempDir(), "akagent"), runner)
	if updateErr == nil || updateErr.Category != "conflict" {
		t.Fatalf("run() error = %#v, want conflict", updateErr)
	}
}

func TestRunRefusesConcurrentUpdate(t *testing.T) {
	sourceDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(sourceDir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(t.TempDir(), "akagent")
	updateLock := flock.New(executable + ".update.lock")
	if err := updateLock.Lock(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = updateLock.Unlock() }()

	_, updateErr := run(sourceDir, executable, func(_ string, _ []string, _ string, _ ...string) ([]byte, error) {
		t.Fatal("runner called while update lock held")
		return nil, nil
	})
	if updateErr == nil || updateErr.Category != "retryable" {
		t.Fatalf("run() error = %#v, want retryable", updateErr)
	}
}

func TestRunPreservesBinaryWhenBuildFails(t *testing.T) {
	sourceDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(sourceDir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(t.TempDir(), "akagent")
	if err := os.WriteFile(executable, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	revisionCalls := 0
	runner := func(_ string, _ []string, name string, args ...string) ([]byte, error) {
		command := append([]string{name}, args...)
		switch {
		case reflect.DeepEqual(command, []string{"git", "status", "--porcelain"}):
			return nil, nil
		case reflect.DeepEqual(command, []string{"git", "branch", "--show-current"}):
			return []byte("main\n"), nil
		case reflect.DeepEqual(command, []string{"git", "rev-parse", "HEAD"}):
			revisionCalls++
			return []byte("same\n"), nil
		case reflect.DeepEqual(command, []string{"git", "fetch", "origin"}), reflect.DeepEqual(command, []string{"git", "merge", "--ff-only", "origin/main"}):
			return nil, nil
		case len(command) == 6 && reflect.DeepEqual(command[:4], []string{"git", "worktree", "add", "--detach"}):
			return nil, os.MkdirAll(command[4], 0o700)
		case len(command) == 5 && reflect.DeepEqual(command[:4], []string{"git", "worktree", "remove", "--force"}):
			return nil, nil
		case reflect.DeepEqual(command, []string{"go", "env", "GOROOT"}):
			return nil, nil
		case len(command) >= 2 && command[0] == "go" && command[1] == "build":
			return nil, errors.New("build failed")
		default:
			return nil, errors.New("unexpected command")
		}
	}

	_, updateErr := run(sourceDir, executable, runner)
	if updateErr == nil || updateErr.Message != "Failed to build the updated akagent binary: build failed" {
		t.Fatalf("run() error = %#v", updateErr)
	}
	if revisionCalls != 2 {
		t.Fatalf("revision calls = %d, want 2", revisionCalls)
	}
	installed, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if string(installed) != "old" {
		t.Fatalf("installed binary = %q, want old", installed)
	}
}

// The build runs on whatever Go the source requires, even where the host's
// default is older. A stand-in toolchain on PATH takes the place of a download.
func TestBuildUsesTheToolchainTheSourceRequires(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in toolchain is a shell script")
	}
	bin, module := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "go1.99.0"), []byte("#!/bin/sh\necho switched to go1.99.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(module, "go.mod"), []byte("module probe\n\ngo 1.99.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	output, err := execute(module, sanitizedGoEnvironment(), "go", "build", "./...")
	if err != nil || !strings.Contains(string(output), "switched to go1.99.0") {
		t.Fatalf("go build did not run on the required toolchain: %v\n%s", err, output)
	}
}

func TestRunNamesTheGoItNeedsWhenTheHostCannotProvideIt(t *testing.T) {
	sourceDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(sourceDir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(t.TempDir(), "akagent")
	if err := os.WriteFile(executable, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	succeed := successfulUpdateRunner(t)
	runner := func(dir string, env []string, name string, args ...string) ([]byte, error) {
		switch {
		case name == "go" && args[0] == "env":
			return []byte("go: download go1.26.12 for darwin/arm64: toolchain not available\n"), errors.New("exit status 1")
		case name == "go":
			t.Fatalf("go %q ran although no suitable Go is available", args)
		case name == "git" && args[0] == "worktree" && args[1] == "add":
			if err := os.MkdirAll(args[3], 0o700); err != nil {
				return nil, err
			}
			return nil, os.WriteFile(filepath.Join(args[3], "go.mod"), []byte("module example\n\ngo 1.26.12\n\nrequire example.com/x v1.0.0\n"), 0o600)
		}
		return succeed(dir, env, name, args...)
	}

	_, updateErr := run(sourceDir, executable, runner)
	if updateErr == nil {
		t.Fatal("run() succeeded without a Go that can build the source")
	}
	if updateErr.Category != "capability" || !strings.Contains(updateErr.Message, "Go 1.26.12 or newer") {
		t.Fatalf("run() error = %#v, want the required Go version", updateErr)
	}
	if !strings.Contains(updateErr.Recovery, `PATH="$(GOTOOLCHAIN=go1.26.12 go env GOROOT)/bin:$PATH" akagent update`) {
		t.Fatalf("run() recovery = %q, want a command to run", updateErr.Recovery)
	}
	installed, err := os.ReadFile(executable)
	if err != nil || string(installed) != "old" {
		t.Fatalf("installed binary = %q, %v; want it unchanged", installed, err)
	}
}

// The go line is what stops an older Go from building akagent, including under
// an already installed updater that pins GOTOOLCHAIN=local. It is raised for
// security fixes in net/http, which `akagent operator web` serves with, and CI
// reads its Go version from the same line.
func TestSourceRequiresThePatchedGoThatCIChecks(t *testing.T) {
	mod, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	var major, minor, patch int
	for _, line := range strings.Split(string(mod), "\n") {
		if version, ok := strings.CutPrefix(line, "go "); ok {
			if _, err := fmt.Sscanf(version, "%d.%d.%d", &major, &minor, &patch); err != nil {
				t.Fatalf("go.mod go line %q: %v", line, err)
			}
		}
	}
	if major*1_000_000+minor*1_000+patch < 1_026_012 {
		t.Fatalf("go.mod requires go %d.%d.%d, want 1.26.12 or newer", major, minor, patch)
	}
	for _, name := range []string{"check.yml", "coverage.yml"} {
		workflow, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(workflow), "go-version-file: go.mod") || strings.Contains(string(workflow), "go-version:") {
			t.Errorf("%s must take its Go version from go.mod", name)
		}
	}
}

func TestRunReportsTheBuildOutput(t *testing.T) {
	sourceDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(sourceDir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(t.TempDir(), "akagent")
	if err := os.WriteFile(executable, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	succeed := successfulUpdateRunner(t)
	runner := func(dir string, env []string, name string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "build" {
			return []byte("go: example.com/x@v1.0.0: Get \"https://someone:hunter2@proxy.example/x?token=s3cret\": refused\ninternal/app/app.go:7:2: undefined: missing\n"), errors.New("exit status 1")
		}
		return succeed(dir, env, name, args...)
	}

	_, updateErr := run(sourceDir, executable, runner)
	if updateErr == nil {
		t.Fatal("run() succeeded although the build failed")
	}
	for _, want := range []string{"Failed to build the updated akagent binary", "internal/app/app.go:7:2: undefined: missing", "proxy.example"} {
		if !strings.Contains(updateErr.Message, want) {
			t.Errorf("message %q does not contain %q", updateErr.Message, want)
		}
	}
	for _, secret := range []string{"someone", "hunter2", "s3cret"} {
		if strings.Contains(updateErr.Message, secret) {
			t.Errorf("message %q contains %q", updateErr.Message, secret)
		}
	}
}

func TestBuildOutputSummaryIsBoundedAndKeepsTheEnd(t *testing.T) {
	output := strings.Repeat("go: downloading example.com/noise v1.0.0\n", 500) + "the actual failure\n"
	got := buildFailureMessage([]byte(output), errors.New("exit status 1"))
	if len(got) > 2500 || !strings.HasSuffix(got, "the actual failure") {
		t.Fatalf("message has %d bytes and ends %q", len(got), got[max(0, len(got)-60):])
	}
	if got := buildFailureMessage(nil, errors.New("signal: killed")); got != "Failed to build the updated akagent binary: signal: killed" {
		t.Fatalf("message without output = %q", got)
	}
}

// A goenv-style shim picks its Go from the directory of the first argument
// that names an existing file, and from the working directory otherwise. The
// build writes to a file beside the installed binary, so going through the shim
// would take the toolchain from the install directory instead of the source.
func TestBuildTakesTheToolchainFromTheSourceCheckoutBehindAShim(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the shim is a shell script")
	}
	root := t.TempDir()
	sourceDir, installDir, shims, goroot := filepath.Join(root, "source"), filepath.Join(root, "install"), filepath.Join(root, "shims"), filepath.Join(root, "goroot")
	for _, dir := range []string{filepath.Join(sourceDir, ".git"), installDir, shims, filepath.Join(goroot, "bin")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(sourceDir, ".go-version"):  "good\n",
		filepath.Join(installDir, ".go-version"): "9.9.9\n",
		filepath.Join(goroot, "bin", "go"): `#!/bin/sh
out=
while [ $# -gt 0 ]; do [ "$1" = -o ] && out=$2; shift; done
printf new > "$out"
`,
		filepath.Join(shims, "go"): `#!/bin/sh
dir=$PWD
for arg; do
  case "$arg" in */*) if [ -f "$arg" ]; then dir=${arg%/*}; break; fi ;; esac
done
version=$(cat "$dir/.go-version" 2>/dev/null || echo good)
if [ "$version" != good ]; then echo "goenv: version '$version' is not installed" >&2; exit 1; fi
if [ "$1 $2" = "env GOROOT" ]; then echo "go: downloading go1.99.0" >&2; echo "` + goroot + `"; exit 0; fi
if [ "$1" = env ]; then echo go1.99.0; exit 0; fi
exec "` + filepath.Join(goroot, "bin", "go") + `" "$@"
`,
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	executable := filepath.Join(installDir, "akagent")
	if err := os.WriteFile(executable, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shims+string(os.PathListSeparator)+os.Getenv("PATH"))
	succeed := successfulUpdateRunner(t)
	runner := func(dir string, env []string, name string, args ...string) ([]byte, error) {
		if name == "git" {
			return succeed(dir, env, name, args...)
		}
		return execute(dir, env, name, args...)
	}

	if _, updateErr := run(sourceDir, executable, runner); updateErr != nil {
		t.Fatalf("run() error = %#v", updateErr)
	}
	installed, err := os.ReadFile(executable)
	if err != nil || string(installed) != "new" {
		t.Fatalf("installed binary = %q, %v; want new", installed, err)
	}
}
