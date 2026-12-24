package app

import (
	"strings"
	"testing"
	"time"
)

func TestOperatorApprovalAskRequiresExpiry(t *testing.T) {
	setupOperatorTest(t)
	base := []string{"operator", "ask", "--from", "agent:one", "--type", "confirm", "--kind", "approval", "--title", "Merge Bo's PR?", "--blocking", "--recommended", "n", "--dedupe", "m", "--format", "json"}
	open := func() float64 {
		return jsonOf(t, runCommand(t, []string{"operator", "list", "--format", "json"}))["total_pending"].(float64)
	}

	r := runCommand(t, base)
	if r.code != 2 || !strings.Contains(r.stdout, "needs --expires") || open() != 0 {
		t.Fatalf("new = %d %s", r.code, r.stdout)
	}
	got := approvalExpiryRecovery(base[2:], time.Date(2026, 12, 23, 10, 30, 0, 0, time.UTC))
	want := `akagent operator ask --from agent:one --type confirm --kind approval --title 'Merge Bo'\''s PR?' --blocking --recommended n --dedupe m --format json --expires 2026-12-30T10:00:00Z`
	if !strings.HasSuffix(got, "\n"+want) {
		t.Fatalf("recovery = %s", got)
	}

	// Another fault is reported first.
	bad := runCommand(t, append(append([]string{}, base...), "--option", "only=one"))
	if bad.code != 2 || strings.Contains(bad.stdout, "needs --expires") {
		t.Fatalf("invalid = %d %s", bad.code, bad.stdout)
	}

	sent := runCommand(t, append(append([]string{}, base...), "--expires", "2099-01-01T00:00:00Z"))
	if sent.code != 0 {
		t.Fatalf("with expiry = %d %s", sent.code, sent.stdout)
	}
	id := jsonOf(t, sent)["id"].(string)

	// A revision replaces the whole ask, so it cannot drop the expiry.
	revised := runCommand(t, append(append([]string{}, base...), "--revise", id))
	if revised.code != 2 || !strings.Contains(revised.stdout, "needs --expires") {
		t.Fatalf("revise = %d %s", revised.code, revised.stdout)
	}
	if list := runCommand(t, []string{"operator", "list", "--format", "json"}); !strings.Contains(list.stdout, "2099-01-01T00:00:00Z") {
		t.Fatalf("expiry lost: %s", list.stdout)
	}
}

func TestOperatorAskHelpStatesApprovalRule(t *testing.T) {
	setupOperatorTest(t)
	help := runCommand(t, []string{"operator", "ask", "--help"})
	lines := strings.Split(help.stdout, "\n")
	want := `rule: "A choice with an option that cannot be undone is an approval: send it with --kind approval and --expires."`
	if help.code != 0 || len(lines) < 3 || !strings.HasPrefix(lines[0], `usage: "Usage: akagent operator ask `) || lines[1] != want || !strings.HasPrefix(lines[2], "commands[2]: ") {
		t.Fatalf("help = %d %s", help.code, help.stdout)
	}
	if bad := runCommand(t, []string{"operator", "ask"}); strings.Contains(bad.stdout, "cannot be undone") {
		t.Fatalf("usage error = %s", bad.stdout)
	}
	if other := runCommand(t, []string{"operator", "list", "--help"}); strings.Contains(other.stdout, "rule:") {
		t.Fatalf("other help = %s", other.stdout)
	}
}
