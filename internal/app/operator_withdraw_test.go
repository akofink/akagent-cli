package app

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func withdrawArgs(id, from string, extra ...string) []string {
	return append([]string{"operator", "withdraw", id, "--from", from, "--format", "json"}, extra...)
}

func TestOperatorWithdrawRoundTrip(t *testing.T) {
	setupOperatorTest(t)
	id := opAskArgs(t, "agent:one", "confirm", "Merge?", "--blocking", "--dedupe", "m")
	r := runCommand(t, withdrawArgs(id, "agent:one", "--reason", "the PR was closed"))
	v := jsonOf(t, r)
	if r.code != 0 || v["status"] != "withdrawn" || v["withdraw_id"] != "wd-"+id {
		t.Fatalf("withdraw = (%d, %s)", r.code, r.stdout)
	}
	// A retry is idempotent, with the same or a different reason.
	for _, reason := range []string{"the PR was closed", "other words"} {
		r = runCommand(t, withdrawArgs(id, "agent:one", "--reason", reason))
		if r.code != 0 || jsonOf(t, r)["status"] != "already_withdrawn" {
			t.Fatalf("retry = (%d, %s)", r.code, r.stdout)
		}
	}
	// The ask leaves the queue at the next operator listing, and the agent hears nothing.
	list := opList(t)
	if list["open"].(float64) != 0 {
		t.Fatalf("list = %v", list)
	}
	if got := runCommand(t, []string{"message", "listen", "--inbox", "agent:one", "--format", "json"}); strings.Contains(got.stdout, "ans-") || strings.Contains(got.stdout, "dis-") {
		t.Fatalf("the agent was told something: %s", got.stdout)
	}
	// The history reads "withdrawn by <name>: <reason>".
	th := runCommand(t, []string{"operator", "thread", "agent:one", "--format", "json"})
	if th.code != 0 || !strings.Contains(th.stdout, "withdrawn by agent:one: the PR was closed") {
		t.Fatalf("thread = (%d, %s)", th.code, th.stdout)
	}
	// After the close, an operator answer or dismissal reports withdrawn by sender.
	for _, args := range [][]string{{"operator", "answer", id, "--choice", "y"}, {"operator", "dismiss", id}} {
		got := runCommand(t, args)
		if got.code != 1 || !strings.Contains(got.stdout, "category: already_closed") || !strings.Contains(got.stdout, "withdrawn by sender") {
			t.Fatalf("%v = (%d, %s)", args, got.code, got.stdout)
		}
	}
	// A retry after the operator side closed it is still idempotent.
	r = runCommand(t, withdrawArgs(id, "agent:one"))
	if r.code != 0 || jsonOf(t, r)["status"] != "already_withdrawn" {
		t.Fatalf("late retry = (%d, %s)", r.code, r.stdout)
	}
}

func TestOperatorWithdrawRefusalsAndErrors(t *testing.T) {
	setupOperatorTest(t)
	id := opAskArgs(t, "agent:one", "confirm", "Merge?", "--dedupe", "m")
	if r := runCommand(t, withdrawArgs(id, "agent:two")); r.code != 1 || !strings.Contains(r.stdout, "category: refused") {
		t.Fatalf("other sender = (%d, %s)", r.code, r.stdout)
	}
	if r := runCommand(t, withdrawArgs("ask-agent-one-unknown", "agent:one")); r.code != 1 || !strings.Contains(r.stdout, "category: not_found") {
		t.Fatalf("unknown = (%d, %s)", r.code, r.stdout)
	}
	for _, args := range [][]string{
		{"operator", "withdraw"},
		{"operator", "withdraw", id},
		{"operator", "withdraw", id, "--from", "agent:one", "--extra", "x"},
		{"operator", "withdraw", id, "extra", "--from", "agent:one"},
	} {
		if r := runCommand(t, args); r.code == 0 || !strings.Contains(r.stdout, "Usage: akagent operator withdraw") {
			t.Fatalf("%v = (%d, %s)", args, r.code, r.stdout)
		}
	}
	if opList(t)["open"].(float64) != 1 {
		t.Fatal("a refused withdraw must leave the ask open")
	}
	// Already answered: already_closed, nothing sent.
	if r := runCommand(t, []string{"operator", "answer", id, "--choice", "y"}); r.code != 0 {
		t.Fatalf("answer = %s", r.stdout)
	}
	r := runCommand(t, withdrawArgs(id, "agent:one"))
	if r.code != 0 || jsonOf(t, r)["status"] != "already_closed" {
		t.Fatalf("after answer = (%d, %s)", r.code, r.stdout)
	}
}

func TestOperatorWithdrawIsAllowedInAgentEnvironment(t *testing.T) {
	setupOperatorTest(t)
	id := opAskArgs(t, "agent:one", "confirm", "Merge?", "--dedupe", "m")
	t.Setenv("AKAGENT_TASK_ID", "task-9")
	t.Setenv("AKAGENT_EXECUTION_ID", "exec-9")
	r := runCommand(t, withdrawArgs(id, "agent:one", "--reason", "done"))
	if r.code != 0 || jsonOf(t, r)["status"] != "withdrawn" {
		t.Fatalf("agent withdraw = (%d, %s)", r.code, r.stdout)
	}
	// The same environment still cannot answer.
	if got := runCommand(t, []string{"operator", "answer", id, "--choice", "y"}); got.code != 1 || !strings.Contains(got.stdout, "category: refused") {
		t.Fatalf("answer = (%d, %s)", got.code, got.stdout)
	}
	// A read-only (agent environment) listing hides the withdrawn ask without closing it.
	if list := opList(t); list["open"].(float64) != 0 {
		t.Fatalf("agent list = %v", list)
	}
	t.Setenv("AKAGENT_TASK_ID", "")
	t.Setenv("AKAGENT_EXECUTION_ID", "")
	if th := runCommand(t, []string{"operator", "thread", "agent:one", "--format", "json"}); th.code != 0 {
		// The operator's first refresh has not run yet, so the thread may not exist.
		if !strings.Contains(th.stdout, "not_found") {
			t.Fatalf("thread = (%d, %s)", th.code, th.stdout)
		}
	}
	if list := opList(t); list["open"].(float64) != 0 {
		t.Fatalf("operator list = %v", list)
	}
	if th := runCommand(t, []string{"operator", "thread", "agent:one", "--format", "json"}); !strings.Contains(th.stdout, "withdrawn by agent:one: done") {
		t.Fatalf("history missing: %s", th.stdout)
	}
}

func TestOperatorWithdrawWithUnreadableIndexStillClosesTheAsk(t *testing.T) {
	setupOperatorTest(t)
	id := opAskArgs(t, "agent:one", "confirm", "Merge?", "--dedupe", "m")
	if r := runCommand(t, withdrawArgs(id, "agent:one")); r.code != 0 {
		t.Fatal(r.stdout)
	}
	root := filepath.Join(os.Getenv("XDG_STATE_HOME"), "akagent")
	if err := os.MkdirAll(filepath.Join(root, "operator-threads.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	list := runCommand(t, []string{"operator", "list", "--format", "json"})
	if list.code != 0 || !strings.Contains(list.stdout, `"open":0`) {
		t.Fatalf("list = (%d, %s)", list.code, list.stdout)
	}
}

// adapterReceiver writes a live receiver file into the sandboxed state home.
func adapterReceiver(t *testing.T, addr, cli, wake string, pid int) string {
	t.Helper()
	sum := sha256.Sum256([]byte(addr))
	root := filepath.Join(os.Getenv("XDG_STATE_HOME"), "agent-workflow", "v1", "inst", "dom"+hex.EncodeToString(sum[:3]))
	dir := filepath.Join(root, "receivers", hex.EncodeToString(sum[:]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "workflow-root.json"), []byte(`{"schema":1,"host":"x","domain":"interactive:s1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rec := `{"schema":1,"adapter":"agent-inbox-mcp/1","cli":"` + cli + `","client":{"name":"n"},"recipient":"` + addr + `","host":"","pid":` + itoaApp(pid) + `,"cli_pid":0,"session":"abcdef012345","mode":"attended","state":"ready","updated_at":` + itoaApp(int(now.UnixMilli())) + `,"expires_at":` + itoaApp(int(now.Add(time.Hour).UnixMilli())) + `,"wake":{"state":"` + wake + `"}}`
	p := filepath.Join(dir, "g1.json")
	if err := os.WriteFile(p, []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func itoaApp(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func TestOperatorListeners(t *testing.T) {
	setupOperatorTest(t)
	// Absent adapter root: no failure, a clear flag, only convention rows.
	r := runCommand(t, []string{"operator", "listeners", "--format", "json"})
	v := jsonOf(t, r)
	if r.code != 0 || v["adapter_absent"] != true || v["listening"].(float64) != 0 {
		t.Fatalf("absent = (%d, %s)", r.code, r.stdout)
	}
	addr := "workflow:v1:" + strings.Repeat("ab", 32)
	adapterReceiver(t, addr, "claude", "unarmed", os.Getpid())
	adapterReceiver(t, "workflow:v1:"+strings.Repeat("cd", 32), "codex", "ready", 2147483000) // no such process
	bad := adapterReceiver(t, "workflow:v1:"+strings.Repeat("ef", 32), "codex", "ready", os.Getpid())
	if err := os.WriteFile(bad, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = runCommand(t, []string{"operator", "listeners", "--format", "json"})
	v = jsonOf(t, r)
	if r.code != 0 || v["listening"].(float64) != 1 || v["malformed_receiver_files"].(float64) != 1 || v["adapter_absent"] != false {
		t.Fatalf("listeners = (%d, %s)", r.code, r.stdout)
	}
	row := v["rows"].([]any)[0].(map[string]any)
	if row["address"] != addr || row["tag"] != "listening" || row["cli"] != "Claude Code" || row["name"] != "Claude Code abcdef01" || row["wake_held"] != true || row["wake"] != "unarmed" {
		t.Fatalf("row = %v", row)
	}
	// The text form works too.
	if r := runCommand(t, []string{"operator", "listeners"}); r.code != 0 || !strings.Contains(r.stdout, "listening") {
		t.Fatalf("toon = (%d, %s)", r.code, r.stdout)
	}
	if r := runCommand(t, []string{"operator", "listeners", "extra"}); r.code == 0 || !strings.Contains(r.stdout, "Usage: akagent operator listeners") {
		t.Fatalf("usage = (%d, %s)", r.code, r.stdout)
	}
}

func TestOperatorListenersCollapsesStaleRegistrations(t *testing.T) {
	setupOperatorTest(t)
	a, b := "workflow:v1:"+strings.Repeat("11", 32), "workflow:v1:"+strings.Repeat("22", 32)
	solo := "workflow:v1:" + strings.Repeat("33", 32)
	for _, addr := range []string{a, b} {
		p := adapterReceiver(t, addr, "claude", "ready", os.Getpid())
		data, _ := os.ReadFile(p)
		data = []byte(strings.Replace(string(data), `"cli_pid":0,`, `"cli_pid":0,"hc_terminal":"t9","session_kind":"bg",`, 1))
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	adapterReceiver(t, solo, "claude", "ready", os.Getpid())
	v := jsonOf(t, runCommand(t, []string{"operator", "listeners", "--format", "json"}))
	rows := v["rows"].([]any)
	if len(rows) != 2 || v["stale_hidden"].(float64) != 1 || v["listening"].(float64) != 2 {
		t.Fatalf("default = %v", v)
	}
	var survivor map[string]any
	for _, r := range rows {
		if row := r.(map[string]any); row["address"] != solo {
			survivor = row
		}
	}
	if also, _ := survivor["also_registered"].([]any); len(also) != 1 {
		t.Fatalf("survivor = %v", survivor)
	}
	v = jsonOf(t, runCommand(t, []string{"operator", "listeners", "--all", "--format", "json"}))
	rows = v["rows"].([]any)
	stale := 0
	for _, r := range rows {
		if r.(map[string]any)["tag"] == "stale" {
			stale++
		}
	}
	if len(rows) != 3 || stale != 1 || v["stale"].(float64) != 1 || v["stale_hidden"] != nil {
		t.Fatalf("all = %v", v)
	}
}
