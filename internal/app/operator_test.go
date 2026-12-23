package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
)

// clearAgentEnv makes the test process look like the operator's own shell.
func clearAgentEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"AKAGENT_TASK_ID", "AKAGENT_EXECUTION_ID", "AGENT_INBOX_MODE", "AKAGENT_OPERATOR"} {
		t.Setenv(name, "")
	}
}

func setupOperatorTest(t *testing.T) {
	t.Helper()
	setupTaskCommandTest(t)
	clearAgentEnv(t)
}

func jsonOf(t *testing.T, r commandResult) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
		t.Fatalf("not json (%d): %q", r.code, r.stdout)
	}
	return out
}

func opAsk(t *testing.T, from, title string, extra ...string) commandResult {
	t.Helper()
	args := append([]string{"operator", "ask", "--from", from, "--type", "confirm", "--title", title, "--format", "json"}, extra...)
	return runCommand(t, args)
}

func opList(t *testing.T) map[string]any {
	t.Helper()
	r := runCommand(t, []string{"operator", "list", "--format", "json"})
	if r.code != 0 {
		t.Fatalf("list = (%d, %q)", r.code, r.stdout)
	}
	return jsonOf(t, r)
}

func askIDs(list map[string]any) []string {
	var ids []string
	for _, a := range list["asks"].([]any) {
		ids = append(ids, a.(map[string]any)["id"].(string))
	}
	return ids
}

func TestOperatorAskListAnswerAckFYIRoundTrip(t *testing.T) {
	setupOperatorTest(t)
	created := opAsk(t, "agent:one", "Merge PR 123?", "--blocking", "--urgency", "high", "--recommended", "n", "--dedupe", "pr123", "--task", "task-1", "--detail", "short", "--artifact", "https://example.test/pr/123")
	if created.code != 0 || jsonOf(t, created)["status"] != "created" || jsonOf(t, created)["id"] != "ask-agent-one-pr123" {
		t.Fatalf("ask = (%d, %q)", created.code, created.stdout)
	}
	fyi := runCommand(t, []string{"operator", "ask", "--from", "agent:two", "--type", "ack", "--title", "build done", "--format", "json"})
	if fyi.code != 0 {
		t.Fatalf("fyi ask = %q", fyi.stdout)
	}
	list := opList(t)
	if list["open"].(float64) != 2 || list["blocking"].(float64) != 1 || list["fyi"].(float64) != 1 || list["operator"] != operator.Address() {
		t.Fatalf("list counts = %v", list)
	}
	first := list["asks"].([]any)[0].(map[string]any)
	if first["id"] != "ask-agent-one-pr123" || first["options"] != "y=yes,n=no" || first["recommended"] != "n" || first["artifact"] != "https://example.test/pr/123" {
		t.Fatalf("first ask = %v", first)
	}
	if got := fmt.Sprint(first["choices"]); got != "[map[key:y label:yes] map[key:n label:no]]" || first["revision"] != float64(0) {
		t.Fatalf("first ask choices and revision = %v", first)
	}
	if _, err := time.Parse(time.RFC3339, first["created_at"].(string)); err != nil {
		t.Fatalf("created_at: %v", err)
	}
	if second := list["asks"].([]any)[1].(map[string]any); fmt.Sprint(second["choices"]) != "[]" {
		t.Fatalf("notice choices = %v", second["choices"])
	}
	toon := runCommand(t, []string{"operator", "list"})
	if strings.Contains(toon.stdout, "choices") || strings.Contains(toon.stdout, "created_at") {
		t.Fatalf("toon list gained JSON fields: %q", toon.stdout)
	}
	if !strings.HasPrefix(toon.stdout, "open: 2\nblocking: 1\nfyi: 1\n") || !strings.Contains(toon.stdout, "asks[2]{rank,id,type,") {
		t.Fatalf("toon list = %q", toon.stdout)
	}
	bare := runCommand(t, []string{"operator"})
	if bare.stdout != toon.stdout {
		t.Fatalf("bare operator differs from list:\n%s\n%s", bare.stdout, toon.stdout)
	}

	if bad := runCommand(t, []string{"operator", "answer", "ask-agent-one-pr123", "--choice", "maybe"}); bad.code != 2 {
		t.Fatalf("bad choice = (%d, %q)", bad.code, bad.stdout)
	}
	ans := runCommand(t, []string{"operator", "answer", "ask-agent-one-pr123", "--choice", "y", "--note", "ship it", "--format", "json"})
	if ans.code != 0 || jsonOf(t, ans)["answer_id"] != "ans-ask-agent-one-pr123" {
		t.Fatalf("answer = (%d, %q)", ans.code, ans.stdout)
	}
	reply := runCommand(t, []string{"message", "read", "ans-ask-agent-one-pr123", "--inbox", "agent:one", "--format", "json"})
	for _, want := range []string{`"reply_to":"ask-agent-one-pr123"`, `"from":"` + operator.Address() + `"`, `\"choice\":\"y\"`, `\"note\":\"ship it\"`} {
		if !strings.Contains(reply.stdout, want) {
			t.Fatalf("reply missing %s: %q", want, reply.stdout)
		}
	}
	ask := runCommand(t, []string{"message", "read", "ask-agent-one-pr123", "--inbox", operator.Address(), "--format", "json"})
	if !strings.Contains(ask.stdout, `"acked_by":"`+operator.Address()+`"`) {
		t.Fatalf("ask not acked: %q", ask.stdout)
	}
	if again := runCommand(t, []string{"operator", "answer", "ask-agent-one-pr123", "--choice", "y"}); again.code != 1 || !strings.Contains(again.stdout, "already_closed") {
		t.Fatalf("second answer = (%d, %q)", again.code, again.stdout)
	}

	acked := runCommand(t, []string{"operator", "ack-fyi", "--sender", "agent:two", "--format", "json"})
	if acked.code != 0 || jsonOf(t, acked)["acked"].(float64) != 1 {
		t.Fatalf("ack-fyi = (%d, %q)", acked.code, acked.stdout)
	}
	if empty := opList(t); empty["open"].(float64) != 0 {
		t.Fatalf("queue not empty: %v", empty)
	}
}

func TestOperatorAskCapPerSender(t *testing.T) {
	setupOperatorTest(t)
	for i := 0; i < operator.MaxOpenPerSender; i++ {
		if r := opAsk(t, "agent:busy", fmt.Sprintf("q%d", i), "--dedupe", fmt.Sprintf("k%d", i)); r.code != 0 {
			t.Fatalf("ask %d = (%d, %q)", i, r.code, r.stdout)
		}
	}
	over := runCommand(t, []string{"operator", "ask", "--from", "agent:busy", "--type", "confirm", "--title", "q6", "--dedupe", "k6"})
	if over.code != 1 || !strings.Contains(over.stdout, "category: ask_cap_reached") || !strings.Contains(over.stdout, "cap of 5") || !strings.Contains(over.stdout, "retryable: false") {
		t.Fatalf("6th ask = (%d, %q)", over.code, over.stdout)
	}
	if retry := opAsk(t, "agent:busy", "q0", "--dedupe", "k0"); retry.code != 0 || jsonOf(t, retry)["status"] != "already_open" {
		t.Fatalf("retry at cap = (%d, %q)", retry.code, retry.stdout)
	}
	if other := opAsk(t, "agent:calm", "fine"); other.code != 0 {
		t.Fatalf("other sender refused: %q", other.stdout)
	}
	if ans := runCommand(t, []string{"operator", "answer", "ask-agent-busy-k0", "--choice", "y"}); ans.code != 0 {
		t.Fatalf("answer = %q", ans.stdout)
	}
	if r := opAsk(t, "agent:busy", "q6", "--dedupe", "k6"); r.code != 0 {
		t.Fatalf("ask after answering = (%d, %q)", r.code, r.stdout)
	}
}

func TestOperatorDedupeAlreadyOpen(t *testing.T) {
	setupOperatorTest(t)
	first := opAsk(t, "agent:one", "Merge?", "--dedupe", "m1")
	same := opAsk(t, "agent:one", "Merge?", "--dedupe", "m1")
	changed := opAsk(t, "agent:one", "Merge now?", "--dedupe", "m1")
	for name, r := range map[string]commandResult{"same": same, "changed": changed} {
		if r.code != 0 || jsonOf(t, r)["status"] != "already_open" || jsonOf(t, r)["id"] != jsonOf(t, first)["id"] {
			t.Fatalf("%s retry = (%d, %q)", name, r.code, r.stdout)
		}
	}
	if list := opList(t); list["open"].(float64) != 1 {
		t.Fatalf("dedupe left %v open", list["open"])
	}
	if ans := runCommand(t, []string{"operator", "answer", "ask-agent-one-m1", "--choice", "n"}); ans.code != 0 {
		t.Fatal(ans.stdout)
	}
	if closed := opAsk(t, "agent:one", "Merge?", "--dedupe", "m1"); closed.code != 0 || jsonOf(t, closed)["status"] != "already_closed" {
		t.Fatalf("identical after answer = (%d, %q)", closed.code, closed.stdout)
	}
	if conflict := opAsk(t, "agent:one", "Different", "--dedupe", "m1"); conflict.code != 1 || !strings.Contains(conflict.stdout, "category: conflict") {
		t.Fatalf("changed after answer = (%d, %q)", conflict.code, conflict.stdout)
	}
	if other := opAsk(t, "agent:two", "Merge?", "--dedupe", "m1"); other.code != 0 || jsonOf(t, other)["id"] != "ask-agent-two-m1" {
		t.Fatalf("ids are sender scoped: %q", other.stdout)
	}
}

func TestOperatorDeterministicEnvelope(t *testing.T) {
	setupOperatorTest(t)
	for _, bad := range []string{"2h", "30m", "in 2h", "now", "tomorrow", "2026-12-01T10:00:00", "+1d"} {
		r := opAsk(t, "agent:one", "x", "--expires", bad)
		if r.code != 2 || !strings.Contains(r.stdout, "absolute RFC3339") {
			t.Fatalf("--expires %q = (%d, %q)", bad, r.code, r.stdout)
		}
	}
	if past := opAsk(t, "agent:one", "x", "--expires", "2020-01-01T00:00:00Z"); past.code != 2 {
		t.Fatalf("past expires = (%d, %q)", past.code, past.stdout)
	}
	args := []string{"--dedupe", "det", "--expires", "2099-01-01T00:00:00-05:00", "--blocking", "--option", "y=yes", "--option", "n=no", "--default", "n"}
	a := opAsk(t, "agent:one", "Same body", args...)
	b := opAsk(t, "agent:one", "Same body", args...)
	if jsonOf(t, a)["status"] != "created" || jsonOf(t, b)["status"] != "already_open" {
		t.Fatalf("retry: %q %q", a.stdout, b.stdout)
	}
	read := runCommand(t, []string{"message", "read", "ask-agent-one-det", "--inbox", operator.Address(), "--format", "json"})
	if !strings.Contains(read.stdout, `\"expires\":\"2099-01-01T05:00:00Z\"`) || regexp.MustCompile(`created|now|ttl`).MatchString(strings.SplitN(read.stdout, `"text"`, 2)[1]) {
		t.Fatalf("envelope not absolute/deterministic: %q", read.stdout)
	}
}

func TestOperatorSecretRefusal(t *testing.T) {
	setupOperatorTest(t)
	r := runCommand(t, []string{"operator", "ask", "--from", "agent:one", "--type", "provide", "--title", "API token", "--secret"})
	if r.code != 1 || !strings.Contains(r.stdout, "category: secret_refused") || !strings.Contains(r.stdout, "credential") {
		t.Fatalf("secret ask = (%d, %q)", r.code, r.stdout)
	}
	if list := opList(t); list["open"].(float64) != 0 {
		t.Fatal("secret ask must not be stored")
	}
	raw := runCommand(t, []string{"message", "send", "--to", operator.Address(), "--from", "agent:raw", "--id", "ask-raw-secret", "--text", operator.AskTag + `{"type":"provide","title":"pw","urgency":"normal","blocking":true,"secret":true}`})
	if raw.code != 0 {
		t.Fatal(raw.stdout)
	}
	if listed := opList(t); listed["open"].(float64) != 1 {
		t.Fatal("raw ask should be listed")
	}
	ans := runCommand(t, []string{"operator", "answer", "ask-raw-secret", "--text", "hunter2"})
	if ans.code != 1 || !strings.Contains(ans.stdout, "secret_refused") || strings.Contains(ans.stdout, "hunter2") {
		t.Fatalf("secret answer = (%d, %q)", ans.code, ans.stdout)
	}
	if listed := opList(t); listed["open"].(float64) != 1 {
		t.Fatal("refused answer must leave the ask open")
	}
}

func TestOperatorAnswerRefusedFromAgentEnvironment(t *testing.T) {
	setupOperatorTest(t)
	opAsk(t, "agent:one", "Merge?", "--dedupe", "m")
	opAsk(t, "agent:one", "note", "--dedupe", "n")
	for _, env := range [][2]string{{"AKAGENT_TASK_ID", "task-9"}, {"AKAGENT_EXECUTION_ID", "exec-9"}, {"AGENT_INBOX_MODE", "unattended"}} {
		t.Run(env[0], func(t *testing.T) {
			t.Setenv(env[0], env[1])
			ans := runCommand(t, []string{"operator", "answer", "ask-agent-one-m", "--choice", "y"})
			if ans.code != 1 || !strings.Contains(ans.stdout, "category: refused") || !strings.Contains(ans.stdout, "guard rail") {
				t.Fatalf("answer = (%d, %q)", ans.code, ans.stdout)
			}
			if ack := runCommand(t, []string{"operator", "ack-fyi"}); ack.code != 1 || !strings.Contains(ack.stdout, "category: refused") {
				t.Fatalf("ack-fyi = (%d, %q)", ack.code, ack.stdout)
			}
			// Asking and listing remain available to agents.
			if ask := opAsk(t, "agent:one", "still works", "--dedupe", "ok-"+strings.ToLower(env[0])); ask.code != 0 {
				t.Fatalf("agent ask refused: %q", ask.stdout)
			}
			status := runCommand(t, []string{"operator", "status", "--format", "json"})
			if !strings.Contains(status.stdout, `"agent_environment":true`) {
				t.Fatalf("status = %q", status.stdout)
			}
		})
	}
	if list := opList(t); list["blocking"].(float64) != 0 || list["open"].(float64) < 2 {
		t.Fatalf("refusals must not close asks: %v", list)
	}
	if ans := runCommand(t, []string{"operator", "answer", "ask-agent-one-m", "--choice", "y"}); ans.code != 0 {
		t.Fatalf("operator shell answer = %q", ans.stdout)
	}
}

func TestOperatorListRankingAndNeutralization(t *testing.T) {
	setupOperatorTest(t)
	opAsk(t, "agent:a", "low normal", "--urgency", "low", "--dedupe", "1")
	opAsk(t, "agent:a", "now nonblocking", "--urgency", "now", "--dedupe", "2")
	opAsk(t, "agent:b", "blocking low", "--urgency", "low", "--blocking", "--dedupe", "3")
	opAsk(t, "agent:b", "blocking now", "--urgency", "now", "--blocking", "--dedupe", "4")
	opAsk(t, "agent:b", "normal", "--dedupe", "5")
	opAsk(t, "agent:c", "evil \x1b]0;pwned\x07 title\n\rnext", "--dedupe", "6")
	list := opList(t)
	ids := askIDs(list)
	want := []string{"ask-agent-b-4", "ask-agent-b-3", "ask-agent-a-2", "ask-agent-b-5", "ask-agent-c-6", "ask-agent-a-1"}
	// normal-urgency asks tie on urgency and rank oldest first.
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("rank = %v, want %v", ids, want)
	}
	evil := list["asks"].([]any)[4].(map[string]any)["title"].(string)
	if strings.ContainsAny(evil, "\x1b\x07\r\n") {
		t.Fatalf("controls survived: %q", evil)
	}
	raw := runCommand(t, []string{"message", "send", "--to", operator.Address(), "--from", "agent:raw", "--id", "ask-raw-1", "--text", "akagent.ask/v1 {not json"})
	if raw.code != 0 {
		t.Fatal(raw.stdout)
	}
	after := opList(t)
	if after["malformed"].(float64) != 1 || !strings.Contains(strings.Join(askIDs(after), ","), "ask-raw-1") {
		t.Fatalf("malformed not listed: %v", after)
	}
}

func TestOperatorListKeepsDetailLines(t *testing.T) {
	setupOperatorTest(t)
	opAsk(t, "agent:a", "add a domain", "--detail", "Why: it locks the name.\r\n1. Open \x1b[31msettings\r2. Add it")
	got := opList(t)["asks"].([]any)[0].(map[string]any)["detail"]
	if want := "Why: it locks the name.\n1. Open ?[31msettings?2. Add it"; got != want {
		t.Fatalf("detail = %q, want %q", got, want)
	}
	toon := runCommand(t, []string{"operator", "list"})
	if toon.code != 0 || !strings.Contains(toon.stdout, `it locks the name.\n1. Open`) {
		t.Fatalf("toon list = (%d, %q)", toon.code, toon.stdout)
	}
	if got := operator.NeutralizeLines("ab\ncd\nef", 4); got != "ab\nc..." {
		t.Fatalf("total cap = %q", got)
	}
}

func TestOperatorUsageErrorsAndHelp(t *testing.T) {
	setupOperatorTest(t)
	for _, args := range [][]string{
		{"operator", "ask"},
		{"operator", "ask", "--from", "a:b", "--type", "poll", "--title", "t", "--option", "novalue"},
		{"operator", "ask", "--from", "a:b", "--type", "confirm", "--title", "t", "--bogus", "x"},
		{"operator", "answer"},
		{"operator", "dismiss"},
		{"operator", "send", "--to", "agent:one"},
		{"operator", "send", "--text", "x"},
		{"operator", "nonsense"},
		{"operator", "list", "extra"},
	} {
		if r := runCommand(t, args); r.code != 2 || !strings.Contains(r.stdout, "category: usage") {
			t.Fatalf("%v = (%d, %q)", args, r.code, r.stdout)
		}
	}
	for _, sub := range []string{"", "ask", "list", "answer", "ack-fyi", "status"} {
		args := []string{"operator", "--help"}
		if sub != "" {
			args = []string{"operator", sub, "--help"}
		}
		if r := runCommand(t, args); r.code != 0 || !strings.Contains(r.stdout, "Usage") {
			t.Fatalf("%v help = (%d, %q)", args, r.code, r.stdout)
		}
	}
}

// snapshotTree records every path, mode, size, and content under root.
func snapshotTree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		line := fmt.Sprintf("%s|%v|%d|%d", path, info.Mode(), info.Size(), info.ModTime().UnixNano())
		if !info.IsDir() {
			data, _ := os.ReadFile(path)
			line += "|" + string(data)
		}
		out = append(out, line)
		return nil
	})
	sort.Strings(out)
	return out
}

func TestOperatorKillSwitch(t *testing.T) {
	subs := [][]string{
		{"operator"},
		{"operator", "list"},
		{"operator", "ask", "--from", "agent:one", "--type", "confirm", "--title", "t"},
		{"operator", "answer", "ask-agent-one-x", "--choice", "y"},
		{"operator", "ack-fyi"},
		{"operator", "dismiss", "ask-agent-one-x"},
		{"operator", "send", "--to", "agent:one", "--text", "hi"},
		{"operator", "list", "--format", "json"},
		{"operator", "withdraw", "ask-agent-one-x", "--from", "agent:one", "--reason", "gone"},
		{"operator", "listeners"},
	}
	modes := map[string]func(t *testing.T, stateRoot string){
		"env":           func(t *testing.T, _ string) { t.Setenv("AKAGENT_OPERATOR", "off") },
		"env-uppercase": func(t *testing.T, _ string) { t.Setenv("AKAGENT_OPERATOR", "OFF") },
		"marker": func(t *testing.T, stateRoot string) {
			if err := os.MkdirAll(stateRoot, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(stateRoot, "operator.disabled"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, disable := range modes {
		t.Run(name+"/fresh store untouched", func(t *testing.T) {
			setupOperatorTest(t)
			stateRoot := filepath.Join(os.Getenv("XDG_STATE_HOME"), "akagent")
			disable(t, stateRoot)
			before := snapshotTree(t, os.Getenv("XDG_STATE_HOME"))
			for _, args := range subs {
				r := runCommand(t, args)
				if r.code != 1 || !strings.Contains(r.stdout, "category: disabled") || !strings.Contains(r.stdout, "retryable: false") || !strings.Contains(r.stdout, "report_up") || !strings.Contains(r.stdout, "pane") {
					t.Fatalf("%v disabled = (%d, %q)", args, r.code, r.stdout)
				}
			}
			after := snapshotTree(t, os.Getenv("XDG_STATE_HOME"))
			if strings.Join(before, "\n") != strings.Join(after, "\n") {
				t.Fatalf("state changed while disabled:\nbefore %v\nafter %v", before, after)
			}
			if _, err := os.Stat(filepath.Join(stateRoot, "messages")); err == nil {
				t.Fatal("messages directory was created while disabled")
			}
			st := runCommand(t, []string{"operator", "status", "--format", "json"})
			if st.code != 0 || !strings.Contains(st.stdout, `"enabled":false`) || !strings.Contains(st.stdout, `"reason"`) {
				t.Fatalf("status = (%d, %q)", st.code, st.stdout)
			}
			if name == "marker" && !strings.Contains(st.stdout, "operator.disabled") {
				t.Fatalf("status should name the marker: %q", st.stdout)
			}
			if name != "marker" && !strings.Contains(st.stdout, "AKAGENT_OPERATOR") {
				t.Fatalf("status should name the env var: %q", st.stdout)
			}
		})
		t.Run(name+"/existing messages untouched", func(t *testing.T) {
			setupOperatorTest(t)
			if r := opAsk(t, "agent:one", "pending", "--blocking", "--dedupe", "p"); r.code != 0 {
				t.Fatal(r.stdout)
			}
			stateRoot := filepath.Join(os.Getenv("XDG_STATE_HOME"), "akagent")
			disable(t, stateRoot)
			base := os.Getenv("XDG_STATE_HOME")
			before := snapshotTree(t, base)
			for _, args := range [][]string{
				{"operator", "answer", "ask-agent-one-p", "--choice", "y"},
				{"operator", "ack-fyi"},
				{"operator", "dismiss", "ask-agent-one-p"},
				{"operator", "send", "--to", "agent:one", "--text", "hi"},
				{"operator", "list"},
				{"operator", "withdraw", "ask-agent-one-p", "--from", "agent:one"},
				{"operator", "listeners"},
				{"operator", "ask", "--from", "agent:one", "--type", "confirm", "--title", "more", "--dedupe", "q"},
			} {
				if r := runCommand(t, args); r.code != 1 || !strings.Contains(r.stdout, "category: disabled") {
					t.Fatalf("%v = (%d, %q)", args, r.code, r.stdout)
				}
			}
			if after := snapshotTree(t, base); strings.Join(before, "\n") != strings.Join(after, "\n") {
				t.Fatal("store changed while disabled")
			}
		})
	}
	t.Run("on again", func(t *testing.T) {
		setupOperatorTest(t)
		t.Setenv("AKAGENT_OPERATOR", "off")
		if r := runCommand(t, []string{"operator", "list"}); r.code != 1 {
			t.Fatal("expected disabled")
		}
		t.Setenv("AKAGENT_OPERATOR", "on")
		if r := runCommand(t, []string{"operator", "list"}); r.code != 0 {
			t.Fatalf("on = %q", r.stdout)
		}
		st := runCommand(t, []string{"operator", "status", "--format", "json"})
		if !strings.Contains(st.stdout, `"enabled":true`) {
			t.Fatalf("status = %q", st.stdout)
		}
	})
}

var timestampPattern = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)

// TestOperatorSwitchDoesNotAffectOtherCommands proves message, task, worker,
// and repository commands behave identically with the switch off and on.
func TestOperatorSwitchDoesNotAffectOtherCommands(t *testing.T) {
	script := [][]string{
		{"message", "send", "--to", "task:r", "--from", "task:s", "--text", "hi", "--id", "m1"},
		{"message", "send", "--to", "task:r", "--from", "task:s", "--text", "hi", "--id", "m1", "--format", "json"},
		{"message", "listen", "--inbox", "task:r"},
		{"message", "read", "m1", "--inbox", "task:r", "--format", "json"},
		{"message", "ack", "m1", "--inbox", "task:r", "--by", "task:r"},
		{"message", "listen", "--inbox", "task:r", "--format", "json"},
		{"message", "send", "--to", "operator:manual", "--from", "agent:x", "--text", "plain message to a lookalike address", "--id", "m2"},
		{"message", "listen", "--inbox", "operator:manual"},
		{"task", "begin", "switch-task", "--title", "Switch check", "--execution-id", "switch-exec", "--command", "check"},
		{"task", "inspect", "switch-task", "--format", "json"},
		{"task", "list"},
		{"task", "list", "--format", "json"},
		{"worker", "inspect"},
		{"repository", "list"},
		{"message", "send", "--help"},
		{"bogus"},
	}
	run := func(t *testing.T, prepare func(t *testing.T, stateRoot string)) []string {
		setupOperatorTest(t)
		prepare(t, filepath.Join(os.Getenv("XDG_STATE_HOME"), "akagent"))
		var out []string
		for _, args := range script {
			r := runCommand(t, args)
			out = append(out, fmt.Sprintf("%v => %d\n%s", args, r.code, timestampPattern.ReplaceAllString(r.stdout, "<time>")))
		}
		return out
	}
	on := run(t, func(*testing.T, string) {})
	variants := map[string]func(t *testing.T, stateRoot string){
		"env off": func(t *testing.T, _ string) { t.Setenv("AKAGENT_OPERATOR", "off") },
		"marker": func(t *testing.T, root string) {
			_ = os.MkdirAll(root, 0o700)
			if err := os.WriteFile(filepath.Join(root, "operator.disabled"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, prep := range variants {
		off := run(t, prep)
		for i := range on {
			if on[i] != off[i] {
				t.Fatalf("%s changed behavior of %v:\non:  %s\noff: %s", name, script[i], on[i], off[i])
			}
		}
	}
	if !strings.Contains(on[2], "hi") || !strings.Contains(on[7], "plain message") || !strings.Contains(on[8], "switch-task") || strings.Contains(on[8], "error") {
		t.Fatalf("script did not exercise the store: %v", on)
	}
}

func TestOperatorDismissAndSendCommands(t *testing.T) {
	setupOperatorTest(t)
	ask := opAskArgs(t, "agent:one", "confirm", "Merge?", "--dedupe", "m")
	blocking := opAskArgs(t, "agent:one", "confirm", "Wait?", "--blocking", "--dedupe", "b")
	d := runCommand(t, []string{"operator", "dismiss", ask, "--format", "json"})
	if d.code != 0 || jsonOf(t, d)["reply_id"] != "dis-"+ask || jsonOf(t, d)["replied"] != true {
		t.Fatalf("dismiss = (%d, %q)", d.code, d.stdout)
	}
	read := runCommand(t, []string{"message", "read", "dis-" + ask, "--inbox", "agent:one", "--format", "json"})
	if !strings.Contains(read.stdout, `"reply_to":"`+ask+`"`) || !strings.Contains(read.stdout, `\"dismissed\":true`) || !strings.Contains(read.stdout, `"from":"`+operator.Address()+`"`) {
		t.Fatalf("dismiss reply = %q", read.stdout)
	}
	if again := runCommand(t, []string{"operator", "dismiss", ask}); again.code != 1 || !strings.Contains(again.stdout, "already_closed") {
		t.Fatalf("second dismiss = (%d, %q)", again.code, again.stdout)
	}
	if b := runCommand(t, []string{"operator", "dismiss", blocking, "--note", "obsolete"}); b.code != 0 {
		t.Fatalf("blocking dismiss = (%d, %q)", b.code, b.stdout)
	}
	if left := opList(t); len(askIDs(left)) != 0 {
		t.Fatalf("still open: %v", askIDs(left))
	}

	sent := runCommand(t, []string{"operator", "send", "--to", "task:worker", "--text", "pause please", "--reply-to", "prior-1", "--format", "json"})
	out := jsonOf(t, sent)
	id, _ := out["id"].(string)
	if sent.code != 0 || !strings.HasPrefix(id, "op-") || out["to"] != "task:worker" || out["from"] != operator.Address() {
		t.Fatalf("send = (%d, %q)", sent.code, sent.stdout)
	}
	got := runCommand(t, []string{"message", "read", id, "--inbox", "task:worker", "--format", "json"})
	if !strings.Contains(got.stdout, `"text":"pause please"`) || !strings.Contains(got.stdout, `"reply_to":"prior-1"`) {
		t.Fatalf("stored = %q", got.stdout)
	}
	for _, args := range [][]string{
		{"operator", "send", "--to", "bad address", "--text", "x"},
		{"operator", "send", "--to", "task:worker", "--text", strings.Repeat("x", 16385)},
	} {
		if r := runCommand(t, args); r.code != 2 || !strings.Contains(r.stdout, "category: usage") {
			t.Fatalf("%v = (%d, %q)", args[:3], r.code, r.stdout)
		}
	}
}

func TestOperatorSendAndDismissRefusedFromAgentEnvironment(t *testing.T) {
	setupOperatorTest(t)
	ask := opAskArgs(t, "agent:one", "confirm", "Merge?", "--dedupe", "m")
	t.Setenv("AKAGENT_TASK_ID", "task-9")
	for _, args := range [][]string{{"operator", "send", "--to", "agent:two", "--text", "x"}, {"operator", "dismiss", ask}} {
		if r := runCommand(t, args); r.code != 1 || !strings.Contains(r.stdout, "category: refused") {
			t.Fatalf("%v = (%d, %q)", args, r.code, r.stdout)
		}
	}
	if r := runCommand(t, []string{"message", "read", "dis-" + ask, "--inbox", "agent:one"}); r.code == 0 {
		t.Fatal("refused dismiss sent a reply")
	}
}

func TestOperatorListJSONMultiBounds(t *testing.T) {
	setupOperatorTest(t)
	r := runCommand(t, []string{"operator", "ask", "--from", "agent:one", "--type", "multi", "--title", "Which?", "--option", "a=A", "--option", "b=B", "--option", "c=C", "--min", "1", "--max", "2", "--format", "json"})
	if r.code != 0 {
		t.Fatalf("ask = %q", r.stdout)
	}
	row := opList(t)["asks"].([]any)[0].(map[string]any)
	if row["min"] != float64(1) || row["max"] != float64(2) {
		t.Fatalf("bounds = %v", row)
	}
}
