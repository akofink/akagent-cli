package operator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

// fakeHC answers `machine ls` from machines and `exec` from remote, recording
// every exec.
type fakeHC struct {
	machines []Machine
	remote   func(args []string) (string, error)
	execs    [][]string
	mu       sync.Mutex
}

func (h *fakeHC) run(_ context.Context, args ...string) ([]byte, error) {
	if args[0] == "machine" {
		return json.Marshal(map[string]any{"machines": h.machines})
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.execs = append(h.execs, slices.Clone(args))
	out, err := h.remote(args)
	return []byte(out), err
}

func arg(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

func stored(args []string) (string, error) {
	return `{"id":"` + arg(args, "--id") + `"}`, nil
}

func outboxFixture(t *testing.T) (*fixture, *fakeHC) {
	t.Helper()
	old := hostname
	hostname = func() (string, error) { return "akwin", nil }
	t.Cleanup(func() { hostname = old })
	f := newFixture(t)
	h := &fakeHC{machines: []Machine{{ID: "id-mac", Name: "akmac", Host: "akmac", State: "connected"}}, remote: stored}
	f.svc.HC = h.run
	return f, h
}

var remoteBox = "workflow:v1:" + strings.Repeat("ab", 32)

func notices(t *testing.T, f *fixture) []string {
	t.Helper()
	res, err := f.svc.List()
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, it := range res.Items {
		titles = append(titles, it.Title)
	}
	return titles
}

func TestSendToAnotherMachineRunsThereWithTheBareAddress(t *testing.T) {
	f, h := outboxFixture(t)
	res, err := f.svc.Send(SendInput{To: remoteBox + "@akmac", Text: "--hello $(x)", ID: "op-1"})
	if err != nil || res.State != SendSent || !res.Created {
		t.Fatalf("send = %+v, %v", res, err)
	}
	args := h.execs[0]
	if arg(args, "--on") != "akmac" || arg(args, "--to") != remoteBox || arg(args, "--text") != "--hello $(x)" || arg(args, "--id") != "op-1" {
		t.Fatalf("exec = %q", args)
	}
	if st, err := f.svc.Delivery(&ListenerFinder{Home: t.TempDir()}, "op-1", remoteBox+"@akmac"); err != nil || st.State != SendSent {
		t.Fatalf("delivery = %+v, %v", st, err)
	}
}

func TestUnreachableMessageWaitsAndIsSentOnceWithTheSameID(t *testing.T) {
	f, h := outboxFixture(t)
	h.machines[0].State = "disconnected"
	in := SendInput{To: remoteBox + "@akmac", Text: "later", ID: "op-2", Thread: "t-1"}
	res, err := f.svc.Send(in)
	if err != nil || res.State != SendWaiting || len(h.execs) != 0 || !strings.Contains(res.Notice, "disconnected") {
		t.Fatalf("send = %+v, %v, execs %d", res, err, len(h.execs))
	}
	if again, err := f.svc.Send(in); err != nil || again.Created || again.State != SendWaiting {
		t.Fatalf("resend = %+v, %v", again, err)
	}
	if _, err := f.svc.Send(SendInput{To: in.To, Text: "other", ID: "op-2"}); err == nil {
		t.Fatal("reused id with other text was accepted")
	}

	// Back, but the first attempt gets no receipt.
	h.machines[0].State = "connected"
	h.remote = func([]string) (string, error) { return "", errors.New("timeout") }
	if res, err := f.svc.Flush(); err != nil || res.Waiting != 1 || res.Sent != 0 {
		t.Fatalf("flush = %+v, %v", res, err)
	}
	h.remote = stored
	if res, err := f.svc.Flush(); err != nil || res.Waiting != 1 {
		t.Fatalf("a flush right after an attempt = %+v, %v", res, err)
	}
	f.now = f.now.Add(time.Minute)
	if res, err := f.svc.Flush(); err != nil || res.Sent != 1 {
		t.Fatalf("flush = %+v, %v", res, err)
	}
	f.now = f.now.Add(time.Minute)
	if res, err := f.svc.Flush(); err != nil || res.Sent != 0 || len(h.execs) != 3 || !slices.Contains(h.execs[2], "replies") {
		t.Fatalf("a sent message was sent again: %+v, %v, execs %d", res, err, len(h.execs))
	}
	if arg(h.execs[0], "--id") != "op-2" || arg(h.execs[1], "--id") != "op-2" || arg(h.execs[1], "--thread") != "t-1" || arg(h.execs[1], "--text") != "later" {
		t.Fatalf("execs = %q", h.execs)
	}
	if got := notices(t, f); len(got) != 1 || got[0] != "Your waiting message to akmac was sent" {
		t.Fatalf("notices = %q", got)
	}
}

func TestWaitingMessageNeverGoesToAnotherMachine(t *testing.T) {
	f, h := outboxFixture(t)
	h.machines[0].State = "disconnected"
	if _, err := f.svc.Send(SendInput{To: remoteBox + "@akmac", Text: "for the mac", ID: "op-3"}); err != nil {
		t.Fatal(err)
	}
	h.machines = []Machine{{ID: "id-other", Name: "akmac", Host: "akmac", State: "connected"}}
	if res, err := f.svc.Flush(); err != nil || res.Waiting != 1 || len(h.execs) != 0 {
		t.Fatalf("flush = %+v, %v, execs %q", res, err, h.execs)
	}
	h.machines = []Machine{{ID: "id-mac", Name: "akmac", Host: "elsewhere", State: "connected"}}
	if res, err := f.svc.Flush(); err != nil || res.Waiting != 1 || len(h.execs) != 0 {
		t.Fatalf("flush = %+v, %v, execs %q", res, err, h.execs)
	}
}

func TestWaitingMessageIsGivenUpAfterTheLimit(t *testing.T) {
	f, h := outboxFixture(t)
	h.machines[0].State = "disconnected"
	if _, err := f.svc.Send(SendInput{To: remoteBox + "@akmac", Text: "too late", ID: "op-4"}); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(WaitLimit)
	h.machines[0].State = "connected"
	if res, err := f.svc.Flush(); err != nil || res.GaveUp != 1 || len(h.execs) != 0 {
		t.Fatalf("flush = %+v, %v", res, err)
	}
	if got := notices(t, f); len(got) != 1 || got[0] != "Your message to akmac was not sent: gave up" {
		t.Fatalf("notices = %q", got)
	}
}

func TestCancelledMessageIsNotSent(t *testing.T) {
	f, h := outboxFixture(t)
	h.machines[0].State = "disconnected"
	if _, err := f.svc.Send(SendInput{To: remoteBox + "@akmac", Text: "never mind", ID: "op-5"}); err != nil {
		t.Fatal(err)
	}
	if o, err := f.svc.CancelWaiting("op-5"); err != nil || o.State != SendCancelled {
		t.Fatalf("cancel = %+v, %v", o, err)
	}
	h.machines[0].State = "connected"
	if res, err := f.svc.Flush(); err != nil || res != (FlushResult{}) || len(h.execs) != 0 {
		t.Fatalf("flush = %+v, %v", res, err)
	}
}

func TestRemoteRefusalIsReportedAndUnknownMachineStoresNothing(t *testing.T) {
	f, h := outboxFixture(t)
	h.remote = func([]string) (string, error) {
		return "error:\n  category: conflict\n  message: x\n", errors.New("exit 1")
	}
	if _, err := f.svc.Send(SendInput{To: remoteBox + "@akmac", Text: "x", ID: "op-6"}); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("send = %v", err)
	}
	if _, err := f.svc.Send(SendInput{To: remoteBox + "@nowhere", Text: "x", ID: "op-7"}); err == nil {
		t.Fatal("a message for an unknown machine was accepted")
	}
	if all, err := f.svc.Outbox(); err != nil || len(all) != 1 {
		t.Fatalf("outbox = %+v, %v", all, err)
	}
}

func writeMailbox(t *testing.T, home, file string, m Mailbox) {
	t.Helper()
	dir := filepath.Join(home, "mailboxes")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMachineRowsComeFirstAndShowCachedStateOfOtherMachines(t *testing.T) {
	f, h := outboxFixture(t)
	home := t.TempDir()
	finder := &ListenerFinder{Home: home, Host: "akwin", HC: func(...string) ([]byte, error) { return nil, os.ErrNotExist }}
	local := "workflow:v1:" + strings.Repeat("cd", 32)
	box := func(kind, name, addr, state string) Mailbox {
		return Mailbox{Schema: 1, Kind: kind, Name: name, Address: addr, State: state, UpdatedAt: f.now.Unix()}
	}
	writeMailbox(t, home, "lead-herdr.json", box(MailboxLead, "herdr", "workflow:v1:"+strings.Repeat("ef", 32), StateAsleep))
	writeMailbox(t, home, "primary.json", box(MailboxPrimary, "", local, StateAwake))
	writeMailbox(t, home, "bad.json", box(MailboxPrimary, "", "task:nope", StateAwake))
	h.machines = append(h.machines, Machine{ID: "id-pi", Name: "akpi5", Host: "akpi5", State: "connected"})
	h.remote = func(args []string) (string, error) {
		if arg(args, "--on") == "akpi5" {
			return `{"mailboxes":[]}`, nil // keeps no primary
		}
		data, err := json.Marshal(map[string]any{"mailboxes": []Mailbox{box(MailboxPrimary, "", remoteBox, StateAsleep)}})
		return string(data), err
	}
	f.svc.RefreshMailboxes(finder, false)

	names := func() []string {
		list, _ := f.svc.Recipients(finder)
		var out []string
		for _, r := range list {
			if r.Source == SourceMailbox {
				out = append(out, r.Name+" "+r.Tag+" "+r.Addr)
			}
		}
		return out
	}
	want := []string{"Primary on akwin awake " + local, "Primary on akmac asleep " + remoteBox + "@akmac", "herdr lead on akwin asleep workflow:v1:" + strings.Repeat("ef", 32)}
	if got := names(); !slices.Equal(got, want) {
		t.Fatalf("rows = %q", got)
	}
	h.machines[0].State = "disconnected"
	want[1] = "Primary on akmac unreachable " + remoteBox + "@akmac"
	execs := len(h.execs)
	if got := names(); !slices.Equal(got, want) || len(h.execs) != execs {
		t.Fatalf("rows = %q, execs %d then %d: listing must not call another machine", got, execs, len(h.execs))
	}
}

func TestHolderOfAMailboxHasNoSecondRow(t *testing.T) {
	f, _ := outboxFixture(t)
	ad := newAdapter(t, f.now)
	session := hashAddress("session")
	ad.receiver(rcv{domain: "primary-akwin-1", addr: session, host: "akwin", pid: 10, cliPID: 11, session: "s1", state: "ready", cli: "claude", ttl: time.Hour})
	finder := ad.finder(10, 11)
	writeMailbox(t, ad.home, "primary.json", Mailbox{Schema: 1, Kind: MailboxPrimary, Address: remoteBox, State: StateAwake, Live: &MailboxHolder{Address: session, Task: "primary-akwin-1"}, UpdatedAt: f.now.Unix()})
	list, _ := f.svc.Recipients(finder)
	var shown []string
	for _, r := range list {
		if !r.Hidden {
			shown = append(shown, r.Addr)
		}
	}
	if !slices.Equal(shown, []string{remoteBox}) || !slices.Contains(list[0].AlsoRegistered, session) {
		t.Fatalf("shown = %q, mailbox row %+v", shown, list[0])
	}
}

func TestAnswersComeBackUnderTheAddressWrittenTo(t *testing.T) {
	f, h := outboxFixture(t)
	sent, err := f.svc.Send(SendInput{To: remoteBox + "@akmac", ID: "op-question", Text: "are you there?"})
	if err != nil || sent.State != SendSent {
		t.Fatalf("send = %+v %v", sent, err)
	}
	session := "workflow:v1:" + strings.Repeat("5", 64)
	answer := []Reply{
		{ID: "answer-1", From: session, ReplyTo: "op-question", Text: "yes", CreatedAt: f.now},
		// Neither an unrelated message nor anything that acts here comes in.
		{ID: "stray-1", From: session, ReplyTo: "op-other", Text: "not yours", CreatedAt: f.now},
		{ID: "ask-1", From: session, ReplyTo: "op-question", Text: "no", CreatedAt: f.now},
		{ID: "answer-2", From: session, ReplyTo: "op-question", Text: AskTag + "{}", CreatedAt: f.now},
	}
	h.remote = func(args []string) (string, error) {
		if arg(args, "--ids") != "op-question" {
			t.Fatalf("asked %v", args)
		}
		data, err := json.Marshal(map[string]any{"replies": answer})
		return string(data), err
	}
	f.now = f.now.Add(time.Minute)
	res, err := f.svc.Flush()
	if err != nil || res.Replies != 1 {
		t.Fatalf("flush = %+v %v", res, err)
	}
	threads, err := f.svc.Threads()
	if err != nil || len(threads.Threads) != 1 || threads.Threads[0].Peer != remoteBox+"@akmac" || threads.Threads[0].Unread != 1 || threads.Threads[0].LastText != "yes" {
		t.Fatalf("threads = %+v %v", threads.Threads, err)
	}
	// Asked again later, the same answer is not stored twice.
	f.now = f.now.Add(time.Minute)
	if res, err := f.svc.Flush(); err != nil || res.Replies != 0 {
		t.Fatalf("again = %+v %v", res, err)
	}
	// After the window nothing is asked.
	asked := len(h.execs)
	f.now = f.now.Add(replyWindow + time.Hour)
	if _, err := f.svc.Flush(); err != nil || len(h.execs) != asked {
		t.Fatalf("asked after the window: %v %v", len(h.execs)-asked, err)
	}
}

func TestRepliesListsOnlyAnswersToTheGivenIDs(t *testing.T) {
	f := newFixture(t)
	for id, replyTo := range map[string]string{"a1": "op-x", "a2": "op-y", "a3": ""} {
		if _, _, err := f.svc.Store.CreateMessage(store.Message{ID: id, To: f.svc.Address, From: "agent:a", Text: "t", ReplyTo: replyTo, CreatedAt: f.now}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.svc.Replies([]string{"op-x"})
	if err != nil || len(got) != 1 || got[0].ID != "a1" {
		t.Fatalf("replies = %+v %v", got, err)
	}
}
