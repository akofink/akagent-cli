package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func noErrorText(t *testing.T, name, screen string) {
	t.Helper()
	for _, bad := range []string{"offline", "STALE", "error", "warning", "refused", "index_unavailable"} {
		if strings.Contains(screen, bad) {
			t.Fatalf("%s shows %q:\n%s", name, bad, screen)
		}
	}
}

// Two operator views over one store: an agent's withdraw, and an answer made in
// one view, make the item disappear from the other view without errors.
func TestTmuxTwoInstancesWithdrawAndAnswer(t *testing.T) {
	tmuxPath(t)
	sb := newSandbox(t)
	ids := sb.seed()
	a := newTmux(t, sb, 80, 24, sb.bin+" operator --refresh 1s")
	b := newTmux(t, sb, 80, 24, sb.bin+" operator --refresh 1s")
	a.waitFor("Merge PR 123?")
	b.waitFor("Merge PR 123?")

	// 1. The sender withdraws its ask while both views show it.
	out := sb.mustRun("operator", "withdraw", ids["merge"], "--from", "agent:one", "--reason", "the PR was closed", "--format", "json")
	if !strings.Contains(out, `"status":"withdrawn"`) {
		t.Fatalf("withdraw = %s", out)
	}
	for name, tm := range map[string]*tmuxSession{"A": a, "B": b} {
		var screen string
		waitUntil(t, name+" drops the withdrawn ask", 10*time.Second, func() bool {
			screen = tm.screen()
			return !strings.Contains(screen, "Merge PR 123?") && strings.Contains(screen, "withdrawn 1")
		})
		noErrorText(t, name, screen)
		mustContain(t, screen, "open 4")
	}
	if !sb.askAcked(ids["merge"]) {
		t.Fatal("the ask must be closed in the store")
	}
	// Nothing was sent to the agent.
	for _, m := range sb.inbox("agent:one") {
		t.Fatalf("agent:one was sent %+v", m)
	}
	// Viewing the thread in A clears the count in A, and (shared index) in B at its next refresh.
	a.keys("T", "Enter")
	a.waitFor("withdrawn by agent:one: the PR was closed")
	a.keys("Escape", "Escape")
	waitUntil(t, "withdrawn count clears once viewed", 10*time.Second, func() bool {
		return !strings.Contains(a.screen(), "withdrawn 1") && !strings.Contains(b.screen(), "withdrawn 1")
	})

	// 2. An answer made in A removes the item from B.
	a.waitFor("Which region?")
	a.keys("2")
	waitUntil(t, "poll answered", 5*time.Second, func() bool { return sb.answerFor("agent:two", ids["region"]) != "" })
	var screen string
	waitUntil(t, "B drops the answered ask", 10*time.Second, func() bool {
		screen = b.screen()
		return !strings.Contains(screen, "Which region?")
	})
	noErrorText(t, "B", screen)

	b.keys("q")
	a.keys("q")
}

// Concurrent writers to the thread index (sends, withdrawals, and two views
// ingesting) lose no line and duplicate none.
func TestTmuxConcurrentIndexWritersLoseAndDuplicateNothing(t *testing.T) {
	tmuxPath(t)
	sb := newSandbox(t)
	const asks, sends = 6, 24
	var askIDs []string
	for i := 0; i < asks; i++ {
		out := sb.mustRun("operator", "ask", "--format", "json", "--dedupe", fmt.Sprintf("c%d", i), "--from", fmt.Sprintf("agent:w%d", i), "--type", "confirm", "--title", fmt.Sprintf("Question %d", i))
		var v struct{ ID string }
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			t.Fatal(err)
		}
		askIDs = append(askIDs, v.ID)
	}
	a := newTmux(t, sb, 80, 24, sb.bin+" operator --refresh 1s")
	b := newTmux(t, sb, 80, 24, sb.bin+" operator --refresh 1s")
	a.waitFor("Question 0")
	b.waitFor("Question 0")

	var wg sync.WaitGroup
	fail := make(chan string, 64)
	run := func(args ...string) {
		defer wg.Done()
		if out, err := sb.run(args...); err != nil {
			fail <- fmt.Sprintf("%v: %v %s", args, err, out)
		}
	}
	for i := 0; i < asks; i++ {
		wg.Add(1)
		go run("operator", "withdraw", askIDs[i], "--from", fmt.Sprintf("agent:w%d", i), "--reason", fmt.Sprintf("r%d", i))
	}
	for i := 0; i < sends; i++ {
		wg.Add(1)
		// Incoming replies from agents (ingested by the views) and operator sends.
		if i%2 == 0 {
			go run("message", "send", "--to", "operator:"+shortHost(), "--from", fmt.Sprintf("agent:r%d", i), "--id", fmt.Sprintf("cc-in-%d", i), "--text", fmt.Sprintf("reply %d", i))
		} else {
			go run("operator", "send", "--to", fmt.Sprintf("agent:r%d", i%5), "--id", fmt.Sprintf("op-cc-%d", i), "--text", fmt.Sprintf("note %d", i))
		}
	}
	wg.Wait()
	close(fail)
	for f := range fail {
		t.Error(f)
	}
	// Let both views and one CLI refresh drain everything.
	waitUntil(t, "all asks closed", 15*time.Second, func() bool {
		out := sb.mustRun("operator", "list", "--format", "json")
		return strings.Contains(out, `"open":0`)
	})
	time.Sleep(2500 * time.Millisecond)

	data, err := os.ReadFile(filepath.Join(sb.stateRoot(), "operator-threads.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	lines := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		lines++
		var r struct {
			Kind string `json:"k"`
			ID   string `json:"id"`
			Sys  string `json:"sys"`
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("corrupt index line %q: %v", line, err)
		}
		if r.Kind == "msg" {
			seen[r.ID]++
		}
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("%s appears %d times", id, n)
		}
	}
	want := asks + sends
	if len(seen) != want {
		t.Fatalf("index holds %d distinct messages, want %d (%d lines)", len(seen), want, lines)
	}
	for _, id := range askIDs {
		if seen["wd-"+id] != 1 {
			t.Fatalf("withdrawal of %s recorded %d times", id, seen["wd-"+id])
		}
	}
	for name, tm := range map[string]*tmuxSession{"A": a, "B": b} {
		screen := tm.screen()
		noErrorText(t, name, screen)
		if strings.Contains(screen, "Question ") {
			t.Fatalf("%s still shows a withdrawn ask:\n%s", name, screen)
		}
	}
}

func shortHost() string {
	h, _ := os.Hostname()
	if i := strings.IndexByte(h, '.'); i > 0 {
		h = h[:i]
	}
	return strings.ToLower(strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '+', r == '-':
			return r
		}
		return '-'
	}, h))
}
