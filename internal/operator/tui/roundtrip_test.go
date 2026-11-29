package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Store round trips through the built binary: withdraw, the operator side's
// close and history, listeners, and the messages left in each inbox.
func TestStoreRoundTripWithdrawAndListenersThroughTheBinary(t *testing.T) {
	sb := newSandbox(t)
	ids := sb.seed()

	// A withdraw from the wrong sender is refused and changes nothing.
	if out, err := sb.run("operator", "withdraw", ids["merge"], "--from", "agent:two"); err == nil || !strings.Contains(out, "category: refused") {
		t.Fatalf("wrong sender = %v %s", err, out)
	}
	if sb.askAcked(ids["merge"]) {
		t.Fatal("a refused withdraw closed the ask")
	}
	out := sb.mustRun("operator", "withdraw", ids["merge"], "--from", "agent:one", "--reason", "blocker gone", "--format", "json")
	if !strings.Contains(out, `"status":"withdrawn"`) || !strings.Contains(out, `"withdraw_id":"wd-`+ids["merge"]+`"`) {
		t.Fatalf("withdraw = %s", out)
	}
	// Idempotent retries, before and after the operator side closed it.
	for i := 0; i < 2; i++ {
		if out := sb.mustRun("operator", "withdraw", ids["merge"], "--from", "agent:one", "--reason", "blocker gone", "--format", "json"); !strings.Contains(out, `"status":"already_withdrawn"`) {
			t.Fatalf("retry %d = %s", i, out)
		}
		sb.mustRun("operator", "list", "--format", "json")
	}
	var list struct {
		Open int `json:"open"`
	}
	if err := json.Unmarshal([]byte(sb.stillOpen()), &list); err != nil || list.Open != 4 {
		t.Fatalf("list = %+v %v", list, err)
	}
	if !sb.askAcked(ids["merge"]) {
		t.Fatal("the ask was not closed by the operator side")
	}
	if th := sb.mustRun("operator", "thread", "agent:one", "--format", "json"); !strings.Contains(th, "withdrawn by agent:one: blocker gone") {
		t.Fatalf("history = %s", th)
	}
	if msgs := sb.inbox("agent:one"); len(msgs) != 0 {
		t.Fatalf("the agent was sent %+v", msgs)
	}
	if out, err := sb.run("operator", "withdraw", "ask-agent-one-nope", "--from", "agent:one"); err == nil || !strings.Contains(out, "category: not_found") {
		t.Fatalf("unknown = %v %s", err, out)
	}

	// Listeners: absent adapter root first, then a live and a dead receiver.
	var v struct {
		Listening     int  `json:"listening"`
		AdapterAbsent bool `json:"adapter_absent"`
		Rows          []struct {
			Name, Tag, Address, CLI, Wake string
			WakeHeld                      bool     `json:"wake_held"`
			AlsoRegistered                []string `json:"also_registered"`
		}
	}
	if err := json.Unmarshal([]byte(sb.mustRun("operator", "listeners", "--format", "json")), &v); err != nil || !v.AdapterAbsent || v.Listening != 0 {
		t.Fatalf("absent root = %+v %v", v, err)
	}
	live := "workflow:v1:" + strings.Repeat("5a", 32)
	old := "workflow:v1:" + strings.Repeat("4b", 32)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "hc"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	now := time.Now()
	sb.register(live, "unarmed", "abcdef0123456789", 2134567890, now)
	sb.register(old, "ready", "12345678", 2134567890, now.Add(-2*time.Hour))
	v.Rows = nil
	if err := json.Unmarshal([]byte(sb.mustRun("operator", "listeners", "--format", "json")), &v); err != nil || v.AdapterAbsent || v.Listening != 1 || len(v.Rows) == 0 {
		t.Fatalf("listeners = %+v %v", v, err)
	}
	r := v.Rows[0]
	if r.Address != live || r.Tag != "listening" || r.CLI != "Claude Code" || r.Name != "Claude Code abcdef01" || !r.WakeHeld || r.Wake != "unarmed" {
		t.Fatalf("row = %+v", r)
	}
	if len(r.AlsoRegistered) != 1 || r.AlsoRegistered[0] != old {
		t.Fatalf("also registered = %v", r.AlsoRegistered)
	}
	// Explicit address entry sends to the old inbox independently of the row.
	sb.mustRun("operator", "--keys", "Mt"+old+"<Enter>still here<Enter><Enter>", "--size", "80x24")
	if msgs := sb.inbox(old); len(msgs) != 1 {
		t.Fatalf("old inbox = %+v", msgs)
	}
	// A send to the listening address lands in its inbox and is queued.
	sb.mustRun("operator", "send", "--to", live, "--text", "hello", "--id", "op-rt-live")
	if msgs := sb.inbox(live); len(msgs) != 1 || msgs[0].Text != "hello" {
		t.Fatalf("live inbox = %+v", msgs)
	}
}
