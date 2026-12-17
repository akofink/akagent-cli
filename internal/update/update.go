package update

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

type Result struct {
	Source        string `json:"source"`
	Installed     string `json:"installed"`
	SourceBefore  string `json:"source_before"`
	SourceAfter   string `json:"source_after"`
	SourceChanged bool   `json:"source_changed"`
	Reinstalled   bool   `json:"reinstalled"`
}

type Error struct {
	Category  string
	Message   string
	Retryable bool
	Recovery  string
}

const commandTimeout = 5 * time.Minute

const buildRevisionFlag = "-X=github.com/akofink/akagent-cli/internal/app.buildRevision="

type commandRunner func(dir string, env []string, name string, args ...string) ([]byte, error)

func Run(sourceDir, executable string) (Result, *Error) {
	return run(sourceDir, executable, execute)
}

func run(sourceDir, executable string, runner commandRunner) (Result, *Error) {
	if runtime.GOOS == "windows" {
		return Result{}, &Error{
			Category: "capability",
			Message:  "Source-managed self-update is not supported on Windows",
			Recovery: "Build the latest checkout and replace akagent after the current process exits",
		}
	}

	sourceDir, err := filepath.Abs(sourceDir)
	if err != nil {
		return Result{}, internalError("Resolve the source checkout", "Retry `akagent update --source <path>`")
	}
	if _, err := os.Stat(filepath.Join(sourceDir, ".git")); err != nil {
		return Result{}, &Error{
			Category: "not_found",
			Message:  fmt.Sprintf("Akagent source checkout not found at %s", sourceDir),
			Recovery: fmt.Sprintf("Clone `https://github.com/akofink/akagent-cli` to `%s` or pass `--source <path>`", sourceDir),
		}
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return Result{}, internalError("Resolve the installed binary", "Reinstall akagent through machine setup")
	}
	// Replace the link target, not an alias such as `aka` that invoked the binary.
	if info, err := os.Lstat(executable); err == nil && info.Mode()&os.ModeSymlink != 0 {
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return Result{}, internalError("Resolve the installed binary", "Reinstall akagent through machine setup")
		}
	}
	updateLock := flock.New(executable + ".update.lock")
	locked, err := updateLock.TryLock()
	if err != nil {
		return Result{}, internalError("Lock the installed binary", "Retry `akagent update`")
	}
	if !locked {
		return Result{}, &Error{
			Category:  "retryable",
			Message:   "Another akagent update is already running",
			Retryable: true,
			Recovery:  "Wait for the active update, then retry `akagent update`",
		}
	}
	defer func() { _ = updateLock.Unlock() }()

	status, commandErr := runner(sourceDir, nil, "git", "status", "--porcelain")
	if commandErr != nil {
		return Result{}, internalError("Inspect the source checkout", fmt.Sprintf("Run `git -C %q status`", sourceDir))
	}
	if len(strings.TrimSpace(string(status))) > 0 {
		return Result{}, &Error{
			Category: "conflict",
			Message:  "Akagent source checkout has uncommitted changes",
			Recovery: fmt.Sprintf("Clean or commit changes in `%s`, then retry `akagent update`", sourceDir),
		}
	}

	branch, commandErr := runner(sourceDir, nil, "git", "branch", "--show-current")
	if commandErr != nil {
		return Result{}, internalError("Inspect the source branch", fmt.Sprintf("Run `git -C %q branch --show-current`", sourceDir))
	}
	if strings.TrimSpace(string(branch)) != "main" {
		return Result{}, &Error{
			Category: "conflict",
			Message:  "Akagent source checkout is not on main",
			Recovery: fmt.Sprintf("Switch `%s` to main, then retry `akagent update`", sourceDir),
		}
	}

	before, commandErr := revision(sourceDir, runner)
	if commandErr != nil {
		return Result{}, internalError("Read the installed source revision", fmt.Sprintf("Run `git -C %q rev-parse HEAD`", sourceDir))
	}
	if _, commandErr := runner(sourceDir, nil, "git", "fetch", "origin"); commandErr != nil {
		return Result{}, &Error{
			Category:  "retryable",
			Message:   "Failed to fetch akagent updates",
			Retryable: true,
			Recovery:  "Check network and GitHub access, then retry `akagent update`",
		}
	}
	if _, commandErr := runner(sourceDir, nil, "git", "merge", "--ff-only", "origin/main"); commandErr != nil {
		return Result{}, &Error{
			Category: "conflict",
			Message:  "Local akagent main cannot fast-forward to origin/main",
			Recovery: fmt.Sprintf("Inspect `git -C %q status` and reconcile main without discarding work", sourceDir),
		}
	}
	after, commandErr := revision(sourceDir, runner)
	if commandErr != nil {
		return Result{}, internalError("Read the updated source revision", fmt.Sprintf("Run `git -C %q rev-parse HEAD`", sourceDir))
	}

	installDir := filepath.Dir(executable)
	temporary, err := os.CreateTemp(installDir, ".akagent-update-*")
	if err != nil {
		return Result{}, &Error{
			Category: "capability",
			Message:  fmt.Sprintf("Cannot write an update beside %s", executable),
			Recovery: "Reinstall akagent to a user-writable directory such as `~/.local/bin`",
		}
	}
	temporaryPath := temporary.Name()
	if err := temporary.Close(); err != nil {
		_ = os.Remove(temporaryPath)
		return Result{}, internalError("Prepare the updated binary", "Retry `akagent update`")
	}
	defer func() { _ = os.Remove(temporaryPath) }()

	worktreeParent, err := os.MkdirTemp("", "akagent-update-source-*")
	if err != nil {
		return Result{}, internalError("Create an isolated source directory", "Retry `akagent update`")
	}
	defer func() { _ = os.RemoveAll(worktreeParent) }()
	worktreeDir := filepath.Join(worktreeParent, "checkout")
	if _, commandErr := runner(sourceDir, nil, "git", "worktree", "add", "--detach", worktreeDir, after); commandErr != nil {
		return Result{}, internalError("Create an isolated source checkout", fmt.Sprintf("Run `git -C %q worktree prune`, then retry `akagent update`", sourceDir))
	}
	worktreeAdded := true
	removeWorktree := func() error {
		if !worktreeAdded {
			return nil
		}
		_, removeErr := runner(sourceDir, nil, "git", "worktree", "remove", "--force", worktreeDir)
		if removeErr == nil {
			worktreeAdded = false
		}
		return removeErr
	}
	defer func() { _ = removeWorktree() }()

	// Asked before building, because this is what selects or downloads the Go
	// that go.mod requires, and a host that cannot provide it needs to hear which.
	// Asked in the source checkout, and the build then runs that Go directly: a
	// version-manager shim on PATH picks its Go from the working directory or
	// from any file argument, and -o names a file beside the installed binary.
	goRoot, commandErr := runner(sourceDir, sanitizedGoEnvironment(), "go", "env", "GOROOT")
	if commandErr != nil {
		return Result{}, goUnavailableError(filepath.Join(worktreeDir, "go.mod"))
	}
	if output, commandErr := runner(worktreeDir, sanitizedGoEnvironment(), goBinary(goRoot), "build", "-ldflags", buildRevisionFlag+after, "-o", temporaryPath, "./cmd/akagent"); commandErr != nil {
		return Result{}, &Error{
			Category: "internal",
			Message:  buildFailureMessage(output, commandErr),
			Recovery: fmt.Sprintf("Run `cd %q && go test ./... && go build ./cmd/akagent`", sourceDir),
		}
	}
	if err := removeWorktree(); err != nil {
		return Result{}, &Error{
			Category: "partial",
			Message:  "Built akagent but could not remove its temporary source worktree",
			Recovery: fmt.Sprintf("Run `git -C %q worktree prune`, then retry `akagent update`", sourceDir),
		}
	}
	if err := os.Chmod(temporaryPath, 0o755); err != nil {
		return Result{}, internalError("Make the updated binary executable", "Retry `akagent update`")
	}
	if err := os.Rename(temporaryPath, executable); err != nil {
		return Result{}, &Error{
			Category: "capability",
			Message:  fmt.Sprintf("Cannot replace the installed binary at %s", executable),
			Recovery: "Reinstall akagent to a user-writable directory such as `~/.local/bin`",
		}
	}

	return Result{
		Source:        sourceDir,
		Installed:     executable,
		SourceBefore:  before,
		SourceAfter:   after,
		SourceChanged: before != after,
		Reinstalled:   true,
	}, nil
}

func execute(dir string, env []string, name string, args ...string) ([]byte, error) {
	return executeWithTimeout(commandTimeout, dir, env, name, args...)
}

func executeWithTimeout(timeout time.Duration, dir string, env []string, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, name, args...)
	command.Dir = dir
	if env != nil {
		command.Env = env
	}
	return command.CombinedOutput()
}

// goBinary is the go command of the GOROOT that `go env GOROOT` printed. The
// output is combined, so lines about a toolchain download can come first. With
// no usable answer the build falls back to the go on PATH.
func goBinary(goRootOutput []byte) string {
	lines := strings.Split(strings.TrimSpace(string(goRootOutput)), "\n")
	root := strings.TrimSpace(lines[len(lines)-1])
	if !filepath.IsAbs(root) {
		return "go"
	}
	binary := filepath.Join(root, "bin", "go")
	if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "go"
	}
	return binary
}

var (
	urlUserinfo = regexp.MustCompile(`://[^/\s@"']+@`)
	urlQuery    = regexp.MustCompile(`(://[^\s"'?]*)\?[^\s"']*`)
)

const maxBuildOutput = 2000

// buildFailureMessage adds the end of the build's output, where Go says what
// failed, without the parts of a URL that can carry a proxy credential.
func buildFailureMessage(output []byte, buildErr error) string {
	detail := urlUserinfo.ReplaceAllString(string(output), "://***@")
	detail = strings.TrimSpace(urlQuery.ReplaceAllString(detail, "$1?***"))
	if detail == "" {
		detail = buildErr.Error()
	} else if len(detail) > maxBuildOutput {
		detail = detail[len(detail)-maxBuildOutput:]
		if _, rest, found := strings.Cut(detail, "\n"); found {
			detail = rest
		}
		detail = "...\n" + strings.ToValidUTF8(detail, "")
	}
	return "Failed to build the updated akagent binary: " + detail
}

// goLine matches the go directive of a go.mod. Only a plain version is taken
// from it, because it ends up in a command the operator may paste.
var goLine = regexp.MustCompile(`(?m)^go ([0-9]+\.[0-9]+(?:\.[0-9]+)?)[ \t\r]*$`)

// goUnavailableError leaves out the go command's own output, which can carry a
// proxy address with credentials.
func goUnavailableError(goMod string) *Error {
	data, _ := os.ReadFile(goMod)
	match := goLine.FindSubmatch(data)
	if match == nil {
		return &Error{
			Category: "capability",
			Message:  "This host has no Go that can build the updated akagent; the installed binary is unchanged",
			Recovery: "Install the Go version that akagent's go.mod requires from https://go.dev/dl/, put it first on PATH, then retry `akagent update`",
		}
	}
	return &Error{
		Category: "capability",
		Message:  fmt.Sprintf("The updated akagent builds with Go %s or newer, and this host could not provide it; the installed binary is unchanged", match[1]),
		Recovery: fmt.Sprintf("Install Go %[1]s or newer from https://go.dev/dl/, put it first on PATH, then retry `akagent update`. With Go 1.21 or newer and access to the Go module proxy, run `PATH=\"$(GOTOOLCHAIN=go%[1]s go env GOROOT)/bin:$PATH\" akagent update`", match[1]),
	}
}

// sanitizedGoEnvironment drops inherited Go root and toolchain settings, which
// can make a go binary compile against another version's standard library. The
// only choice left open is the one go.mod makes: with GOTOOLCHAIN=auto, a host
// Go older than the go line is replaced by a complete toolchain of that
// version, compiler and standard library together.
func sanitizedGoEnvironment() []string {
	environment := os.Environ()
	sanitized := make([]string, 0, len(environment)+2)
	for _, entry := range environment {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GOROOT", "GOTOOLDIR", "GOTOOLCHAIN", "GOENV":
			continue
		default:
			sanitized = append(sanitized, entry)
		}
	}
	return append(sanitized, "GOENV=off", "GOTOOLCHAIN=auto")
}

func revision(sourceDir string, runner commandRunner) (string, error) {
	revision, err := runner(sourceDir, nil, "git", "rev-parse", "HEAD")
	return strings.TrimSpace(string(revision)), err
}

func internalError(action, recovery string) *Error {
	return &Error{
		Category: "internal",
		Message:  fmt.Sprintf("Failed to %s", strings.ToLower(action)),
		Recovery: recovery,
	}
}
