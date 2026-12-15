package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Intent: the user asked for model selection in their own dispatch workflow;
// the approved plan has a dispatcher record why a task got its model with
// `--metadata` facts that akagent shows back without interpreting them.

func stdoutOf(t *testing.T, args ...string) string {
	t.Helper()
	result := runCommand(t, args)
	if result.code != 0 {
		t.Fatalf("%q = (%d, %q)", args, result.code, result.stdout)
	}
	return result.stdout
}

func listedMetadata(t *testing.T) map[string]map[string]string {
	t.Helper()
	var listed struct {
		Tasks []struct {
			ID       string            `json:"id"`
			Metadata map[string]string `json:"metadata"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(stdoutOf(t, "task", "list", "--all", "--format", "json")), &listed); err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]string{}
	for _, task := range listed.Tasks {
		byID[task.ID] = task.Metadata
	}
	return byID
}

func TestTaskMetadataShownAndAddedLater(t *testing.T) {
	setupTaskCommandTest(t)
	stdoutOf(t, "task", "create", "--task-id", "routed", "--title", "Fix login",
		"--metadata", "route.level_asked=hard", "--metadata", "route.reason=change with no finished basis, so level=hard")
	stdoutOf(t, "task", "create", "--task-id", "plain", "--title", "Docs chore")
	stdoutOf(t, "task", "finish", "routed", "failed", "rejected")
	stdoutOf(t, "task", "update", "routed", "--metadata", "route.level_asked=premium", "--metadata", "route.level_served=hard")

	want := "map[route.level_asked:premium route.level_served:hard route.reason:change with no finished basis, so level=hard]"
	listed := listedMetadata(t)
	if got := fmt.Sprint(listed["routed"]); got != want {
		t.Fatalf("listed metadata = %s, want %s", got, want)
	}
	if listed["plain"] != nil {
		t.Fatalf("task without facts listed metadata %v", listed["plain"])
	}

	block := "  metadata:\n    route.level_asked: premium\n    route.level_served: hard\n    route.reason: \"change with no finished basis, so level=hard\"\n"
	if got := stdoutOf(t, "task", "inspect", "routed"); !strings.Contains(got, block) {
		t.Fatalf("TOON inspect = %q, want block %q", got, block)
	}
	if got := stdoutOf(t, "task", "list", "--all"); !strings.Contains(got, "\n    metadata:\n      route.level_asked: premium\n") {
		t.Fatalf("TOON list = %q", got)
	}
	if got := stdoutOf(t, "task", "inspect", "routed", "--format", "json"); !strings.Contains(got, `"route.level_served":"hard"`) {
		t.Fatalf("JSON inspect = %q", got)
	}
	if got := stdoutOf(t, "task", "inspect", "routed", "--format", "human"); !strings.Contains(got, "    route.level_served: hard\n") {
		t.Fatalf("human inspect = %q", got)
	}
	if got := stdoutOf(t, "task", "inspect", "plain"); strings.Contains(got, "metadata") {
		t.Fatalf("task without facts = %q", got)
	}

	before := stdoutOf(t, "task", "events", "routed")
	if !strings.Contains(before, ",metadata\n") {
		t.Fatalf("events = %q, want a metadata event", before)
	}
	stdoutOf(t, "task", "update", "routed", "--metadata", "route.level_served=hard")
	if after := stdoutOf(t, "task", "events", "routed"); after != before {
		t.Fatalf("unchanged update added an event: %q", after)
	}
}

func TestTaskMetadataCreateReplay(t *testing.T) {
	setupTaskCommandTest(t)
	create := []string{"task", "create", "--task-id", "routed", "--title", "Fix login"}
	stdoutOf(t, append(create, "--metadata", "route.model=first")...)
	stdoutOf(t, create...)
	stdoutOf(t, append(create, "--metadata", "route.model=first")...)
	for _, fact := range []string{"route.model=second", "route.effort=high"} {
		result := runCommand(t, append(create, "--metadata", fact))
		if result.code == 0 || !strings.Contains(result.stdout, "category: conflict") {
			t.Fatalf("replay with %s = (%d, %q), want conflict", fact, result.code, result.stdout)
		}
	}
	if got := fmt.Sprint(listedMetadata(t)["routed"]); got != "map[route.model:first]" {
		t.Fatalf("metadata after replays = %s", got)
	}
}

func TestTaskMetadataRefusals(t *testing.T) {
	// Assembled here so no token-shaped literal sits in the repository.
	token := "ghp_" + strings.Repeat("A1b2", 9)
	for name, fact := range map[string]string{
		"credential key":  "route.api_key=plain-words",
		"camel case key":  "authToken=plain-words",
		"token value":     "route.reason=used " + token,
		"token in key":    token + "=yes",
		"bearer header":   "route.reason=Bearer " + strings.Repeat("abc123", 4),
		"assignment":      "route.reason=password=" + "hunter22",
		"url with login":  "route.reason=https://user:" + "hunter22@example.com/x",
		"multiline":       "route.reason=one\ntwo",
		"control byte":    "route.reason=one\x1btwo",
		"invalid utf-8":   "route.reason=one\xfftwo",
		"oversized key":   strings.Repeat("k", 257) + "=v",
		"oversized value": "route.reason=" + strings.Repeat("v", 4097),
		"missing value":   "route.reason=",
		"missing equals":  "route.reason",
	} {
		t.Run(name, func(t *testing.T) {
			setupTaskCommandTest(t)
			stdoutOf(t, "task", "create", "--task-id", "existing", "--title", "Fix login")
			for _, args := range [][]string{
				{"task", "create", "--task-id", "refused", "--title", "Fix login", "--metadata", fact},
				{"task", "update", "existing", "--metadata", fact},
			} {
				result := runCommand(t, args)
				if result.code != 2 || !strings.Contains(result.stdout, "category: usage") {
					t.Fatalf("%s %s = (%d, %q), want usage refusal", args[0], args[1], result.code, result.stdout)
				}
				if strings.Contains(result.stdout, token) || strings.Contains(result.stdout, "hunter22") {
					t.Fatalf("refusal repeated the credential: %q", result.stdout)
				}
			}
			listed := listedMetadata(t)
			if _, created := listed["refused"]; created || listed["existing"] != nil {
				t.Fatalf("refused facts were stored: %v", listed)
			}
		})
	}
}

func TestTaskMetadataAcceptsRouteReasonsThatMentionLimits(t *testing.T) {
	setupTaskCommandTest(t)
	stdoutOf(t, "task", "create", "--task-id", "routed", "--title", "Fix login",
		"--metadata", "route.max_tokens=200000",
		"--metadata", "route.reason=task-scoped token budget spent; risk-based retry")
}

func TestTaskMetadataEntryBoundCoversLaterFacts(t *testing.T) {
	setupTaskCommandTest(t)
	create := []string{"task", "create", "--task-id", "full", "--title", "Fix login"}
	for index := range 64 {
		create = append(create, "--metadata", fmt.Sprintf("fact.%d=v", index))
	}
	stdoutOf(t, create...)
	stdoutOf(t, "task", "update", "full", "--metadata", "fact.0=changed")
	result := runCommand(t, []string{"task", "update", "full", "--metadata", "fact.64=v"})
	if result.code != 2 || !strings.Contains(result.stdout, "too many entries") {
		t.Fatalf("65th fact = (%d, %q)", result.code, result.stdout)
	}
	if got := len(listedMetadata(t)["full"]); got != 64 {
		t.Fatalf("entries = %d, want 64", got)
	}
}

func TestTaskUpdateRefusesMissingAndImmutableTasks(t *testing.T) {
	setupTaskCommandTest(t)
	missing := runCommand(t, []string{"task", "update", "missing", "--metadata", "route.rule=x"})
	if missing.code == 0 || !strings.Contains(missing.stdout, "category: not_found") {
		t.Fatalf("missing task = (%d, %q)", missing.code, missing.stdout)
	}
	if listed := listedMetadata(t); len(listed) != 0 {
		t.Fatalf("update created a task: %v", listed)
	}

	stdoutOf(t, "task", "create", "--task-id", "archived", "--title", "Fix login", "--metadata", "route.rule=kind-table")
	stdoutOf(t, "task", "finish", "archived", "succeeded", "done")
	stdoutOf(t, "task", "archive", "archived")
	stdoutOf(t, "task", "external", "create", "external", "--title", "Caller owned", "--caller-id", "dispatcher", "--operation-id", "create-1")
	stdoutOf(t, "task", "external", "finish", "external", "--caller-id", "dispatcher", "--operation-id", "finish-1", "--expected-revision", "1", "--contract", "tests", "--result", "passed")
	for _, id := range []string{"archived", "external"} {
		result := runCommand(t, []string{"task", "update", id, "--metadata", "route.rule=later"})
		if result.code == 0 || !strings.Contains(result.stdout, "category: conflict") {
			t.Fatalf("update %s task = (%d, %q), want conflict", id, result.code, result.stdout)
		}
	}
	if got := fmt.Sprint(listedMetadata(t)["archived"]); got != "map[route.rule:kind-table]" {
		t.Fatalf("archived metadata = %s", got)
	}
}
