package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func opAskArgs(t *testing.T, from, typ, title string, extra ...string) string {
	t.Helper()
	args := append([]string{"operator", "ask", "--from", from, "--type", typ, "--title", title, "--format", "json"}, extra...)
	r := runCommand(t, args)
	if r.code != 0 {
		t.Fatalf("ask %q = %d %s", title, r.code, r.stdout)
	}
	return jsonOf(t, r)["id"].(string)
}

func replyFor(t *testing.T, inbox, ask string) string {
	t.Helper()
	r := runCommand(t, []string{"message", "read", "ans-" + ask, "--inbox", inbox, "--format", "json"})
	if r.code != 0 {
		return ""
	}
	return r.stdout
}

func TestOperatorBareNonTTYFallsBackToList(t *testing.T) {
	setupOperatorTest(t)
	opAskArgs(t, "agent:one", "confirm", "Merge?", "--dedupe", "m")
	bare := runCommand(t, []string{"operator"})
	list := runCommand(t, []string{"operator", "list"})
	if bare.code != 0 || bare.stdout != list.stdout || strings.Contains(bare.stdout, "\x1b") {
		t.Fatalf("bare = %q, list = %q", bare.stdout, list.stdout)
	}
	for _, args := range [][]string{{"operator", "--once"}, {"operator", "--tui"}, {"operator", "--refresh", "2s"}} {
		if r := runCommand(t, args); r.code != 0 || r.stdout != list.stdout {
			t.Fatalf("%v = %d %q", args, r.code, r.stdout)
		}
	}
	js := runCommand(t, []string{"operator", "--format", "json"})
	if js.code != 0 || !strings.Contains(js.stdout, `"asks"`) {
		t.Fatalf("json = %q", js.stdout)
	}
}

func TestOperatorScriptedSessionRoundTrip(t *testing.T) {
	setupOperatorTest(t)
	merge := opAskArgs(t, "agent:one", "confirm", "Merge PR 1?", "--kind", "approval", "--expires", "2099-01-01T00:00:00Z", "--blocking", "--recommended", "n", "--dedupe", "m")
	poll := opAskArgs(t, "agent:two", "poll", "Region?", "--option", "a=east", "--option", "b=west", "--dedupe", "p")
	text := opAskArgs(t, "agent:three", "text", "Name?", "--dedupe", "t")
	fyi := opAskArgs(t, "agent:four", "ack", "done", "--dedupe", "f")
	r := runCommand(t, []string{"operator", "--keys", "2<Enter>2ihello world<Enter>jA", "--size", "80x24"})
	if r.code != 0 || strings.Count(r.stdout, "\n") != 24 {
		t.Fatalf("scripted = %d\n%s", r.code, r.stdout)
	}
	for ask, want := range map[string][2]string{merge: {"agent:one", `"choice":"n"`}, poll: {"agent:two", `"choice":"b"`}, text: {"agent:three", `"text":"hello world"`}} {
		if reply := replyFor(t, want[0], ask); !strings.Contains(reply, strings.ReplaceAll(want[1], `"`, `\"`)) && !strings.Contains(reply, want[1]) {
			t.Fatalf("reply for %s = %q, want %s", ask, reply, want[1])
		}
	}
	if left := opList(t); len(askIDs(left)) != 0 {
		t.Fatalf("still open after the session: %v (fyi %s)", askIDs(left), fyi)
	}
}

func TestOperatorScriptedKillSwitchScreen(t *testing.T) {
	setupOperatorTest(t)
	opAskArgs(t, "agent:one", "confirm", "Merge?", "--dedupe", "m")
	t.Setenv("AKAGENT_OPERATOR", "off")
	r := runCommand(t, []string{"operator", "--keys", "1"})
	if r.code != 0 || !strings.Contains(r.stdout, "disabled: environment AKAGENT_OPERATOR=off") || strings.Contains(r.stdout, "Merge?") {
		t.Fatalf("disabled screen = %d\n%s", r.code, r.stdout)
	}
	t.Setenv("AKAGENT_OPERATOR", "")
	root := os.Getenv("XDG_STATE_HOME")
	marker := filepath.Join(root, "akagent", "operator.disabled")
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := runCommand(t, []string{"operator", "--keys", "1"}); !strings.Contains(r.stdout, "disabled: marker file") {
		t.Fatalf("marker screen:\n%s", r.stdout)
	}
	if reply := replyFor(t, "agent:one", "ask-agent-one-m"); reply != "" {
		t.Fatalf("answer sent while disabled: %s", reply)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if r := runCommand(t, []string{"operator", "--keys", ""}); !strings.Contains(r.stdout, "Merge?") {
		t.Fatalf("recovered screen:\n%s", r.stdout)
	}
	// The plain list still reports the structured error while disabled.
	t.Setenv("AKAGENT_OPERATOR", "off")
	if r := runCommand(t, []string{"operator"}); r.code != 1 || !strings.Contains(r.stdout, "category: disabled") {
		t.Fatalf("non-tty disabled = %d %q", r.code, r.stdout)
	}
}

func TestOperatorScriptedUnreadableStoreShowsOffline(t *testing.T) {
	setupOperatorTest(t)
	opAskArgs(t, "agent:one", "confirm", "Merge?", "--dedupe", "m")
	state := filepath.Join(os.Getenv("XDG_STATE_HOME"), "akagent")
	messages := filepath.Join(state, "messages")
	if err := os.Chmod(messages, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(messages, 0o700); _ = os.Chmod(state, 0o700) })
	if _, err := os.ReadDir(messages); err == nil {
		t.Skip("running with privileges that ignore directory permissions")
	}
	r := runCommand(t, []string{"operator", "--keys", ""})
	if r.code != 0 || !strings.Contains(r.stdout, "offline:") || !strings.Contains(r.stdout, "STALE") {
		t.Fatalf("offline screen = %d\n%s", r.code, r.stdout)
	}
	// An unreadable state root cannot even be checked for the marker, so the
	// feature fails closed and the screen says disabled rather than offline.
	if err := os.Chmod(messages, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(state, 0); err != nil {
		t.Fatal(err)
	}
	if r := runCommand(t, []string{"operator", "--keys", ""}); !strings.Contains(r.stdout, "disabled: marker file") {
		t.Fatalf("unreadable root screen:\n%s", r.stdout)
	}
}

func TestOperatorScriptedCapAndBanner(t *testing.T) {
	setupOperatorTest(t)
	for i := 0; i < 21; i++ {
		for j := 0; j < 5; j++ {
			opAskArgs(t, fmt.Sprintf("agent:s%02d", i), "confirm", "q", "--dedupe", fmt.Sprintf("d%d", j))
		}
	}
	list := opList(t)
	if len(askIDs(list)) != 100 || list["banner"] == "" {
		t.Fatalf("list shows %d asks, banner %q", len(askIDs(list)), list["banner"])
	}
	r := runCommand(t, []string{"operator", "--keys", "", "--size", "120x30"})
	if !strings.Contains(r.stdout, "showing oldest 100 of 105 pending asks") || !strings.Contains(r.stdout, "open 100") {
		t.Fatalf("banner screen:\n%s", r.stdout)
	}
}

func TestOperatorTUIFlagValidation(t *testing.T) {
	setupOperatorTest(t)
	for _, args := range [][]string{
		{"operator", "--keys", "1", "--size", "huge"},
		{"operator", "--keys", "<Bogus>"},
		{"operator", "--keys", "1", "--refresh", "10ms"},
		{"operator", "--keys", "1", "--refresh", "1h"},
	} {
		if r := runCommand(t, args); r.code != 2 && r.code != 1 || !strings.Contains(r.stdout, "category: usage") {
			t.Fatalf("%v = %d %q", args, r.code, r.stdout)
		}
	}
	if r := runCommand(t, []string{"operator", "list", "--tui"}); r.code == 0 {
		t.Fatalf("the explicit list subcommand must stay strict: %q", r.stdout)
	}
}

func TestOperatorScriptedRefusesInAgentEnvironment(t *testing.T) {
	setupOperatorTest(t)
	id := opAskArgs(t, "agent:one", "confirm", "Merge?", "--dedupe", "m")
	t.Setenv("AKAGENT_TASK_ID", "some-task")
	r := runCommand(t, []string{"operator", "--keys", "1"})
	if !strings.Contains(r.stdout, "refused: dispatched-agent environment") || replyFor(t, "agent:one", id) != "" {
		t.Fatalf("agent env screen:\n%s", r.stdout)
	}
}

func TestOperatorScriptedComposeAndDismiss(t *testing.T) {
	setupOperatorTest(t)
	one := opAskArgs(t, "agent:one", "confirm", "Merge?", "--dedupe", "m")
	two := opAskArgs(t, "agent:two", "confirm", "Soft?", "--dedupe", "s")
	r := runCommand(t, []string{"operator", "--keys", "mhello there<Enter><Enter>jx", "--size", "80x24"})
	if r.code != 0 || !strings.Contains(r.stdout, "m message") {
		t.Fatalf("scripted = %d\n%s", r.code, r.stdout)
	}
	list := runCommand(t, []string{"message", "listen", "--inbox", "agent:one", "--format", "json"})
	if !strings.Contains(list.stdout, `"text":"hello there"`) || !strings.Contains(list.stdout, `"reply_to":"`+one+`"`) {
		t.Fatalf("note not delivered: %s", list.stdout)
	}
	if got := runCommand(t, []string{"message", "read", "dis-" + two, "--inbox", "agent:two"}); got.code != 0 {
		t.Fatalf("dismiss reply missing: %s", got.stdout)
	}
}
