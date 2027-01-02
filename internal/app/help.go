package app

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

// Usage lines shared by --help and the usage errors.
const (
	updateSynopsis                       = "Usage: akagent update [--source <path>]"
	messageSynopsis                      = "Usage: akagent message <send|listen|read|ack>"
	taskExecutionSynopsis                = "Usage: akagent task execution <create|observe|finish|handoff|list|inspect|session|evidence|publish|archive|reconcile>"
	taskExecutionObserveSynopsis         = "Usage: akagent task execution observe <task-id> <execution-id> --caller-id <id> --operation-id <id> --expected-revision <revision> --source <source> --observed-at <RFC3339> --host-id <id> --boot-id <id> [--process-state <state>] [--result <result>] [--detail <text>]"
	taskExecutionFinishSynopsis          = "Usage: akagent task execution finish <task-id> <execution-id> --caller-id <id> --operation-id <id> --expected-revision <revision> --contract <name> --result <result>"
	taskExecutionCreateSynopsis          = "Usage: akagent task execution create <task-id> --target <target> [--execution-id <id>] [--label <label>] [--command <command>] [--require <credential>] [--resource <resource-id>] [--worktree <path>]"
	taskExecutionListSynopsis            = "Usage: akagent task execution list <task-id>"
	taskExecutionInspectSynopsis         = "Usage: akagent task execution inspect <task-id> [<execution-id>]"
	taskExecutionSessionSynopsis         = "Usage: akagent task execution session <add|end|resume>"
	taskExecutionSessionAddSynopsis      = "Usage: akagent task execution session add <task-id> <execution-id> --tool <tool> --session-id <id> [--reference-path <path>]"
	taskExecutionSessionEndSynopsis      = "Usage: akagent task execution session end --tool <tool> --session-id <id> [--reason <reason>] [--task-id <id> --execution-id <id>]"
	taskExecutionSessionResumeSynopsis   = "Usage: akagent task execution session resume --tool <tool> --session-id <id> [--previous-session-id <id>] [--task-id <id> --execution-id <id>]"
	taskExecutionEvidenceSynopsis        = "Usage: akagent task execution evidence <list|inspect> <task-id> <execution-id> [<capture-id>]"
	taskExecutionEvidenceListSynopsis    = "Usage: akagent task execution evidence list <task-id> <execution-id>"
	taskExecutionEvidenceInspectSynopsis = "Usage: akagent task execution evidence inspect <task-id> <execution-id> <capture-id>"
	taskExecutionPublishSynopsis         = "Usage: akagent task execution publish <task-id> <execution-id> --condition <condition> [--reason <reason>] [--activity <activity>]"
	taskExecutionArchiveSynopsis         = "Usage: akagent task execution archive <task-id> <execution-id>"
	taskExecutionReconcileSynopsis       = "Usage: akagent task execution reconcile <task-id>"
	taskExecutionHandoffSynopsis         = "Usage: akagent task execution handoff <task-id> <predecessor-id> --successor-execution <id> --operation-id <id> --expected-revision <revision> --takeover-verified --predecessor-closed"
	repositoryRegisterSynopsis           = "Usage: akagent repository register <name> <path> [--policy <worktree|direct>] [--worktree-root <absolute-path>]"
	repositoryInspectSynopsis            = "Usage: akagent repository inspect <name>"
	repositoryUpdateSynopsis             = "Usage: akagent repository update <name> [--path <path>] [--policy <worktree|direct>] [--worktree-root <absolute-path>]"
	repositoryUnregisterSynopsis         = "Usage: akagent repository unregister <name>"
	repositorySynopsis                   = "Usage: akagent repository <register|list|inspect|update|unregister>"
	taskCreateSynopsis                   = "Usage: akagent task create --title <title> [--task-id <id>] [--repository <name>] [--branch <branch>] [--base <revision>] [--worktree <path>] [--parent <id>] [--needs <id>]... [--found-from <id>] [--require <credential>] [--optional <credential>] [--metadata <key=value>]..."
	taskUpdateSynopsis                   = "Usage: akagent task update <task-id> --metadata <key=value> [--metadata <key=value>]..."
	taskDispositionSynopsis              = "Usage: akagent task disposition <task-id> <in-flight|deferred|terminal> --reason <reason> [--expected-revision <revision>]"
	taskEventsSynopsis                   = "Usage: akagent task events <task-id>"
	taskInspectSynopsis                  = "Usage: akagent task inspect <task-id|keyword> [--format <toon|human|json>]"
	taskPublishSynopsis                  = "Usage: akagent task publish <task-id> --condition <condition> [--reason <reason>] [--activity <activity>]"
	taskFinishSynopsis                   = "Usage: akagent task finish <task-id> <succeeded|failed> <result>"
	taskArchiveSynopsis                  = "Usage: akagent task archive <task-id>"
	taskListSynopsis                     = "Usage: akagent task list [keyword] [--all] [--view <in-flight|attention|maintenance|deferred|history>] [--repository <name>] [--worktree <path>] [--format <toon|human|json>]"
	operatorNotifySynopsis               = "Usage: akagent operator notify <ask-id>"
	taskCheckpointSynopsis               = "Usage: akagent task checkpoint <write|inspect> <task-id> ..."
	taskCheckpointWriteSynopsis          = "Usage: akagent task checkpoint write <task-id> --idempotency-key <key> --expected-revision <revision> --task-kind <kind> --completion-contract <contract> --next-action <action> [--context <purpose=reference>] [--resource-reference <id>] [--session-reference <execution-id=tool:session-id>] [--previous-attempt-reference <reference>] [--verification-scope <scope>] [--verification-revision <revision>] [--verification-result <result>] [--verification-time <RFC3339>] [--uncertain-operation <key=operation>]"
	taskExternalCreateSynopsis           = "Usage: akagent task external create <task-id> --title <title> --caller-id <id> --operation-id <id>"
	taskExternalFinishSynopsis           = "Usage: akagent task external finish <task-id> --caller-id <id> --operation-id <id> --expected-revision <revision> --contract <name> --result <result>"
	taskExternalArchiveSynopsis          = "Usage: akagent task external archive <task-id> --caller-id <id> --operation-id <id> --expected-revision <revision>"
	taskExternalResourceCreateSynopsis   = "Usage: akagent task external resource create <task-id> --resource-id <id> --repository <name> --branch <branch> --base <revision> --head <revision> --worktree <absolute-path> --caller-id <id> --operation-id <id>"
	taskExternalResourceArchiveSynopsis  = "Usage: akagent task external resource archive <task-id> <resource-id> --caller-id <id> --operation-id <id> --expected-revision <revision>"
	taskExternalExecutionCreateSynopsis  = "Usage: akagent task external execution create <task-id> --execution-id <id> --resource <resource-id> --caller-id <id> --operation-id <id> [--predecessor <execution-id>] [--tool <tool> --session-id <id> [--reference-path <absolute-path>] ]"
	taskExternalExecutionArchiveSynopsis = "Usage: akagent task external execution archive <task-id> <execution-id> --caller-id <id> --operation-id <id> --expected-revision <revision>"
	taskExternalSynopsis                 = "Usage: akagent task external <create|finish|resource|execution|archive> ..."
	taskResourceSynopsis                 = "Usage: akagent task resource <create|list|inspect|update|archive>"
	taskResourceCreateSynopsis           = "Usage: akagent task resource create <task-id> --repository <name> [--resource-id <id>] [--branch <branch>] [--base <revision>] [--worktree <path>] [--metadata <key=value>] [--external-url <https-url>]"
	taskResourceListSynopsis             = "Usage: akagent task resource list <task-id>"
	taskResourceInspectSynopsis          = "Usage: akagent task resource inspect <task-id> [<resource-id>]"
	taskResourceUpdateSynopsis           = "Usage: akagent task resource update <task-id> <resource-id> [--metadata <key=value>] [--external-url <https-url>]"
	taskResourceArchiveSynopsis          = "Usage: akagent task resource archive <task-id> <resource-id>"
)

// commandUsage is the help for one command path. A group also lists its
// subcommands, taken from the paths below it.
type commandUsage struct {
	path     string
	usage    string
	rule     string // shown under the usage line of --help only, not in usage errors
	examples []string
	view     any
	hidden   bool // run by akagent itself, so left out of its group's list
}

var commandTable = []commandUsage{
	{path: "id", usage: "Usage: akagent id generate"},
	{path: "id generate", usage: "Usage: akagent id generate"},
	{path: "update", usage: updateSynopsis},
	{path: "worker", usage: "Usage: akagent worker inspect"},
	{path: "worker inspect", usage: "Usage: akagent worker inspect"},

	{path: "message", usage: "akagent message <send|listen|read|ack>"},
	{path: "message send", usage: messageSendUsage, examples: []string{"akagent message send --to task:reviewer --from task:author --id stable-id --text \"Please review\"", "akagent message send --to inbox:ops --from agent:one --id stable-id --reply-to message-id --text \"Following up\""}},
	{path: "message listen", usage: messageListenUsage, examples: []string{"akagent message listen --inbox task:reviewer", "akagent message listen --inbox inbox:ops --limit 50 --wait 30s --format json"}},
	{path: "message read", usage: messageReadUsage, examples: []string{"akagent message read <message-id> --inbox task:reviewer", "akagent message read <message-id> --inbox inbox:ops --format json"}},
	{path: "message ack", usage: messageAckUsage, examples: []string{"akagent message ack <message-id> --inbox task:reviewer --by task:agent", "akagent message ack <message-id> --inbox inbox:ops --by worker:one --format json"}},

	{path: "operator", usage: operatorUsage, examples: []string{
		"Bare `operator` on a terminal opens the interactive view; --once, --format, or a pipe prints the list (see docs/operator.md)",
		"Kill switch: set AKAGENT_OPERATOR=off or create <state-root>/operator.disabled; `operator status` explains the state",
	}},
	{path: "operator ask", usage: operatorAskUsage, rule: operatorAskRule, examples: []string{"akagent operator ask --from agent:one --type confirm --title \"Merge PR 123?\" --blocking --recommended n --dedupe pr123-merge", "akagent operator ask --from agent:one --type confirm --kind approval --title \"Merge PR 123?\" --blocking --recommended n --expires 2026-11-29T18:00:00-05:00 --dedupe pr123-approval"}},
	{path: "operator withdraw", usage: operatorWithdrawUsage, examples: []string{"akagent operator withdraw ask-agent-one-pr123-merge --from agent:one --reason \"the blocker is gone\""}},
	{path: "operator listeners", usage: operatorListenersUsage, examples: []string{"akagent operator listeners --format json"}},
	{path: "operator list", usage: operatorListUsage, examples: []string{"akagent operator list --format json"}},
	{path: "operator answer", usage: operatorAnswerUsage, examples: []string{"akagent operator answer ask-agent-one-pr123-merge --choice y --note \"go\"", `akagent operator answer ask-agent-one-pr123-merge --comment '{"quote":"rollout on Friday","text":"wait until Monday"}'`}},
	{path: "operator dismiss", usage: operatorDismissUsage, examples: []string{"akagent operator dismiss ask-agent-one-pr123-merge --note \"no longer needed\""}},
	{path: "operator web", usage: operatorWebUsage, examples: []string{"akagent operator web", "akagent operator web --no-open --idle 2h", "akagent operator web --card ask-agent-one-pr123-merge"}},
	{path: "operator send", usage: operatorSendUsage, examples: []string{"akagent operator send --to <address from `akagent operator listeners`> --text \"hello\"", "akagent operator send --to task:my-task --text \"please pause and report status\"", "akagent operator send --to task:my-task --thread t-1 --text \"continue the thread\""}},
	{path: "operator mailboxes", usage: operatorMailboxUsage, examples: []string{"akagent operator mailboxes --format json", "akagent operator mailboxes --refresh"}},
	{path: "operator outbox", usage: operatorOutboxUsage, examples: []string{"akagent operator outbox", "akagent operator outbox cancel op-01ABC", "akagent operator outbox flush"}},
	{path: "operator replies", usage: operatorRepliesUsage, examples: []string{"akagent operator replies --ids op-01ABC --format json"}},
	{path: "operator ack-fyi", usage: operatorAckUsage, examples: []string{"akagent operator ack-fyi --sender agent:one"}},
	{path: "operator threads", usage: operatorThreadsUsage, examples: []string{"akagent operator threads --format json"}},
	{path: "operator thread", usage: operatorThreadUsage, examples: []string{"akagent operator thread \"Build pipeline\" --limit 20"}},
	{path: "operator status", usage: operatorStatusUsage, examples: []string{"akagent operator status", "akagent operator status --since 7d"}},
	{path: "operator notify", usage: operatorNotifySynopsis, hidden: true},

	{path: "repository", usage: repositorySynopsis},
	{path: "repository register", usage: repositoryRegisterSynopsis},
	{path: "repository list", usage: "Usage: akagent repository list"},
	{path: "repository inspect", usage: repositoryInspectSynopsis},
	{path: "repository update", usage: repositoryUpdateSynopsis},
	{path: "repository unregister", usage: repositoryUnregisterSynopsis},

	{path: "task", usage: "Usage: akagent " + taskCommandUsage()},
	{path: "task begin", usage: beginUsage, examples: []string{"akagent task begin <task-id> --title \"Fix parser\" --execution-id <task-id>-01 --command \"implement\""}},
	{path: "task deliver", view: deliverHelp},
	{path: "task create", usage: taskCreateSynopsis},
	{path: "task update", usage: taskUpdateSynopsis},
	{path: "task disposition", usage: taskDispositionSynopsis, examples: []string{"akagent task disposition <task-id> deferred --reason \"waiting on review\""}},
	{path: "task list", usage: taskListSynopsis, examples: []string{"akagent task list", "akagent task list <keyword> --view attention --format human"}},
	{path: "task inspect", usage: taskInspectSynopsis, examples: []string{"akagent task inspect <task-id>", "akagent task inspect <keyword> --format human"}},
	{path: "task events", usage: taskEventsSynopsis},
	{path: "task check", usage: taskCheckUsage},
	{path: "task stalled", usage: taskStalledUsage},
	{path: "task publish", usage: taskPublishSynopsis},
	{path: "task finish", usage: taskFinishSynopsis, examples: []string{"akagent task finish <task-id> succeeded \"tests pass, merged\""}},
	{path: "task archive", usage: taskArchiveSynopsis},
	{path: "task reconcile", usage: "Usage: akagent task reconcile [<task-id>]"},

	{path: "task checkpoint", usage: taskCheckpointSynopsis},
	{path: "task checkpoint write", usage: taskCheckpointWriteSynopsis},
	{path: "task checkpoint inspect", usage: checkpointInspectUsage, examples: []string{"akagent task checkpoint inspect <task-id>", "akagent task checkpoint inspect <task-id> --format json"}},
	{path: "task cleanup", usage: taskCleanupUsage},
	{path: "task cleanup add", usage: "Usage: akagent task cleanup add <task-id> (--pid <pid> | -- <command> [argument]...)"},
	{path: "task cleanup list", usage: "Usage: akagent task cleanup list <task-id>"},
	{path: "task cleanup run", usage: "Usage: akagent task cleanup run <task-id>"},
	{path: "task repair", usage: repairUsage},
	{path: "task repair terminal-executions", usage: "Usage: akagent task repair terminal-executions [--task-id <id>] [--execution-id <id>] [--apply --expected-revision <revision> --contract <name> --verified-ended]"},
	{path: "task repair superseded-execution", usage: "Usage: akagent task repair superseded-execution --task-id <id> --execution-id <id> --successor-id <id> [--apply --expected-revision <revision> --contract <name> --verified-ended]"},

	{path: "task resource", usage: taskResourceSynopsis},
	{path: "task resource create", usage: taskResourceCreateSynopsis},
	{path: "task resource list", usage: taskResourceListSynopsis},
	{path: "task resource inspect", usage: taskResourceInspectSynopsis},
	{path: "task resource update", usage: taskResourceUpdateSynopsis},
	{path: "task resource archive", usage: taskResourceArchiveSynopsis},

	{path: "task execution", usage: taskExecutionSynopsis},
	{path: "task execution create", usage: taskExecutionCreateSynopsis},
	{path: "task execution observe", usage: taskExecutionObserveSynopsis},
	{path: "task execution finish", usage: taskExecutionFinishSynopsis},
	{path: "task execution handoff", usage: taskExecutionHandoffSynopsis},
	{path: "task execution list", usage: taskExecutionListSynopsis},
	{path: "task execution inspect", usage: taskExecutionInspectSynopsis},
	{path: "task execution publish", usage: taskExecutionPublishSynopsis},
	{path: "task execution archive", usage: taskExecutionArchiveSynopsis},
	{path: "task execution reconcile", usage: taskExecutionReconcileSynopsis},
	{path: "task execution session", usage: taskExecutionSessionSynopsis},
	{path: "task execution session add", usage: taskExecutionSessionAddSynopsis},
	{path: "task execution session end", usage: taskExecutionSessionEndSynopsis},
	{path: "task execution session resume", usage: taskExecutionSessionResumeSynopsis},
	{path: "task execution evidence", usage: taskExecutionEvidenceSynopsis},
	{path: "task execution evidence list", usage: taskExecutionEvidenceListSynopsis},
	{path: "task execution evidence inspect", usage: taskExecutionEvidenceInspectSynopsis},

	{path: "task external", usage: taskExternalSynopsis},
	{path: "task external create", usage: taskExternalCreateSynopsis},
	{path: "task external finish", usage: taskExternalFinishSynopsis},
	{path: "task external archive", usage: taskExternalArchiveSynopsis},
	{path: "task external resource", usage: "Usage: akagent task external resource <create|archive> ..."},
	{path: "task external resource create", usage: taskExternalResourceCreateSynopsis},
	{path: "task external resource archive", usage: taskExternalResourceArchiveSynopsis},
	{path: "task external execution", usage: "Usage: akagent task external execution <create|archive> ..."},
	{path: "task external execution create", usage: taskExternalExecutionCreateSynopsis},
	{path: "task external execution archive", usage: taskExternalExecutionArchiveSynopsis},
}

var commandHelp = func() map[string]commandUsage {
	byPath := make(map[string]commandUsage, len(commandTable))
	for _, command := range commandTable {
		byPath[command.path] = command
	}
	return byPath
}()

var commandAliases = map[string]string{
	"task resource add":       "task resource create",
	"task execution complete": "task execution finish",
}

func rootHelp() helpView {
	return helpView{Usage: "akagent <command>", Commands: []string{
		"id generate",
		"repository register <name> <path> [--policy <worktree|direct>] [--worktree-root <absolute-path>]",
		"repository update <name> [--path <path>] [--policy <worktree|direct>] [--worktree-root <absolute-path>]",
		"repository <list|inspect|unregister>",
		taskCommandUsage(),
		"task check <task-id|keyword|--all> [--offline] [--format <toon|json>]",
		"task stalled [--idle <duration>] [--format <toon|json>]",
		"task checkpoint <write|inspect> <task-id> ...",
		"task disposition <task-id> <in-flight|deferred|terminal> --reason <reason> [--expected-revision <revision>]",
		"task list [keyword] [--view <in-flight|attention|maintenance|deferred|history>] [--all] [--format <toon|human|json>]",
		"task update <task-id> --metadata <key=value>...",
		"task cleanup add <task-id> (--pid <pid> | -- <command> [argument]...)",
		"task cleanup list <task-id>",
		"task cleanup run <task-id>",
		"task events <task-id>",
		"message send --to <recipient> --from <sender> --text <message> --id <message-id> [--reply-to <message-id>] [--artifact <reference>] [--from-machine <name>] [--format <toon|json>]",
		"message listen --inbox <recipient> [--limit <1..100>] [--wait <0..5m>] [--format <toon|json>]",
		"message read <message-id> --inbox <recipient> [--format <toon|json>]",
		"message ack <message-id> --inbox <recipient> --by <stable-address> [--format <toon|json>]",
		"operator <ask|list|answer|ack-fyi|status> ... (see `akagent operator --help`; AKAGENT_OPERATOR=off disables it)",
		"task external create <task-id> --title <title> --caller-id <id> --operation-id <id>",
		"task external finish <task-id> --caller-id <id> --operation-id <id> --expected-revision <revision> --contract <name> --result <result>",
		"task external resource create <task-id> --resource-id <id> --repository <name> --branch <branch> --base <revision> --head <revision> --worktree <absolute-path> --caller-id <id> --operation-id <id>",
		"task external resource archive <task-id> <resource-id> --caller-id <id> --operation-id <id> --expected-revision <revision>",
		"task external execution create <task-id> --execution-id <id> --resource <resource-id> --caller-id <id> --operation-id <id>",
		"task external execution archive <task-id> <execution-id> --caller-id <id> --operation-id <id> --expected-revision <revision>",
		"task external archive <task-id> --caller-id <id> --operation-id <id> --expected-revision <revision>",
		"task execution observe <task-id> <execution-id> --caller-id <id> --operation-id <id> --expected-revision <revision> --source <source> --observed-at <RFC3339> --host-id <id> --boot-id <id> [--process-state <state>] [--result <result>] [--detail <text>]",
		"task execution finish <task-id> <execution-id> --caller-id <id> --operation-id <id> --expected-revision <revision> --contract <name> --result <result>",
		"task execution handoff <task-id> <predecessor-id> --successor-execution <id> --operation-id <id> --expected-revision <revision> --takeover-verified --predecessor-closed",
		"task execution session add <task-id> <execution-id> --tool <tool> --session-id <id> [--reference-path <path>]",
		"task execution session <end|resume> --tool <tool> --session-id <id>",
		"task execution evidence <list|inspect> <task-id> <execution-id> [<capture-id>]",
		"update [--source <path>]",
		"worker inspect",
	}}
}

// helpCommand answers --help and -h for every command before any of them runs,
// so asking for help reads and writes no state. Arguments after -- belong to
// the caller's command line and are not examined.
func helpCommand(args []string, stdout io.Writer) (int, bool) {
	if end := slices.Index(args, "--"); end >= 0 {
		args = args[:end]
	}
	var words []string
	for i := 0; i < len(args); i++ {
		switch {
		case textFlags[args[i]] && i+1 < len(args):
			words = append(words, args[i], args[i+1])
			i++
		case !isHelpFlag(args[i]):
			words = append(words, args[i])
		}
	}
	if len(words) == len(args) {
		return 0, false
	}
	path, known := resolveCommand(words)
	if !known {
		// A removed command explains itself, and does so before opening state.
		if isRemoved(words) {
			return 0, false
		}
		return writeError(stdout, "usage", fmt.Sprintf("Unknown command: %s", formatArgs(words)), false, "Run `"+helpInvocation(path)+"`"), true
	}
	if path == "" {
		return write(stdout, rootHelp()), true
	}
	command := commandHelp[path]
	if command.view != nil {
		return write(stdout, command.view), true
	}
	var listed []string
	for _, child := range commandTable {
		if rest, ok := strings.CutPrefix(child.path, path+" "); ok && !strings.Contains(rest, " ") && !child.hidden {
			listed = append(listed, child.path+" --help")
		}
	}
	return write(stdout, helpView{Usage: command.usage, Rule: command.rule, Commands: append(listed, command.examples...)}), true
}

// removedCommands are refused by dispatch with their own guidance.
var removedCommands = []string{
	"credential", "integration", "task record", "task credential", "task deploy", "task launch", "task start",
	"task attach", "task stop", "task clean", "task show", "task resource clean", "task execution launch",
	"task execution attach", "task execution stop", "worker launch", "worker launch-pi", "worker deploy",
}

func isRemoved(words []string) bool {
	line := strings.Join(words, " ") + " "
	return slices.ContainsFunc(removedCommands, func(removed string) bool { return strings.HasPrefix(line, removed+" ") })
}

// textFlags take free text, so the word after one is its value even when it
// reads as -h or --help. A client takes the help it would get for a sent reply.
var textFlags = map[string]bool{"--comment": true, "--detail": true, "--note": true, "--reason": true, "--text": true, "--title": true}

func isHelpFlag(arg string) bool { return arg == "--help" || arg == "-h" }

// resolveCommand returns the longest command path the words name. It reports
// false when a group is followed by a word that is not one of its subcommands.
func resolveCommand(words []string) (string, bool) {
	path := ""
	for _, word := range words {
		next := strings.TrimSpace(path + " " + word)
		if alias, ok := commandAliases[next]; ok {
			next = alias
		}
		if _, ok := commandHelp[next]; ok {
			path = next
			continue
		}
		return path, strings.HasPrefix(word, "-") || !isGroup(path)
	}
	return path, true
}

func isGroup(path string) bool {
	return path == "" || slices.ContainsFunc(commandTable, func(c commandUsage) bool { return strings.HasPrefix(c.path, path+" ") })
}

func helpInvocation(path string) string {
	return strings.Join(strings.Fields("akagent "+path+" --help"), " ")
}

func unknownCommand(stdout io.Writer, args []string) int {
	recovery := "Run `akagent --help`"
	switch {
	case len(args) > 0 && args[0] == "help":
		path, _ := resolveCommand(args[1:])
		recovery = "Run `" + helpInvocation(path) + "`"
	case len(args) == 1 && args[0] == "--version":
		recovery = "Run `akagent worker inspect`; build_revision names the installed build"
	}
	return writeError(stdout, "usage", fmt.Sprintf("Unknown command: %s", formatArgs(args)), false, recovery)
}
