package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeMachines plays several machines, each with its own store. hc on one runs
// akagent on another with that one's store and host name.
type fakeMachines struct {
	t     *testing.T
	roots map[string]string
	// links[a] are the machines a's hc lists as connected.
	links       map[string][]string
	on          string
	calls       []string
	oldOn       map[string]bool // that machine's akagent neither holds nor says how to reply
	noAcks      bool
	loseReceipt bool
}

func newFakeMachines(t *testing.T, links map[string][]string) *fakeMachines {
	t.Helper()
	fake := &fakeMachines{t: t, roots: map[string]string{}, links: links, oldOn: map[string]bool{}}
	setupTaskCommandTest(t)
	for _, name := range []string{"akwin", "akpi5"} {
		fake.roots[name] = t.TempDir()
	}
	previousRunner, previousHost, previousNow := messageRunner, messageHostname, messageNow
	messageRunner = fake
	messageHostname = func() (string, error) { return fake.on, nil }
	t.Cleanup(func() { messageRunner, messageHostname, messageNow = previousRunner, previousHost, previousNow })
	return fake
}

func (f *fakeMachines) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	if args[0] == "machine" {
		var entries []map[string]string
		for _, name := range f.links[f.on] {
			entries = append(entries, map[string]string{"name": name, "host": name, "state": "connected"})
		}
		return json.Marshal(map[string]any{"machines": entries})
	}
	target := args[slices.Index(args, "--on")+1]
	command := args[slices.Index(args, "--")+1:]
	f.calls = append(f.calls, f.on+">"+target+" "+command[2])
	if !slices.Contains(f.links[f.on], target) {
		return nil, errors.New("not linked")
	}
	if f.noAcks && command[2] == "ack" {
		return nil, errors.New("link lost")
	}
	env := ""
	if at := slices.Index(args, "--env"); at >= 0 && !f.oldOn[target] {
		env = strings.TrimPrefix(args[at+1], collectEnv+"=")
	}
	out, err := f.run(target, env, command[1:])
	if f.loseReceipt && command[2] == "send" {
		return nil, errors.New("link lost")
	}
	return out, err
}

func (f *fakeMachines) run(machine, collects string, args []string) ([]byte, error) {
	previous, root := f.on, os.Getenv("XDG_STATE_HOME")
	f.on = machine
	f.t.Setenv("XDG_STATE_HOME", f.roots[machine])
	f.t.Setenv(collectEnv, collects)
	defer func() {
		f.on = previous
		f.t.Setenv("XDG_STATE_HOME", root)
		f.t.Setenv(collectEnv, "")
	}()
	var stdout bytes.Buffer
	if code := Run(args, &stdout); code != 0 {
		return stdout.Bytes(), errors.New("exit status")
	}
	return stdout.Bytes(), nil
}

func (f *fakeMachines) send(machine, to, from, id string) (string, error) {
	out, err := f.run(machine, "", []string{"message", "send", "--to", to, "--from", from, "--id", id, "--text", "text of " + id, "--format", "json"})
	return string(out), err
}

func (f *fakeMachines) mustSend(machine, to, from, id string) {
	f.t.Helper()
	if out, err := f.send(machine, to, from, id); err != nil {
		f.t.Fatalf("send from %s = (%q, %v)", machine, out, err)
	}
}

func (f *fakeMachines) listen(machine, inbox string) messageListenResult {
	f.t.Helper()
	out, err := f.run(machine, "", []string{"message", "listen", "--inbox", inbox, "--format", "json"})
	var result messageListenResult
	if err != nil || json.Unmarshal(out, &result) != nil {
		f.t.Fatalf("listen on %s = (%q, %v)", machine, out, err)
	}
	return result
}

// later moves the clock past the interval between two looks.
func later(after time.Duration) {
	at := messageNow().Add(after)
	messageNow = func() time.Time { return at }
}

func wantOutput(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Fatalf("output %q lacks %q", out, want)
		}
	}
}

func TestReplyIsCollectedFromAMachineWithNoLinkBack(t *testing.T) {
	// akwin reaches akpi5; akpi5 lists nothing.
	f := newFakeMachines(t, map[string][]string{"akwin": {"akpi5"}})

	out, err := f.send("akwin", peerAddress+"@akpi5", ownAddress, "question")
	if err != nil {
		t.Fatal(out)
	}
	wantOutput(t, out, `"reply":"collected"`)
	asked := f.listen("akpi5", peerAddress).Messages[0]

	// The reply goes to the received sender as it stands.
	out, err = f.send("akpi5", asked.From, peerAddress, "answer")
	if err != nil {
		t.Fatal(out)
	}
	wantOutput(t, out, `"held":true`, `"created":true`, asked.From)
	f.calls = nil

	later(collectEvery)
	got := f.listen("akwin", ownAddress)
	if got.Count != 1 || got.Messages[0].ID != "answer" || got.Messages[0].From != peerAddress+"@akpi5" || got.Messages[0].To != ownAddress || got.Messages[0].Text != "text of answer" {
		t.Fatalf("listen = %+v", got)
	}
	if want := []string{"akwin>akpi5 listen", "akwin>akpi5 ack"}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %q", f.calls)
	}
	// Within the interval no one looks again, and later nothing is left.
	f.calls = nil
	f.listen("akwin", ownAddress)
	if len(f.calls) != 0 {
		t.Fatalf("calls = %q", f.calls)
	}
	later(collectEvery)
	if got := f.listen("akwin", ownAddress); got.Count != 1 || !slices.Equal(f.calls, []string{"akwin>akpi5 listen"}) {
		t.Fatalf("listen = %+v, calls %q", got, f.calls)
	}
}

func TestCollectionSurvivesALostAcknowledgement(t *testing.T) {
	f := newFakeMachines(t, map[string][]string{"akwin": {"akpi5"}})
	f.mustSend("akwin", peerAddress+"@akpi5", ownAddress, "question")
	f.mustSend("akpi5", ownAddress+"@akwin", peerAddress, "answer")
	f.noAcks = true
	later(collectEvery)
	f.listen("akwin", ownAddress)
	// Handled here before the other machine heard it was stored.
	if out, err := f.run("akwin", "", []string{"message", "ack", "answer", "--inbox", ownAddress, "--by", ownAddress}); err != nil {
		t.Fatal(string(out))
	}
	f.noAcks = false
	f.calls = nil
	later(collectEvery)
	if got := f.listen("akwin", ownAddress); got.Count != 0 || !slices.Contains(f.calls, "akwin>akpi5 ack") {
		t.Fatalf("listen = %+v, calls %q", got, f.calls)
	}
}

func TestNothingOpenMeansNoLook(t *testing.T) {
	f := newFakeMachines(t, map[string][]string{"akwin": {"akpi5"}})
	f.listen("akwin", ownAddress)
	f.mustSend("akwin", peerAddress, ownAddress, "local")
	f.mustSend("akwin", peerAddress+"@akpi5", ownAddress, "question")
	f.calls = nil
	later(collectEvery)
	f.listen("akwin", peerAddress) // another inbox here asked nothing
	t.Setenv(noCollectEnv, "1")
	f.listen("akwin", ownAddress) // a check that cannot wait
	t.Setenv(noCollectEnv, "")
	if len(f.calls) != 0 {
		t.Fatalf("calls = %q", f.calls)
	}
	later(collectFor)
	f.listen("akwin", ownAddress) // the last look
	later(collectEvery)
	f.listen("akwin", ownAddress) // closed
	if want := []string{"akwin>akpi5 listen"}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %q", f.calls)
	}
}

func TestAHeldReplyOutlastsTheWindowUntilALookSucceeds(t *testing.T) {
	f := newFakeMachines(t, map[string][]string{"akwin": {"akpi5"}})
	f.mustSend("akwin", peerAddress+"@akpi5", ownAddress, "question")
	f.listen("akwin", ownAddress)
	f.mustSend("akpi5", ownAddress+"@akwin", peerAddress, "answer")
	later(collectFor)
	f.links["akwin"] = nil
	f.listen("akwin", ownAddress) // unreachable: not the last look
	f.links["akwin"] = []string{"akpi5"}
	later(collectEvery)
	if got := f.listen("akwin", ownAddress); got.Count != 1 {
		t.Fatalf("listen = %+v", got)
	}
}

func TestAnUnconfirmedSendStillCollectsItsAnswer(t *testing.T) {
	f := newFakeMachines(t, map[string][]string{"akwin": {"akpi5"}})
	f.loseReceipt = true
	out, err := f.send("akwin", peerAddress+"@akpi5", ownAddress, "question")
	if err == nil {
		t.Fatal(out)
	}
	wantOutput(t, out, "unconfirmed")
	f.loseReceipt = false
	f.mustSend("akpi5", ownAddress+"@akwin", peerAddress, "answer")
	if got := f.listen("akwin", ownAddress); got.Count != 1 {
		t.Fatalf("listen = %+v", got)
	}
}

func TestLinkedMachinesReplyDirectlyAndStillCollect(t *testing.T) {
	f := newFakeMachines(t, map[string][]string{"akwin": {"akpi5"}, "akpi5": {"akwin"}})
	out, _ := f.send("akwin", peerAddress+"@akpi5", ownAddress, "question")
	wantOutput(t, out, `"reply":"direct"`)
	f.listen("akwin", ownAddress) // the first look is at once
	f.calls = nil
	out, _ = f.send("akpi5", ownAddress+"@akwin", peerAddress, "answer")
	if strings.Contains(out, "held") || !slices.Equal(f.calls, []string{"akpi5>akwin send"}) {
		t.Fatalf("send = %q, calls %q", out, f.calls)
	}
	// The link goes away: the next reply waits for akwin instead.
	f.links["akpi5"] = nil
	out, _ = f.send("akpi5", ownAddress+"@akwin", peerAddress, "more")
	wantOutput(t, out, `"held":true`)
	f.calls = nil
	later(collectEvery)
	if f.listen("akwin", ownAddress); len(f.calls) != 0 {
		t.Fatalf("a direct reply was possible, so the look waits longer: %q", f.calls)
	}
	later(collectEveryDirect)
	if got := f.listen("akwin", ownAddress); got.Count != 2 {
		t.Fatalf("listen = %+v", got)
	}
}

func TestCollectedRepliesAreAPeers(t *testing.T) {
	f := newFakeMachines(t, map[string][]string{"akwin": {"akpi5"}})
	f.mustSend("akwin", peerAddress+"@akpi5", ownAddress, "question")
	held := ownAddress + "@akwin"
	// Put there directly, as send itself would not.
	forge := func(id, from string) {
		t.Helper()
		if out, err := f.run("akpi5", "", []string{"message", "send", "--to", "forged", "--from", from, "--id", id, "--text", "x"}); err != nil {
			t.Fatal(string(out))
		}
	}
	forge("unused", peerAddress)
	f.mustSend("akpi5", held, ownAddress, "claims-to-be-you")
	f.mustSend("akwin", "someone-else", peerAddress, "taken")
	f.mustSend("akpi5", held, peerAddress, "taken")
	later(collectEvery)
	got := f.listen("akwin", ownAddress)
	if got.Count != 2 {
		t.Fatalf("listen = %+v", got)
	}
	for _, message := range got.Messages {
		if !strings.HasSuffix(message.From, "@akpi5") {
			t.Fatalf("a collected sender is unmarked: %+v", message)
		}
		if message.ID != "claims-to-be-you" && message.ID != "taken@akpi5" {
			t.Fatalf("listen = %+v", got)
		}
	}
}

func TestAReplyNobodyWouldCollectIsRefused(t *testing.T) {
	for name, prepare := range map[string]func(f *fakeMachines){
		"nothing was asked": func(*fakeMachines) {},
		"the asker's build is old": func(f *fakeMachines) {
			f.oldOn["akpi5"] = true
			f.mustSend("akwin", peerAddress+"@akpi5", ownAddress, "q")
		},
		"asked too long ago": func(f *fakeMachines) { f.mustSend("akwin", peerAddress+"@akpi5", ownAddress, "q"); later(collectFor) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeMachines(t, map[string][]string{"akwin": {"akpi5"}})
			prepare(f)
			out, err := f.send("akpi5", ownAddress+"@akwin", peerAddress, "answer")
			if err == nil {
				t.Fatal(out)
			}
			wantOutput(t, out, "not_connected", "nothing was sent")
		})
	}
}

func TestSendToAnOlderBuildSaysAReplyNeedsALink(t *testing.T) {
	f := newFakeMachines(t, map[string][]string{"akwin": {"akpi5"}})
	f.oldOn["akpi5"] = true
	out, err := f.send("akwin", peerAddress+"@akpi5", ownAddress, "question")
	if err != nil {
		t.Fatal(out)
	}
	wantOutput(t, out, `"reply":"direct-only"`, "akagent update")
	f.calls = nil
	later(collectEveryDirect)
	if f.listen("akwin", ownAddress); len(f.calls) != 0 {
		t.Fatalf("calls = %q", f.calls)
	}
}
