package app

import (
	"strings"
	"testing"

	"github.com/akofink/akagent-cli/internal/operator"
)

func agentSend(t *testing.T, from, id, text string, extra ...string) {
	t.Helper()
	args := append([]string{"message", "send", "--to", operator.Address(), "--from", from, "--id", id, "--text", text}, extra...)
	if r := runCommand(t, args); r.code != 0 {
		t.Fatalf("agent send = (%d, %q)", r.code, r.stdout)
	}
}

func TestOperatorThreadsPlainAndEnvelopedReplies(t *testing.T) {
	setupOperatorTest(t)
	hash := "workflow:v1:" + strings.Repeat("ab12", 16)
	agentSend(t, hash, "r1", "plain reply with no envelope")
	agentSend(t, hash, "r2", `akagent.msg/v1 {"thread":"rel-1","name":"Releaser","text":"enveloped reply\nsecond line\u001b[2J"}`)
	// The list never shows them as asks, and a plain reply is not malformed.
	list := opList(t)
	if list["malformed"].(float64) != 0 || len(askIDs(list)) != 0 || list["threads_indexed"].(float64) != 2 {
		t.Fatalf("list = %v", list)
	}
	r := runCommand(t, []string{"operator", "threads", "--format", "json"})
	if r.code != 0 {
		t.Fatalf("threads = (%d, %q)", r.code, r.stdout)
	}
	out := jsonOf(t, r)
	rows := out["rows"].([]any)
	if len(rows) != 2 || out["unread"].(float64) != 2 || out["unread_threads"].(float64) != 2 {
		t.Fatalf("threads = %v", out)
	}
	byID := map[string]map[string]any{}
	for _, row := range rows {
		m := row.(map[string]any)
		byID[m["id"].(string)] = m
	}
	if byID[hash]["name"] != "agent ab12ab12" || byID[hash]["address"] != hash || byID["rel-1"]["name"] != "Releaser" || byID["rel-1"]["name_source"] != "sender" {
		t.Fatalf("names: %v", byID)
	}
	// Reading a thread by name shows messages, neutralized, and clears unread.
	r = runCommand(t, []string{"operator", "thread", "Releaser", "--format", "json"})
	if r.code != 0 {
		t.Fatalf("thread = (%d, %q)", r.code, r.stdout)
	}
	tv := jsonOf(t, r)
	msgs := tv["messages"].([]any)
	text := msgs[0].(map[string]any)["text"].(string)
	if len(msgs) != 1 || !strings.Contains(text, "enveloped reply\nsecond line") || strings.ContainsAny(text, "\x1b") || tv["unread_before"].(float64) != 1 || tv["address"] != hash {
		t.Fatalf("thread view = %v", tv)
	}
	after := jsonOf(t, runCommand(t, []string{"operator", "threads", "--format", "json"}))
	if after["unread"].(float64) != 1 {
		t.Fatalf("unread after open = %v", after["unread"])
	}
	// --limit keeps the newest messages.
	agentSend(t, hash, "r3", "third")
	tv = jsonOf(t, runCommand(t, []string{"operator", "thread", hash, "--limit", "1", "--format", "json"}))
	if tv["shown"].(float64) != 1 || tv["omitted_older"].(float64) != 1 || !strings.Contains(tv["messages"].([]any)[0].(map[string]any)["text"].(string), "third") {
		t.Fatalf("limit = %v", tv)
	}
	if r := runCommand(t, []string{"operator", "thread", "nope", "--format", "json"}); r.code == 0 || !strings.Contains(r.stdout, "not_found") {
		t.Fatalf("missing thread = (%d, %q)", r.code, r.stdout)
	}
	if r := runCommand(t, []string{"operator", "thread", hash, "--limit", "0"}); r.code == 0 {
		t.Fatal("limit 0 must be a usage error")
	}
}

func TestOperatorSendThreadEnvelopeRoundTrip(t *testing.T) {
	setupOperatorTest(t)
	// Plain send stays plain.
	r := runCommand(t, []string{"operator", "send", "--to", "agent:one", "--text", "plain hello", "--id", "op-plain", "--format", "json"})
	if r.code != 0 {
		t.Fatal(r.stdout)
	}
	m := jsonOf(t, runCommand(t, []string{"message", "read", "op-plain", "--inbox", "agent:one", "--format", "json"}))["message"].(map[string]any)
	if m["text"] != "plain hello" {
		t.Fatalf("plain text changed: %v", m)
	}
	// In a thread the text is wrapped with the thread id.
	r = runCommand(t, []string{"operator", "send", "--to", "agent:one", "--text", "in thread", "--thread", "t-5", "--id", "op-thr", "--format", "json"})
	if r.code != 0 || jsonOf(t, r)["thread"] != "t-5" {
		t.Fatalf("thread send = (%d, %q)", r.code, r.stdout)
	}
	m = jsonOf(t, runCommand(t, []string{"message", "read", "op-thr", "--inbox", "agent:one", "--format", "json"}))["message"].(map[string]any)
	env, ok := operator.DecodeMsg(m["text"].(string))
	if !ok || env.Thread != "t-5" || env.Text != "in thread" {
		t.Fatalf("envelope = %v", m["text"])
	}
	// The agent's reply in that thread lands in the same conversation.
	agentSend(t, "agent:one", "re-1", `akagent.msg/v1 {"thread":"t-5","text":"got it"}`)
	tv := jsonOf(t, runCommand(t, []string{"operator", "thread", "t-5", "--format", "json"}))
	msgs := tv["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["dir"] != "out" || msgs[1].(map[string]any)["dir"] != "in" {
		t.Fatalf("round trip = %v", tv)
	}
	// An oversize wrapped text is refused before sending.
	r = runCommand(t, []string{"operator", "send", "--to", "agent:one", "--thread", "t-5", "--text", strings.Repeat("x", operator.MaxSendTextBytes-20)})
	if r.code == 0 || !strings.Contains(r.stdout, "too long") {
		t.Fatalf("oversize = (%d, %q)", r.code, r.stdout)
	}
}

func TestOperatorThreadsKillSwitchAndAgentEnvironment(t *testing.T) {
	setupOperatorTest(t)
	agentSend(t, "agent:a", "k1", "hello")
	t.Setenv("AKAGENT_OPERATOR", "off")
	for _, args := range [][]string{{"operator", "threads"}, {"operator", "thread", "agent:a"}} {
		r := runCommand(t, args)
		if r.code == 0 || !strings.Contains(r.stdout, "disabled") {
			t.Fatalf("%v while disabled = (%d, %q)", args, r.code, r.stdout)
		}
	}
	t.Setenv("AKAGENT_OPERATOR", "")
	// A dispatched agent can read but never ingests, acknowledges, or marks read.
	t.Setenv("AKAGENT_TASK_ID", "task-9")
	r := runCommand(t, []string{"operator", "threads", "--format", "json"})
	out := jsonOf(t, r)
	if r.code != 0 || len(out["rows"].([]any)) != 0 || out["pending_not_indexed"].(float64) != 1 {
		t.Fatalf("agent threads = (%d, %v)", r.code, out)
	}
	t.Setenv("AKAGENT_TASK_ID", "")
	if m := jsonOf(t, runCommand(t, []string{"message", "read", "k1", "--inbox", operator.Address(), "--format", "json"}))["message"].(map[string]any); m["acked_at"] != nil {
		t.Fatalf("a read-only view acknowledged the message: %v", m)
	}
	t.Setenv("AKAGENT_TASK_ID", "task-9")
	if r := runCommand(t, []string{"operator", "send", "--to", "agent:a", "--text", "x", "--thread", "t"}); r.code == 0 || !strings.Contains(r.stdout, "refused") {
		t.Fatalf("agent send = (%d, %q)", r.code, r.stdout)
	}
}
