package tui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
	"github.com/akofink/akagent-cli/internal/store"
)

var fixtureNow = time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC)

// fixture is a throwaway store with a fixed clock.
type fixture struct {
	t       *testing.T
	st      *store.Store
	svc     *operator.Service
	at      time.Time
	sw      operator.SwitchState
	err     error // returned by List when set
	lists   int
	recips  []Recipient
	live    []Recipient
	finder  *operator.ListenerFinder
	sendErr error
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir() + "/state"
	st, err := store.OpenAt(root)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, st: st, at: fixtureNow, sw: operator.SwitchState{Enabled: true, Reason: "enabled"}}
	f.finder = &operator.ListenerFinder{Home: t.TempDir() + "/aw", Now: func() time.Time { return f.at }}
	f.svc = &operator.Service{Store: st, Now: func() time.Time { return f.at }, Address: "operator:akwin", Switch: func() operator.SwitchState { return f.sw }}
	return f
}

// ask opens an ask created `age` ago.
func (f *fixture) ask(age time.Duration, from string, env operator.Envelope) string {
	f.t.Helper()
	f.at = fixtureNow.Add(-age)
	defer func() { f.at = fixtureNow }()
	res, err := f.svc.Ask(operator.AskInput{From: from, Envelope: env})
	if err != nil {
		f.t.Fatalf("ask %q: %v", env.Title, err)
	}
	return res.ID
}

// raw stores a message with arbitrary text, bypassing envelope validation.
func (f *fixture) raw(age time.Duration, from, id, text string) {
	f.t.Helper()
	_, _, err := f.st.CreateMessage(store.Message{ID: id, To: f.svc.Address, From: from, Text: text, CreatedAt: fixtureNow.Add(-age)})
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) Switch() operator.SwitchState                { return f.sw }
func (f *fixture) Now() time.Time                              { return f.at }
func (f *fixture) Answer(in operator.AnswerInput) error        { _, err := f.svc.Answer(in); return err }
func (f *fixture) Outcome(id string) (operator.Outcome, error) { return f.svc.Outcome(id) }
func (f *fixture) Dismiss(id, note string, revision uint64) error {
	_, err := f.svc.DismissRevision(id, note, &revision)
	return err
}
func (f *fixture) Send(in operator.SendInput) (operator.SendResult, error) {
	if f.sendErr != nil {
		return operator.SendResult{}, f.sendErr
	}
	return f.svc.Send(in)
}
func (f *fixture) Recipients() []Recipient { return f.recips }
func (f *fixture) Listening() []Recipient  { return f.live }

// listen registers live receivers by address; call it before session().
func (f *fixture) listen(addrs ...string) {
	for _, a := range addrs {
		f.live = append(f.live, Recipient{Addr: a, CLI: "Claude Code", At: fixtureNow.Add(-time.Minute)})
	}
}
func (f *fixture) Delivery(id, to string) (operator.DeliveryState, error) {
	return f.svc.Delivery(f.finder, id, to)
}
func (f *fixture) Threads() (operator.ThreadList, error) {
	return f.svc.Threads()
}
func (f *fixture) Thread(id string, markRead bool) (operator.ThreadView, error) {
	return f.svc.Thread(id, 0, markRead)
}
func (f *fixture) AckFYI(sender string, displayed map[string]uint64) (int, int, error) {
	res, err := f.svc.AckFYIRevisions(sender, displayed)
	return res.Acked, len(res.Changed), err
}
func (f *fixture) List() (operator.ListResult, error) {
	f.lists++
	if f.err != nil {
		return operator.ListResult{}, f.err
	}
	return f.svc.List()
}

func (f *fixture) session() *Session {
	s := &Session{M: New("akwin", 5*time.Second), B: f}
	s.M.Now = f.at
	s.Refresh()
	return s
}

func (s *Session) keys(script string) {
	ks, err := ParseScript(script)
	if err != nil {
		panic(err)
	}
	for _, k := range ks {
		s.Key(k)
	}
}

// answerOf reads ans-<ask> from the asker's inbox.
func (f *fixture) answerOf(inbox, ask string) (store.Message, error) {
	return f.st.ReadMessage(inbox, "ans-"+ask)
}

func (f *fixture) acked(ask string) bool {
	m, err := f.st.ReadMessage(f.svc.Address, ask)
	return err == nil && m.AckedAt != nil
}

var errBoom = errors.New("boom")

func opts(pairs ...string) []operator.Option {
	var out []operator.Option
	for _, p := range pairs {
		k, l, _ := strings.Cut(p, "=")
		out = append(out, operator.Option{Key: k, Label: l})
	}
	return out
}

// mixed builds ten mixed asks, three of them blocking.
func (f *fixture) mixed() map[string]string {
	ids := map[string]string{}
	ids["merge"] = f.ask(2*time.Hour, "agent:alpha", operator.Envelope{Type: "confirm", Kind: "approval", Title: "Merge PR 123?", Urgency: "high", Blocking: true, Recommended: []string{"n"}, Task: "task-pr-123", Detail: "Squash merge of the feature branch into main.", Dedupe: "merge"})
	ids["db"] = f.ask(90*time.Minute, "agent:alpha", operator.Envelope{Type: "poll", Title: "Which database migration path?", Blocking: true, Options: opts("a=in-place", "b=blue-green", "c=dump-restore"), Recommended: []string{"b"}, Task: "task-pr-123", Dedupe: "db"})
	ids["key"] = f.ask(45*time.Minute, "agent:beta", operator.Envelope{Type: "provide", Kind: "blocked", Title: "Need the path to the signing key file", Blocking: true, Dedupe: "key"})
	ids["logs"] = f.ask(30*time.Minute, "agent:gamma", operator.Envelope{Type: "confirm", Title: "Enable verbose logs for the soak test?", Recommended: []string{"y"}, Dedupe: "logs"})
	ids["region"] = f.ask(25*time.Minute, "agent:gamma", operator.Envelope{Type: "poll", Title: "Which region for the canary?", Options: opts("a=us-east", "b=us-west", "c=eu-west"), Recommended: []string{"b"}, Dedupe: "region"})
	ids["suites"] = f.ask(20*time.Minute, "agent:delta", operator.Envelope{Type: "multi", Title: "Which test suites should run?", Options: opts("u=unit", "i=integration", "e=e2e"), Recommended: []string{"u", "i"}, Min: 1, Max: 2, Dedupe: "suites"})
	ids["name"] = f.ask(15*time.Minute, "agent:delta", operator.Envelope{Type: "text", Title: "What should the release be called?", Dedupe: "name"})
	ids["rotate"] = f.ask(10*time.Minute, "agent:epsilon", operator.Envelope{Type: "confirm", Title: "Rotate the staging logs now?", Recommended: []string{"y"}, Expires: fixtureNow.Add(7 * time.Minute).Format(time.RFC3339), Dedupe: "rotate"})
	ids["f1"] = f.ask(8*time.Minute, "agent:zeta", operator.Envelope{Type: "ack", Title: "build 41 finished", Dedupe: "f1"})
	ids["f2"] = f.ask(5*time.Minute, "agent:zeta", operator.Envelope{Type: "ack", Title: "tests are green", Dedupe: "f2"})
	return ids
}

func render(s *Session, w, h int) string { return strings.Join(Render(s.M, w, h), "\n") + "\n" }

func mustContain(t *testing.T, screen string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(screen, p) {
			t.Fatalf("screen lacks %q:\n%s", p, screen)
		}
	}
}

var _ = fmt.Sprintf

// writeReceiver registers a live receiver for addr in the sandbox's isolated
// agent-workflow state, as the agent inbox adapter would. The pid is the test
// process, so the receiver counts as alive for the duration of the test.
func (s *sandbox) listen(addr string, extra ...string) {
	s.t.Helper()
	wake, session := "ready", ""
	if len(extra) > 0 {
		wake = extra[0]
	}
	if len(extra) > 1 {
		session = extra[1]
	}
	s.register(addr, wake, session, 0, time.Now())
}

func (s *sandbox) register(addr, wake, session string, cliPID int, now time.Time) {
	s.t.Helper()
	sum := sha256.Sum256([]byte(addr))
	root := filepath.Join(s.root, "state", "agent-workflow", "v1", "inst", "dom-"+hex.EncodeToString(sum[:4]))
	dir := filepath.Join(root, "receivers", hex.EncodeToString(sum[:]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "workflow-root.json"), []byte(`{"schema":1,"host":"x","domain":"dom"}`), 0o600); err != nil {
		s.t.Fatal(err)
	}
	rec := map[string]any{"schema": 1, "adapter": "agent-inbox-mcp/1", "cli": "claude", "client": map[string]any{"name": "claude-code", "title": "Claude Code"}, "recipient": addr, "host": "", "pid": os.Getpid(), "cli_pid": cliPID, "session": session, "mode": "unattended", "state": "ready",
		"updated_at": now.UnixMilli(), "expires_at": now.Add(time.Hour).UnixMilli(), "wake": map[string]any{"state": wake}}
	data, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(dir, "gen-1.json"), data, 0o600); err != nil {
		s.t.Fatal(err)
	}
}
