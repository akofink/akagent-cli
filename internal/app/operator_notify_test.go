package app

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// notifyEnv is a temporary store with notifications on and a stub
// terminal-notifier that records how it was run. The detached helper runs in
// process, so a command has finished notifying when it returns.
type notifyEnv struct {
	t       *testing.T
	state   string // XDG_STATE_HOME
	root    string // the akagent state root
	bin     string // first on PATH; holds the stub
	log     string
	started [][]string
}

type notifierCall struct {
	args  []string
	stdin string
	env   string
}

func newNotifyEnv(t *testing.T) *notifyEnv {
	t.Helper()
	state := webTestEnv(t)
	n := &notifyEnv{t: t, state: state, root: filepath.Join(state, "akagent"), bin: t.TempDir(), log: t.TempDir()}
	n.stub("exit 0")
	t.Setenv("PATH", n.bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("AKAGENT_OPERATOR_NOTIFY", "on")
	t.Setenv("CI", "")
	oldGOOS, oldStart, oldSelf, oldHome, oldFixed, oldTimeout := notifyGOOS, startDetached, selfPath, notifyUserHome, notifyFixedPaths, notifyTimeout
	t.Cleanup(func() {
		notifyGOOS, startDetached, selfPath, notifyUserHome, notifyFixedPaths, notifyTimeout = oldGOOS, oldStart, oldSelf, oldHome, oldFixed, oldTimeout
	})
	notifyGOOS = "darwin"
	notifyFixedPaths = nil
	notifyUserHome = func() (string, error) { return filepath.Join(state, "nobody"), nil }
	selfPath = func() (string, error) { return "/opt/akagent", nil }
	startDetached = func(argv []string) error {
		n.started = append(n.started, argv)
		runCommand(t, argv[1:])
		return nil
	}
	return n
}

// stub replaces terminal-notifier with a script that records its arguments, its
// stdin and its environment, then runs then.
func (n *notifyEnv) stub(then string) {
	n.t.Helper()
	script := "#!/bin/sh\n" +
		"d=$(mktemp -d " + shellQuote(n.log+"/call.XXXXXX") + ")\n" +
		"env > \"$d/env\"\n" +
		"for a in \"$@\"; do printf '%s\\0' \"$a\"; done > \"$d/args\"\n" +
		"case \"$1\" in -remove) : > \"$d/stdin\" ;; *) cat > \"$d/stdin\" ;; esac\n" +
		then + "\n"
	if err := os.WriteFile(filepath.Join(n.bin, "terminal-notifier"), []byte(script), 0o700); err != nil {
		n.t.Fatal(err)
	}
}

// calls returns how the stub was run since the last call to calls.
func (n *notifyEnv) calls() []notifierCall {
	n.t.Helper()
	dirs, err := filepath.Glob(filepath.Join(n.log, "call.*"))
	if err != nil {
		n.t.Fatal(err)
	}
	var out []notifierCall
	for _, dir := range dirs {
		read := func(name string) string {
			data, rerr := os.ReadFile(filepath.Join(dir, name))
			if rerr != nil {
				n.t.Fatal(rerr)
			}
			return string(data)
		}
		out = append(out, notifierCall{args: strings.Split(strings.TrimSuffix(read("args"), "\x00"), "\x00"), stdin: read("stdin"), env: read("env")})
		if err := os.RemoveAll(dir); err != nil {
			n.t.Fatal(err)
		}
	}
	return out
}

func (n *notifyEnv) run(args ...string) commandResult {
	n.t.Helper()
	res := runCommand(n.t, append([]string{"operator"}, args...))
	if res.code != 0 {
		n.t.Fatalf("operator %v = %d\n%s", args, res.code, res.stdout)
	}
	return res
}

func (n *notifyEnv) ask(dedupe, title string, extra ...string) string {
	n.t.Helper()
	n.run(n.askArgs(dedupe, title, extra...)...)
	return "ask-agent-one-" + dedupe
}

func (n *notifyEnv) askArgs(dedupe, title string, extra ...string) []string {
	return append([]string{"ask", "--from", "agent:one", "--type", "confirm", "--title", title, "--dedupe", dedupe}, extra...)
}

func (n *notifyEnv) revise(id, title string, extra ...string) {
	n.t.Helper()
	n.run(append([]string{"ask", "--from", "agent:one", "--type", "confirm", "--title", title, "--revise", id}, extra...)...)
}

// posted asserts that exactly one notification was shown since the last look.
func (n *notifyEnv) posted(id, title string) {
	n.t.Helper()
	calls := n.calls()
	if len(calls) != 1 {
		n.t.Fatalf("the notifier ran %d times, want once: %+v", len(calls), calls)
	}
	click := "exec /usr/bin/env " + shellQuote("XDG_STATE_HOME="+n.state) + " '/opt/akagent' operator web --detach --card '" + id + "'"
	want := []string{"-title", "An agent is waiting for you", "-subtitle", "from agent:one", "-group", "akagent-ask-" + notifyKey(id), "-execute", click}
	if !slices.Equal(calls[0].args, want) || calls[0].stdin != title {
		n.t.Fatalf("notifier got args %q and message %q\nwant args %q and message %q", calls[0].args, calls[0].stdin, want, title)
	}
}

func (n *notifyEnv) cleared(id string) {
	n.t.Helper()
	calls := n.calls()
	if len(calls) != 1 || !slices.Equal(calls[0].args, []string{"-remove", "akagent-ask-" + notifyKey(id)}) {
		n.t.Fatalf("want one removal for %s, the notifier got %+v", id, calls)
	}
}

func (n *notifyEnv) quiet() {
	n.t.Helper()
	if calls := n.calls(); len(calls) != 0 {
		n.t.Fatalf("the notifier ran: %+v", calls)
	}
}

func TestOperatorNotifyOncePerRevision(t *testing.T) {
	n := newNotifyEnv(t)
	id := n.ask("merge", "Merge PR 123?", "--blocking")
	n.posted(id, "Merge PR 123?")

	// A retried send is the same ask at the same revision.
	n.ask("merge", "Merge PR 123?", "--blocking")
	n.quiet()

	n.revise(id, "Merge PR 123 today?", "--blocking")
	n.posted(id, "Merge PR 123 today?")
	n.revise(id, "Merge PR 123 today?", "--blocking")
	n.quiet()

	// Reading the inbox says nothing new.
	n.run("list")
	n.quiet()

	// A second ask has its own.
	other := n.ask("deploy", "Deploy now?", "--blocking")
	n.posted(other, "Deploy now?")
}

func TestOperatorNotifyNonBlockingAsksShowNone(t *testing.T) {
	n := newNotifyEnv(t)
	id := n.ask("later", "Paint it blue?")
	n.ask("later", "Paint it blue?")
	n.revise(id, "Paint it green?")
	n.run("ask", "--from", "agent:one", "--type", "ack", "--title", "The build finished", "--dedupe", "built")
	n.run("withdraw", id, "--from", "agent:one")
	n.quiet()
	if len(n.started) != 0 {
		t.Fatalf("a helper was started for asks with nothing to show: %v", n.started)
	}
}

func TestOperatorNotifyFollowsBlockingAcrossRevisions(t *testing.T) {
	n := newNotifyEnv(t)
	id := n.ask("merge", "Merge?")
	n.quiet()
	n.revise(id, "Merge? I am stuck", "--blocking")
	n.posted(id, "Merge? I am stuck")
	n.revise(id, "Merge when you like")
	n.cleared(id)
	n.revise(id, "Merge? Stuck again", "--blocking")
	n.posted(id, "Merge? Stuck again")
}

func TestOperatorNotifyClearsWhenTheAskStopsWaiting(t *testing.T) {
	for name, end := range map[string]func(n *notifyEnv, id string){
		"withdrawn": func(n *notifyEnv, id string) { n.run("withdraw", id, "--from", "agent:one") },
		"answered":  func(n *notifyEnv, id string) { n.run("answer", id, "--choice", "y") },
		"dismissed": func(n *notifyEnv, id string) { n.run("dismiss", id) },
	} {
		t.Run(name, func(t *testing.T) {
			n := newNotifyEnv(t)
			id := n.ask("merge", "Merge?", "--blocking")
			n.posted(id, "Merge?")
			end(n, id)
			n.cleared(id)
			// Nothing is left behind, and a late retry of the send shows nothing.
			if _, err := os.Stat(filepath.Join(n.root, "operator-notify", notifyKey(id))); !os.IsNotExist(err) {
				t.Fatalf("the ask's record is still there: %v", err)
			}
			runCommand(t, append([]string{"operator"}, n.askArgs("merge", "Merge?", "--blocking")...))
			runCommand(t, []string{"operator", "notify", id})
			n.quiet()
		})
	}
}

func TestOperatorNotifyClearsWhenTheAskExpires(t *testing.T) {
	n := newNotifyEnv(t)
	expires := time.Now().Add(2 * time.Second).UTC().Truncate(time.Second).Add(time.Second)
	id := n.ask("soon", "Still there?", "--blocking", "--expires", expires.Format(time.RFC3339))
	n.posted(id, "Still there?")
	time.Sleep(time.Until(expires) + 100*time.Millisecond)
	n.run("list")
	n.cleared(id)
}

// What an agent wrote reaches the notifier as the message on stdin, or after
// fixed text, and reaches the click command not at all.
func TestOperatorNotifyKeepsAgentTextOutOfArgumentsAndTheClick(t *testing.T) {
	for _, title := range []string{
		"-execute",
		"-open https://example.com",
		"'; touch /tmp/owned; '",
		"$(touch /tmp/owned) `id`",
		"https://example.com/click-me",
		"[bracket] (paren) {brace} \"quote\"",
	} {
		t.Run(title, func(t *testing.T) {
			n := newNotifyEnv(t)
			id := n.ask("merge", title, "--blocking")
			n.posted(id, title)
		})
	}
}

func TestOperatorNotifyShowsTheTitleAndSenderOnly(t *testing.T) {
	n := newNotifyEnv(t)
	card := filepath.Join(t.TempDir(), "card.md")
	if err := os.WriteFile(card, []byte("the text of the card"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.run("ask", "--from", "agent:one", "--type", "poll", "--title", "Which day?", "--dedupe", "day", "--blocking",
		"--detail", "the detail line", "--option", "a=first label", "--option", "b=second label", "--artifact", card)
	calls := n.calls()
	if len(calls) != 1 || calls[0].stdin != "Which day?" {
		t.Fatalf("got %+v", calls)
	}
	all := strings.Join(calls[0].args, "\n") + calls[0].stdin
	for _, private := range []string{"the text of the card", "the detail line", "first label", "second label", card} {
		if strings.Contains(all, private) {
			t.Fatalf("the notification carries %q: %+v", private, calls[0])
		}
	}
}

// The asking agent's environment, its dispatched-agent markers included, does
// not reach the notifier or anything it starts on a click.
func TestOperatorNotifyRunsTheNotifierWithoutTheAgentsEnvironment(t *testing.T) {
	n := newNotifyEnv(t)
	t.Setenv("AKAGENT_TASK_ID", "some-task")
	t.Setenv("AKAGENT_EXECUTION_ID", "some-execution")
	t.Setenv("AGENT_INBOX_MODE", "unattended")
	t.Setenv("SOME_AGENT_TOKEN", "do-not-pass")
	n.ask("merge", "Merge?", "--blocking")
	calls := n.calls()
	if len(calls) != 1 {
		t.Fatalf("got %+v", calls)
	}
	for _, name := range []string{"AKAGENT_", "AGENT_INBOX_MODE", "SOME_AGENT_TOKEN", "XDG_STATE_HOME"} {
		if strings.Contains(calls[0].env, name) {
			t.Fatalf("the notifier's environment has %s:\n%s", name, calls[0].env)
		}
	}
}

func TestOperatorNotifyOffSwitches(t *testing.T) {
	for name, off := range map[string]func(t *testing.T, n *notifyEnv){
		"environment": func(t *testing.T, n *notifyEnv) { t.Setenv("AKAGENT_OPERATOR_NOTIFY", "off") },
		"marker file": func(t *testing.T, n *notifyEnv) {
			if err := os.MkdirAll(n.root, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(n.root, "operator-notify.disabled"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"a store that is not the user's own": func(t *testing.T, n *notifyEnv) { t.Setenv("AKAGENT_OPERATOR_NOTIFY", "") },
		"CI, even on the user's own store": func(t *testing.T, n *notifyEnv) {
			n.ownTheStore(t)
			t.Setenv("AKAGENT_OPERATOR_NOTIFY", "")
			t.Setenv("CI", "true")
		},
		"not a Mac":   func(t *testing.T, n *notifyEnv) { notifyGOOS = "linux" },
		"no notifier": func(t *testing.T, n *notifyEnv) { t.Setenv("PATH", t.TempDir()) },
	} {
		t.Run(name, func(t *testing.T) {
			n := newNotifyEnv(t)
			off(t, n)
			n.ask("merge", "Merge?", "--blocking")
			n.quiet()
			if len(n.started) != 0 {
				t.Fatalf("a helper was started: %v", n.started)
			}
		})
	}
}

func TestOperatorNotifyKillSwitch(t *testing.T) {
	n := newNotifyEnv(t)
	id := n.ask("merge", "Merge?", "--blocking")
	n.posted(id, "Merge?")
	t.Setenv("AKAGENT_OPERATOR", "off")
	operatorAskChanged(id, true)
	res := runCommand(t, []string{"operator", "notify", id})
	if res.code != 1 || !strings.Contains(res.stdout, "disabled") {
		t.Fatalf("helper with the kill switch on = %+v", res)
	}
	n.quiet()
}

func (n *notifyEnv) ownTheStore(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".local", "state", "akagent"), 0o700); err != nil {
		t.Fatal(err)
	}
	n.state = filepath.Join(home, ".local", "state")
	n.root = filepath.Join(n.state, "akagent")
	t.Setenv("XDG_STATE_HOME", n.state)
	notifyUserHome = func() (string, error) { return home, nil }
}

// With nothing set, notifications are on for the user's own store, and the
// click needs no help to find it. HOME is not what decides that.
func TestOperatorNotifyOnByDefaultForTheUsersOwnStore(t *testing.T) {
	n := newNotifyEnv(t)
	t.Setenv("AKAGENT_OPERATOR_NOTIFY", "")
	n.ownTheStore(t)
	n.ask("merge", "Merge?", "--blocking")
	calls := n.calls()
	if len(calls) != 1 || calls[0].args[len(calls[0].args)-1] != "exec '/opt/akagent' operator web --detach --card 'ask-agent-one-merge'" {
		t.Fatalf("got %+v", calls)
	}

	// A test that points HOME somewhere temporary has some other store.
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", t.TempDir())
	n.ask("merge", "Merge?", "--blocking")
	n.quiet()
}

// Homebrew's terminal-notifier is a script beside an app bundle. macOS only
// lets the bundle post when it is launched as itself, so that is how it is run.
func TestOperatorNotifyLaunchesAnAppBundleThroughLaunchServices(t *testing.T) {
	n := newNotifyEnv(t)
	cellar, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(cellar, "terminal-notifier.app")
	for _, dir := range []string{filepath.Join(bundle, "Contents", "MacOS"), filepath.Join(cellar, "bin")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cellar, "bin", "terminal-notifier"), []byte("#!/bin/sh\nexit 99\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(n.bin, "terminal-notifier")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(cellar, "bin", "terminal-notifier"), filepath.Join(n.bin, "terminal-notifier")); err != nil {
		t.Fatal(err)
	}
	// A stand-in for /usr/bin/open: it records the call and says what says holds.
	old := notifyOpenTool
	t.Cleanup(func() { notifyOpenTool = old })
	notifyOpenTool = filepath.Join(cellar, "open")
	open := func(says string) {
		t.Helper()
		script := "#!/bin/sh\n" +
			"d=$(mktemp -d " + shellQuote(n.log+"/call.XXXXXX") + ")\n" +
			"env > \"$d/env\"\n" +
			"for a in \"$@\"; do printf '%s\\0' \"$a\"; done > \"$d/args\"\n" +
			": > \"$d/stdin\"\n" +
			"out=$5\n" +
			"if [ \"$8\" = --stdin ]; then cat \"$9\" > \"$d/stdin\"; fi\n" +
			"printf '%s' " + shellQuote(says) + " > \"$out\"\n"
		if err := os.WriteFile(notifyOpenTool, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	open("Could not request notification permission")
	id := n.ask("merge", "Merge?", "--blocking")
	if calls := n.calls(); len(calls) != 1 {
		t.Fatalf("got %+v", calls)
	}
	// It said something, so nothing was shown, and a retried send tries again.
	open("")
	n.ask("merge", "Merge?", "--blocking")
	calls := n.calls()
	if len(calls) != 1 || calls[0].stdin != "Merge?" {
		t.Fatalf("got %+v", calls)
	}
	got := calls[0].args
	split := slices.Index(got, "--args")
	if split != 10 || !slices.Equal(got[:4], []string{"-W", "-n", "-g", "--stdout"}) || got[5] != "--stderr" || got[7] != "--stdin" || got[9] != bundle {
		t.Fatalf("open got %q", got)
	}
	click := "exec /usr/bin/env " + shellQuote("XDG_STATE_HOME="+n.state) + " '/opt/akagent' operator web --detach --card '" + id + "'"
	if want := []string{"-title", "An agent is waiting for you", "-subtitle", "from agent:one", "-group", "akagent-ask-" + notifyKey(id), "-execute", click}; !slices.Equal(got[split+1:], want) {
		t.Fatalf("the app got %q\nwant %q", got[split+1:], want)
	}

	n.run("withdraw", id, "--from", "agent:one")
	calls = n.calls()
	if len(calls) != 1 {
		t.Fatalf("got %+v", calls)
	}
	got = calls[0].args
	if split = slices.Index(got, "--args"); split < 0 || slices.Contains(got[:split], "--stdin") || !slices.Equal(got[split+1:], []string{"-remove", "akagent-ask-" + notifyKey(id)}) {
		t.Fatalf("open got %q", got)
	}
}

func TestOperatorNotifyFindsTheNotifierOffPATH(t *testing.T) {
	n := newNotifyEnv(t)
	t.Setenv("PATH", "/nonexistent")
	notifyFixedPaths = []string{filepath.Join(n.bin, "absent"), filepath.Join(n.bin, "terminal-notifier")}
	if got := findNotifier(); got != notifyFixedPaths[1] {
		t.Fatalf("found %q", got)
	}
}

// A notifier that fails changes nothing about the ask, and the ask is not
// counted as shown, so a retried send tries again.
func TestOperatorNotifyFailingNotifier(t *testing.T) {
	n := newNotifyEnv(t)
	n.stub("echo boom >&2; echo boom; exit 3")
	broken := runCommand(t, append([]string{"operator"}, n.askArgs("merge", "Merge?", "--blocking")...))
	if len(n.calls()) != 1 {
		t.Fatal("the notifier was not tried")
	}

	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("AKAGENT_OPERATOR_NOTIFY", "off")
	without := runCommand(t, append([]string{"operator"}, n.askArgs("merge", "Merge?", "--blocking")...))
	if broken != without || broken.code != 0 {
		t.Fatalf("a failing notifier changed the ask's result\nwith:    %+v\nwithout: %+v", broken, without)
	}

	t.Setenv("XDG_STATE_HOME", n.state)
	t.Setenv("AKAGENT_OPERATOR_NOTIFY", "on")
	n.stub("exit 0")
	id := n.ask("merge", "Merge?", "--blocking")
	n.posted(id, "Merge?")
}

func TestOperatorNotifyHangingNotifierIsStopped(t *testing.T) {
	n := newNotifyEnv(t)
	notifyTimeout = 500 * time.Millisecond
	n.stub("sleep 60")
	start := time.Now()
	id := n.ask("merge", "Merge?", "--blocking")
	if took := time.Since(start); took > 15*time.Second {
		t.Fatalf("the helper waited %v for a notifier that hangs", took)
	}
	n.posted(id, "Merge?")
	// It may have been shown before it hung, so it is not shown again.
	n.ask("merge", "Merge?", "--blocking")
	n.quiet()
}

// The command that asks only starts the helper. One that never finishes does
// not hold it.
func TestOperatorNotifyDoesNotWaitForTheHelper(t *testing.T) {
	n := newNotifyEnv(t)
	helper := filepath.Join(n.bin, "stuck-helper")
	pidFile := filepath.Join(n.log, "pid")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\necho $$ > "+shellQuote(pidFile+".tmp")+"\nmv "+shellQuote(pidFile+".tmp")+" "+shellQuote(pidFile)+"\nexec sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	selfPath = func() (string, error) { return helper, nil }
	startDetached = startDetachedProcess
	start := time.Now()
	n.ask("merge", "Merge?", "--blocking")
	took := time.Since(start)
	var pid int
	for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(20 * time.Millisecond) {
		if data, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
		if time.Now().After(deadline) {
			t.Fatal("the helper never started")
		}
	}
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
	if took > 10*time.Second {
		t.Fatalf("the ask took %v", took)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the helper should still be running: %v", err)
	}
}

func TestOperatorNotifyHelperRefusesAnythingButAnAskID(t *testing.T) {
	n := newNotifyEnv(t)
	for _, args := range [][]string{nil, {"-execute"}, {"ask-a; touch x"}, {"not-an-ask"}, {"ask-a", "ask-b"}} {
		res := runCommand(t, append([]string{"operator", "notify"}, args...))
		if res.code != 2 {
			t.Fatalf("notify %q = %+v", args, res)
		}
	}
	n.quiet()
}

// The click is run by /bin/sh with the desktop's short PATH and none of this
// shell's environment. It finds akagent by its absolute path, whatever
// characters that path has.
func TestOperatorNotifyClickRunsWithAShortPATH(t *testing.T) {
	n := newNotifyEnv(t)
	dir := filepath.Join(t.TempDir(), "it's a $HOME; dir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	self := filepath.Join(dir, "akagent")
	got := filepath.Join(n.log, "clicked")
	if err := os.WriteFile(self, []byte("#!/bin/sh\n{ for a in \"$@\"; do echo \"$a\"; done; echo \"store=$XDG_STATE_HOME\"; } > "+shellQuote(got)+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	selfPath = func() (string, error) { return self, nil }
	command, err := clickCommand(n.root, "ask-agent-one-merge")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	cmd.Dir = "/"
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	data, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if want := "operator\nweb\n--detach\n--card\nask-agent-one-merge\nstore=" + n.state + "\n"; string(data) != want {
		t.Fatalf("the click ran akagent with\n%s\nwant\n%s", data, want)
	}
}

func TestOperatorWebDetachStartsThePageAndReturns(t *testing.T) {
	webTestEnv(t)
	var argv []string
	old := startDetached
	t.Cleanup(func() { startDetached = old })
	startDetached = func(got []string) error { argv = got; return nil }
	oldSelf := selfPath
	t.Cleanup(func() { selfPath = oldSelf })
	selfPath = func() (string, error) { return "/opt/akagent", nil }

	code, out, opened := runOperatorWeb(t, openerOK, "--detach", "--card", "ask-agent-one-merge")
	if code != 0 || len(opened) != 0 || !strings.Contains(out, "started: true") || strings.Contains(out, "127.0.0.1") {
		t.Fatalf("code %d opened %v\n%s", code, opened, out)
	}
	if want := []string{"/opt/akagent", "operator", "web", "--detached", "--idle", "30m0s", "--card", "ask-agent-one-merge"}; !slices.Equal(argv, want) {
		t.Fatalf("started %q", argv)
	}
}

func TestOperatorWebDetachIsRefusedForAgents(t *testing.T) {
	for _, name := range []string{"AKAGENT_TASK_ID", "AKAGENT_EXECUTION_ID", "AGENT_INBOX_MODE"} {
		t.Run(name, func(t *testing.T) {
			webTestEnv(t)
			t.Setenv(name, "unattended")
			old := startDetached
			t.Cleanup(func() { startDetached = old })
			startDetached = func(argv []string) error {
				t.Fatalf("started %q", argv)
				return nil
			}
			for _, mode := range []string{"--detach", "--detached"} {
				code, out, opened := runOperatorWeb(t, openerOK, mode, "--card", "ask-agent-one-merge")
				if code != 1 || !strings.Contains(out, "refused") || !strings.Contains(out, name) || len(opened) != 0 {
					t.Fatalf("%s: code %d opened %v\n%s", mode, code, opened, out)
				}
			}
		})
	}
}

func TestOperatorWebCard(t *testing.T) {
	webTestEnv(t)
	code, out, opened := runOperatorWeb(t, openerOK, "--card", "ask-agent-one-merge")
	if code != 0 || len(opened) != 1 {
		t.Fatalf("code %d opened %v\n%s", code, opened, out)
	}
	launch, err := url.Parse(opened[0])
	if err != nil {
		t.Fatal(err)
	}
	params, err := url.ParseQuery(launch.Fragment)
	if err != nil || params.Get("c") != "ask-agent-one-merge" || params.Get("t") == "" {
		t.Fatalf("the browser got %q", opened[0])
	}
	for _, args := range [][]string{{"--card", "not-an-ask"}, {"--card", "ask-a b"}, {"--card", "ask-a&t=x"}, {"--detach", "--no-open"}, {"--detached", "--no-open"}, {"--detach", "--detached"}} {
		code, out, opened := runOperatorWeb(t, openerOK, args...)
		if code != 2 || !strings.Contains(out, "usage") || len(opened) != 0 {
			t.Fatalf("%v: code %d opened %v\n%s", args, code, opened, out)
		}
	}
}

func TestOperatorWebDetachedStopsWhenNoBrowserOpens(t *testing.T) {
	webTestEnv(t)
	old := openBrowser
	t.Cleanup(func() { openBrowser = old })
	openBrowser = func(string) error { return os.ErrNotExist }
	done := make(chan commandResult, 1)
	// No canceled context here: it has to return without serving.
	go func() { done <- runCommand(t, []string{"operator", "web", "--detached"}) }()
	select {
	case res := <-done:
		if res.code != 1 || strings.Contains(res.stdout, "#t=") {
			t.Fatalf("got %+v", res)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("a page nobody can open kept serving")
	}
}

// The whole click, with the real binary: the command returns at once, and the
// page it started outlives it, on the card, with only the desktop's PATH.
func TestOperatorWebDetachWithTheRealBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds akagent")
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("needs open or xdg-open")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "akagent")
	build := exec.Command("go", "build", "-o", bin, "github.com/akofink/akagent-cli/cmd/akagent")
	// Under the package's temporary HOME, go would download modules into it,
	// read-only, and TestMain could not remove them.
	build.Env = append(os.Environ(), "HOME="+userHome)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	// Stands in for the browser opener: records the address and the pid of the
	// page that ran it.
	got := filepath.Join(dir, "opened")
	opener := "#!/bin/sh\nprintf '%s %s\\n' \"$PPID\" \"$1\" > " + shellQuote(got+".tmp") + "\nmv " + shellQuote(got+".tmp") + " " + shellQuote(got) + "\n"
	for _, name := range []string{"open", "xdg-open"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(opener), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bin, "operator", "web", "--detach", "--card", "ask-agent-one-merge", "--idle", "1m")
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin:/usr/sbin:/sbin", "XDG_STATE_HOME=" + filepath.Join(dir, "state"), "HOME=" + dir}
	cmd.WaitDelay = 15 * time.Second
	// Output returns only once nothing holds the pipe, which is what the
	// notifier waits for.
	out, err := cmd.Output()
	var pid int
	var address string
	for deadline := time.Now().Add(20 * time.Second); pid == 0 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if data, rerr := os.ReadFile(got); rerr == nil {
			first, rest, _ := strings.Cut(strings.TrimSpace(string(data)), " ")
			pid, _ = strconv.Atoi(first)
			address = rest
		}
	}
	if pid > 1 {
		defer func() {
			_ = syscall.Kill(pid, syscall.SIGTERM)
			for i := 0; i < 100 && syscall.Kill(pid, 0) == nil; i++ {
				time.Sleep(50 * time.Millisecond)
			}
		}()
	}
	if err != nil || !strings.Contains(string(out), "started: true") {
		t.Fatalf("%v\n%s", err, out)
	}
	if pid <= 1 {
		t.Fatal("no page asked for a browser")
	}
	launch, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	params, err := url.ParseQuery(launch.Fragment)
	if err != nil || params.Get("c") != "ask-agent-one-merge" {
		t.Fatalf("the browser got %q", address)
	}
	body, _ := json.Marshal(map[string]string{"ticket": params.Get("t")})
	req, err := http.NewRequest(http.MethodPost, "http://"+launch.Host+"/api/session", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://"+launch.Host)
	res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("the page is not serving after the command returned: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("the page answered %s to its own ticket", res.Status)
	}
}
