package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

type routeRunner struct {
	machines string
	reply    string
	err      error
	calls    [][]string
}

func (r *routeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := append([]string{name}, args...)
	r.calls = append(r.calls, call)
	if len(args) > 1 && args[0] == "machine" {
		if r.machines == "" {
			return nil, errors.New("hc is not installed")
		}
		return []byte(r.machines), nil
	}
	return []byte(r.reply), r.err
}

var (
	peerAddress = "workflow:v1:" + strings.Repeat("a", 64)
	ownAddress  = "workflow:v1:" + strings.Repeat("b", 64)
)

const twoMachines = `{"machines":[{"name":"mac","host":"akmac","state":"connected"},{"name":"akpi5","host":"akpi5","state":"disconnected"}]}`

func setupRouteTest(t *testing.T, runner *routeRunner) {
	t.Helper()
	setupTaskCommandTest(t)
	previousRunner, previousHost := messageRunner, messageHostname
	messageRunner = runner
	messageHostname = func() (string, error) { return "akwin.home.arpa", nil }
	t.Cleanup(func() { messageRunner, messageHostname = previousRunner, previousHost })
}

func routedSend(to, from, text string) []string {
	return []string{"message", "send", "--to", to, "--from", from, "--id", "reply-1", "--text", text, "--reply-to", "asked-1", "--format", "json"}
}

func TestMessageSendToAnotherMachineRunsThereWithSenderMarked(t *testing.T) {
	const text = "it's \"quoted\" $(touch /tmp/no); `x` \\ --to\nsecond line"
	receipt, err := json.Marshal(messageSendResult{Message: messageView{ID: "reply-1", To: peerAddress, From: ownAddress + "@akwin"}, Created: true})
	if err != nil {
		t.Fatal(err)
	}
	runner := &routeRunner{machines: twoMachines, reply: string(receipt)}
	setupRouteTest(t, runner)
	before := snapshotTree(t, os.Getenv("XDG_STATE_HOME"))

	// Matched by the machine's host name, delivered under hc's name for it.
	result := runCommand(t, routedSend(peerAddress+"@akmac", ownAddress, text))
	if result.code != 0 || !strings.Contains(result.stdout, peerAddress+"@akmac") {
		t.Fatalf("send = (%d, %q)", result.code, result.stdout)
	}
	want := []string{"hc", "exec", "--on", "mac", "--timeout", "8", "--env", "AKAGENT_COLLECTS=1", "--", "akagent", "message", "send",
		"--to", peerAddress, "--from", ownAddress, "--from-machine", "akwin", "--id", "reply-1", "--text", text, "--format", "json", "--reply-to", "asked-1"}
	if len(runner.calls) != 2 || !slices.Equal(runner.calls[1], want) {
		t.Fatalf("calls = %q", runner.calls)
	}
	if after := snapshotTree(t, os.Getenv("XDG_STATE_HOME")); !slices.Equal(before, after) {
		t.Fatalf("a routed send wrote here:\n%v\n%v", before, after)
	}
}

func TestMessageSendFromAnotherMachineMarksTheSender(t *testing.T) {
	setupRouteTest(t, &routeRunner{})
	for id, test := range map[string]struct{ from, want string }{
		"bare":     {ownAddress, ownAddress + "@akmac"},
		"borrowed": {ownAddress + "@akwin", ownAddress + "@akmac"},
	} {
		args := []string{"message", "send", "--to", peerAddress, "--from", test.from, "--from-machine", "akmac", "--id", id, "--text", "hi", "--format", "json"}
		for range 2 { // an identical retry is not a conflict
			result := runCommand(t, args)
			if result.code != 0 || !strings.Contains(result.stdout, `"`+test.want+`"`) {
				t.Fatalf("%s: send = (%d, %q)", id, result.code, result.stdout)
			}
		}
	}
	named := runCommand(t, []string{"message", "send", "--to", peerAddress, "--from", "task:lead", "--from-machine", "akmac", "--id", "named", "--text", "hi"})
	if named.code != 1 || !strings.Contains(named.stdout, "category: refused") {
		t.Fatalf("send = (%d, %q)", named.code, named.stdout)
	}
	bad := runCommand(t, []string{"message", "send", "--to", peerAddress, "--from", ownAddress, "--from-machine", "a@b", "--id", "bad", "--text", "hi"})
	if bad.code != 2 {
		t.Fatalf("send = (%d, %q)", bad.code, bad.stdout)
	}
}

func TestMessageSendToThisMachineStaysHere(t *testing.T) {
	runner := &routeRunner{}
	setupRouteTest(t, runner)
	result := runCommand(t, routedSend(peerAddress+"@AKWIN", ownAddress, "hi"))
	if result.code != 0 || len(runner.calls) != 0 || strings.Contains(result.stdout, "@") {
		t.Fatalf("send = (%d, %q), calls %q", result.code, result.stdout, runner.calls)
	}
	read := runCommand(t, []string{"message", "read", "reply-1", "--inbox", peerAddress})
	if read.code != 0 {
		t.Fatalf("read = (%d, %q)", read.code, read.stdout)
	}
	// Only workflow addresses route: an at sign elsewhere is part of the name.
	other := runCommand(t, []string{"message", "send", "--to", "inbox:a@b", "--from", ownAddress, "--id", "other-1", "--text", "hi"})
	if other.code != 0 || len(runner.calls) != 0 {
		t.Fatalf("send = (%d, %q), calls %q", other.code, other.stdout, runner.calls)
	}
}

func TestMessageSendFailuresSayWhatWasStored(t *testing.T) {
	for name, test := range map[string]struct {
		machine string
		runner  routeRunner
		want    []string
		calls   int
	}{
		"no hc":        {"akmac", routeRunner{}, []string{"category: not_connected", "nothing was sent", "cannot list"}, 1},
		"unknown":      {"elsewhere", routeRunner{machines: twoMachines}, []string{"category: not_connected", "no machine of that name"}, 1},
		"disconnected": {"akpi5", routeRunner{machines: twoMachines}, []string{"category: not_connected", "disconnected"}, 1},
		"ambiguous": {"box", routeRunner{machines: `{"machines":[{"name":"one","host":"box","state":"connected"},{"name":"two","host":"box","state":"connected"}]}`},
			[]string{"category: not_connected", "more than one"}, 1},
		"refused there": {"mac", routeRunner{machines: twoMachines, err: errors.New("exit status 1"), reply: "error:\n  category: conflict\n  message: used\n  retryable: false\n"},
			[]string{"category: conflict", "message: used"}, 2},
		"old build there": {"mac", routeRunner{machines: twoMachines, err: errors.New("exit status 2"), reply: "error:\n  category: usage\n  message: \"Usage: akagent message send --to <recipient>\"\n"},
			[]string{"category: outdated", "nothing was stored", "akagent update"}, 2},
		"link lost":    {"mac", routeRunner{machines: twoMachines, err: errors.New("exit status 1")}, []string{"category: unconfirmed", "may or may not"}, 2},
		"other output": {"mac", routeRunner{machines: twoMachines, reply: `{}`}, []string{"category: unconfirmed"}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			runner := test.runner
			setupRouteTest(t, &runner)
			before := snapshotTree(t, os.Getenv("XDG_STATE_HOME"))
			result := runCommand(t, routedSend(peerAddress+"@"+test.machine, ownAddress, "hi"))
			if result.code != 1 || len(runner.calls) != test.calls {
				t.Fatalf("send = (%d, %q), calls %q", result.code, result.stdout, runner.calls)
			}
			for _, want := range test.want {
				if !strings.Contains(result.stdout, want) {
					t.Fatalf("output %q lacks %q", result.stdout, want)
				}
			}
			// Without a receipt the message may be there, so its answer is looked for.
			unconfirmed := slices.Contains(test.want, "category: unconfirmed")
			if after := snapshotTree(t, os.Getenv("XDG_STATE_HOME")); !unconfirmed && !slices.Equal(before, after) {
				t.Fatalf("a failed send wrote here:\n%v\n%v", before, after)
			}
		})
	}
}

func TestMessageSendRefusesWhatItCannotRoute(t *testing.T) {
	runner := &routeRunner{machines: twoMachines}
	setupRouteTest(t, runner)
	before := snapshotTree(t, os.Getenv("XDG_STATE_HOME"))
	for _, suffix := range []string{"@", "@akofink@akmac", "@akmac:22", "@-mac"} {
		result := runCommand(t, routedSend(peerAddress+suffix, ownAddress, "hi"))
		if result.code != 2 || !strings.Contains(result.stdout, "nothing was stored") {
			t.Fatalf("%q: send = (%d, %q)", suffix, result.code, result.stdout)
		}
	}
	result := runCommand(t, routedSend(peerAddress+"@mac", "task:lead", "hi"))
	if result.code != 1 || !strings.Contains(result.stdout, "category: refused") || len(runner.calls) != 0 {
		t.Fatalf("send = (%d, %q), calls %q", result.code, result.stdout, runner.calls)
	}
	if after := snapshotTree(t, os.Getenv("XDG_STATE_HOME")); !slices.Equal(before, after) {
		t.Fatalf("a refused send wrote here:\n%v\n%v", before, after)
	}
}
