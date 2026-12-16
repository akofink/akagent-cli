package app

// A Mac notification for each blocking ask, so the operator learns that an
// agent is waiting without keeping a view open.
//
// The command that stored, revised or closed an ask starts `operator notify
// <ask-id>` as a detached process and moves on: it never waits for the
// notifier, and nothing the notifier does reaches its output or exit code. The
// helper reads the ask as it is stored now and brings its notification in line:
// one for a revision that has had none, none for an ask that no longer waits.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
	"github.com/akofink/akagent-cli/internal/store"
	"golang.org/x/sys/unix"
)

const (
	// notifySwitchEnv set to off turns notifications off for commands run with
	// it. Set to on, it allows them in CI and for a store other than the user's
	// own, which are otherwise quiet.
	notifySwitchEnv = "AKAGENT_OPERATOR_NOTIFY"
	// notifyMarkerFile in the state root turns notifications off.
	notifyMarkerFile = "operator-notify.disabled"
	// notifyDirName in the state root holds which revision of each waiting ask
	// has had its notification.
	notifyDirName = "operator-notify"

	notifyHeading = "An agent is waiting for you"
)

// Test seams.
var (
	notifyGOOS     = runtime.GOOS
	notifyUserHome = func() (string, error) {
		u, err := user.Current()
		if err != nil {
			return "", err
		}
		return u.HomeDir, nil
	}
	notifyFixedPaths = []string{"/opt/homebrew/bin/terminal-notifier", "/usr/local/bin/terminal-notifier"}
	notifyOpenTool   = "/usr/bin/open"
	notifyTimeout    = 10 * time.Second
	selfPath         = os.Executable
	startDetached    = startDetachedProcess
)

// findNotifier returns terminal-notifier's path, or "". The fixed paths are
// where Homebrew puts it, for an agent whose PATH leaves them out.
func findNotifier() string {
	if path, err := exec.LookPath("terminal-notifier"); err == nil && filepath.IsAbs(path) {
		return path
	}
	for _, path := range notifyFixedPaths {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return path
		}
	}
	return ""
}

// notifierApp returns the app bundle that notifier belongs to, or "" when it is
// a plain program. Homebrew links a script in bin/ beside the bundle.
func notifierApp(notifier string) string {
	resolved, err := filepath.EvalSymlinks(notifier)
	if err != nil {
		return ""
	}
	dir := filepath.Dir(resolved)
	for _, app := range []string{filepath.Join(filepath.Dir(dir), "terminal-notifier.app"), filepath.Dir(filepath.Dir(dir))} {
		if strings.HasSuffix(app, ".app") {
			if info, err := os.Stat(filepath.Join(app, "Contents", "MacOS")); err == nil && info.IsDir() {
				return app
			}
		}
	}
	return ""
}

// ownStateRoot reports whether root is the state root of the logged-in user's
// own inbox. The home directory comes from the user database, so a test that
// points HOME or XDG_STATE_HOME at a temporary directory is somewhere else.
func ownStateRoot(root string) bool {
	home, err := notifyUserHome()
	if err != nil || home == "" {
		return false
	}
	own, err := os.Stat(filepath.Join(home, ".local", "state", "akagent"))
	if err != nil {
		return false
	}
	got, err := os.Stat(root)
	return err == nil && os.SameFile(own, got)
}

// notifierFor says whether this process should handle notifications at all, and
// with which state root and notifier.
func notifierFor() (root, notifier string, ok bool) {
	if notifyGOOS != "darwin" || !operator.CheckSwitch().Enabled {
		return "", "", false
	}
	root, err := store.StateRoot()
	if err != nil {
		return "", "", false
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(notifySwitchEnv))) {
	case "off", "0", "false", "no", "disabled":
		return "", "", false
	case "on":
	default:
		if os.Getenv("CI") != "" || !ownStateRoot(root) {
			return "", "", false
		}
	}
	if _, err := os.Lstat(filepath.Join(root, notifyMarkerFile)); !errors.Is(err, fs.ErrNotExist) {
		return "", "", false
	}
	if notifier = findNotifier(); notifier == "" {
		return "", "", false
	}
	return root, notifier, true
}

// notifyKey names an ask in file names and notification groups. Ask ids differ
// by case, which a Mac file system does not.
func notifyKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:16])
}

func validAskID(id string) bool {
	return strings.HasPrefix(id, "ask-") && operator.ValidAddress(id)
}

// operatorAskChanged is the service's AskChanged hook.
func operatorAskChanged(id string, blocking bool) {
	root, _, ok := notifierFor()
	if !ok || !validAskID(id) {
		return
	}
	if !blocking {
		// Nothing to show, and nothing to clear unless one was shown.
		if _, err := os.Lstat(filepath.Join(root, notifyDirName, notifyKey(id))); err != nil {
			return
		}
	}
	self, err := selfPath()
	if err != nil {
		return
	}
	_ = startDetached([]string{self, "operator", "notify", id})
}

// startDetachedProcess starts argv in its own session, with no terminal, none
// of this process's standard streams and none of its other descriptors, so
// whoever is reading this command's output, or waiting on anything else it was
// started with, is not kept waiting and ending it does not end argv.
func startDetachedProcess(argv []string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := startWithoutInheritedDescriptors(cmd); err != nil {
		return err
	}
	// Reaps it when this process lives on, as the view and the page do.
	go func() { _ = cmd.Wait() }()
	return nil
}

var inheritedDescriptors sync.Mutex

// startWithoutInheritedDescriptors starts cmd. Go keeps the files it opens
// itself out of a new process, but not a descriptor this process got from its
// own parent, so those are marked close-on-exec for the length of the start.
func startWithoutInheritedDescriptors(cmd *exec.Cmd) error {
	inheritedDescriptors.Lock()
	defer inheritedDescriptors.Unlock()
	var names []string
	if dir, err := os.Open("/dev/fd"); err == nil {
		names, _ = dir.Readdirnames(-1)
		_ = dir.Close()
	}
	for _, name := range names {
		fd, err := strconv.ParseUint(name, 10, 31)
		if err != nil || fd < 3 {
			continue
		}
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err != nil || flags&unix.FD_CLOEXEC != 0 {
			continue
		}
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, flags|unix.FD_CLOEXEC); err == nil {
			defer func() { _, _ = unix.FcntlInt(uintptr(fd), unix.F_SETFD, flags) }()
		}
	}
	return cmd.Start()
}

// operatorNotify is the detached helper. It is not in the usage text.
func operatorNotify(args []string, stdout io.Writer) int {
	if len(args) != 1 || !validAskID(args[0]) {
		return writeError(stdout, "usage", "Usage: akagent operator notify <ask-id>", false, "akagent runs this itself after an ask changes")
	}
	if err := syncNotification(args[0]); err != nil {
		return writeError(stdout, "internal", "The notification could not be updated: "+operator.Neutralize(err.Error(), 200), true, "The ask itself is not affected")
	}
	return 0
}

func syncNotification(id string) (err error) {
	root, notifier, ok := notifierFor()
	if !ok {
		return nil
	}
	dir := filepath.Join(root, notifyDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// One helper at a time, so two for the same ask cannot both post, and one
	// that clears cannot run ahead of one that is still posting.
	lock, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	svc, err := openOperator()
	if err != nil {
		return err
	}
	it, waiting, err := svc.Waiting(id)
	if err != nil {
		return err
	}
	shown := filepath.Join(dir, notifyKey(id))
	group := "akagent-ask-" + notifyKey(id)
	if !waiting {
		if _, serr := os.Lstat(shown); errors.Is(serr, fs.ErrNotExist) {
			return nil
		}
		// Best effort: a click on one that stays says the card is gone.
		_ = runNotifier(notifier, "", "-remove", group)
		return os.Remove(shown)
	}
	version := fmt.Sprintf("%d %d\n", it.Revision, it.CreatedAt.UnixNano())
	if had, rerr := os.ReadFile(shown); rerr == nil && string(had) == version {
		return nil
	}
	click, err := clickCommand(root, id)
	if err != nil {
		return err
	}
	// The title is the message, on stdin: the notifier parses its arguments, and
	// nothing an agent wrote may be read as one. The sender follows fixed text.
	// The notification can be read over a shoulder, so it has nothing else.
	title := operator.Neutralize(it.Title, operator.MaxTitleRunes)
	sender := it.FromName
	if sender == "" {
		sender = it.From
	}
	perr := runNotifier(notifier, title,
		"-title", notifyHeading,
		"-subtitle", "from "+operator.Neutralize(sender, 80),
		"-group", group,
		"-execute", click)
	// One that ran out of time may still have been shown. One that failed was
	// not, so a retried ask tries again.
	if perr != nil && !errors.Is(perr, context.DeadlineExceeded) {
		return perr
	}
	return os.WriteFile(shown, []byte(version), 0o600)
}

// runNotifier runs terminal-notifier with args, and message on its stdin when
// there is one.
//
// An app bundle is launched through LaunchServices. macOS attributes a program
// run directly to the app responsible for it, here whatever terminal the agent
// is in, and refuses the notifier permission that it grants the same bundle
// launched as itself.
func runNotifier(notifier, message string, args ...string) (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, notifier, args...)
	var said string
	if app := notifierApp(notifier); app != "" {
		// open hands the app files for its streams, and does not pass on how it
		// exited. The notifier says nothing when it did what it was asked.
		dir, derr := os.MkdirTemp("", "akagent-notify-")
		if derr != nil {
			return derr
		}
		defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
		in, out := filepath.Join(dir, "message"), filepath.Join(dir, "output")
		if werr := os.WriteFile(in, []byte(message), 0o600); werr != nil {
			return werr
		}
		if werr := os.WriteFile(out, nil, 0o600); werr != nil {
			return werr
		}
		said = out
		openArgs := []string{"-W", "-n", "-g", "--stdout", out, "--stderr", out}
		if message != "" {
			openArgs = append(openArgs, "--stdin", in)
		}
		openArgs = append(append(openArgs, app, "--args"), args...)
		cmd = exec.CommandContext(ctx, notifyOpenTool, openArgs...)
	} else if message != "" {
		cmd.Stdin = strings.NewReader(message)
	}
	cmd.Dir = "/"
	cmd.Env = notifierEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil && said != "" {
		data, rerr := os.ReadFile(said)
		if rerr != nil {
			return rerr
		}
		if text := strings.TrimSpace(string(data)); text != "" {
			return errors.New(operator.Neutralize(text, 200))
		}
	}
	return err
}

// notifierEnv is the notifier's whole environment. It is built up rather than
// inherited, so none of the asking agent's variables, its dispatched-agent
// markers included, can reach whatever handles the click.
func notifierEnv() []string {
	env := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=en_US.UTF-8"}
	for _, name := range []string{"HOME", "USER", "LOGNAME", "TMPDIR"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// clickCommand is what a click runs, through /bin/sh with a short PATH and the
// desktop session's environment: akagent by an absolute path, starting the page
// on the ask. A notification can outlive the build that posted it, so there are
// two paths and the first that can be run is: this akagent and the installed
// one, in the logged-in user's ~/.local/bin. The installed one comes first for
// the user's own inbox. Nothing from the ask is in the command but its
// validated id; the rest is those paths and, for a store other than the user's
// own, where that store is.
func clickCommand(root, id string) (string, error) {
	self, err := selfPath()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(self) || !validAskID(id) {
		return "", errors.New("no absolute akagent path or valid ask id for the click")
	}
	own := ownStateRoot(root)
	paths := []string{shellQuote(self)}
	if home, herr := notifyUserHome(); herr == nil && filepath.IsAbs(home) {
		if installed := filepath.Join(home, ".local", "bin", "akagent"); installed != self {
			if own {
				paths = []string{shellQuote(installed), shellQuote(self)}
			} else {
				paths = append(paths, shellQuote(installed))
			}
		}
	}
	run := "exec "
	if !own {
		run += "/usr/bin/env " + shellQuote("XDG_STATE_HOME="+filepath.Dir(root)) + " "
	}
	run += `"$a" operator web --detach --card ` + shellQuote(id)
	return "for a in " + strings.Join(paths, " ") + `; do if [ -f "$a" ] && [ -x "$a" ]; then ` + run + "; fi; done; exit 127", nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
