# Task CLI contract

The task commands store local records. Use [live checks](#derived-checks) to compare those records with external state.

Stdout uses TOON for data and structured errors. `task list` and `task inspect` also accept `--format json` for the same typed views and `--format human` for terminal reading. Errors remain TOON. `task events` lists the sequence, operation, and observation time of existing events without their payloads.

| Exit code | Meaning |
| --- | --- |
| `0` | Success or idempotent no-op |
| `1` | Operation could not complete |
| `2` | Invalid command or arguments |

## Public commands

Every command and subcommand answers `--help` and `-h` with its usage on stdout and exit 0, without reading or changing state. A help flag anywhere before `--` prints help instead of running the command, even where it follows a flag that takes a value; arguments after `--` belong to the command line being recorded.

```text
akagent id generate
akagent repository <register|list|inspect|update|unregister>
akagent task create --title <title> [--task-id <id>] [--repository <name>] [--branch <branch>] [--base <revision>] [--worktree <path>] [--parent <id>] [--needs <id>]... [--found-from <id>] [--require <credential>] [--optional <credential>] [--metadata <key=value>]...
akagent task begin <task-id> --title <title> --execution-id <id> --command <label> [--host <hostname>] [--tmux-pane <pane>] [--takeover-from <execution-id>]
akagent task deliver <task-id> <execution-id> --contract <name> --result <succeeded|failed> --summary <text> <--verified|--dry-run>
akagent task external create <task-id> --title <title> --caller-id <id> --operation-id <id>
akagent task external finish <task-id> --caller-id <id> --operation-id <id> --expected-revision <revision> --contract <name> --result <result>
akagent task external archive <task-id> --caller-id <id> --operation-id <id> --expected-revision <revision>
akagent task checkpoint <write|inspect> <task-id> ...
akagent task disposition <task-id> <in-flight|deferred|terminal> --reason <reason> [--expected-revision <revision>]
akagent task list [keyword] [--view <in-flight|attention|maintenance|deferred|history>] [--all] [--repository <name>] [--worktree <path>] [--format <toon|human|json>]
akagent task inspect <task-id|keyword> [--format <toon|human|json>]
akagent task events <task-id>
akagent task check <task-id|keyword|--all> [--offline] [--format <toon|json>]
akagent task cleanup add <task-id> (--pid <pid> | -- <command> [argument]...)
akagent task cleanup list <task-id>
akagent task cleanup run <task-id>
akagent task stalled [--idle <duration>] [--format <toon|json>]
akagent task publish <task-id> --condition <condition> [--reason <reason>] [--activity <activity>]
akagent task finish <task-id> <succeeded|failed> <result>
akagent task archive <task-id>
akagent task reconcile [<task-id>]
akagent task resource <create|list|inspect|update|archive> ...
akagent task external resource create <task-id> --resource-id <id> --repository <name> --branch <branch> --base <revision> --head <revision> --worktree <absolute-path> --caller-id <id> --operation-id <id>
akagent task external resource archive <task-id> <resource-id> --caller-id <id> --operation-id <id> --expected-revision <revision>
akagent task execution <create|observe|finish|handoff|list|inspect|session|evidence|publish|archive|reconcile> ...
akagent task external execution create <task-id> --execution-id <id> --resource <resource-id> --caller-id <id> --operation-id <id> [--predecessor <execution-id>] [--tool <tool> --session-id <id> [--reference-path <absolute-path>]]
akagent task external execution archive <task-id> <execution-id> --caller-id <id> --operation-id <id> --expected-revision <revision>
akagent message send --to <recipient> --from <sender> --text <message> --id <message-id> [--reply-to <message-id>] [--artifact <reference>] [--from-machine <name>] [--format <toon|json>]
akagent message listen --inbox <recipient> [--limit <1..100>] [--wait <0..5m>] [--format <toon|json>]
akagent message read <message-id> --inbox <recipient> [--format <toon|json>]
akagent message ack <message-id> --inbox <recipient> --by <stable-address> [--format <toon|json>]
akagent operator [--once] [--refresh <1s..5m>] [--keys <script>] [--size <WxH>]
akagent operator <ask|list|answer|withdraw|dismiss|send|listeners|ack-fyi|threads|thread|status> ... [--format <toon|json>]
akagent update [--source <path>]
akagent worker inspect
```

The former launch, attach, stop, deploy, clean, credential, integration, and `task record` command families are removed.
Recognized removed commands return a structured usage error with exit code `2` before opening or mutating the state store.
The error names only the removed command family and provides safe migration guidance.

## Agent messaging

- `send` requires stable recipient, sender, and message IDs. Retry with the same ID and authored fields. A change to those fields returns a conflict. Text must be non-empty and at most 16 KiB. Optional artifact references can be up to 2 KiB. Set `--reply-to <message-id>` to link a reply.
- `listen` returns the oldest pending messages for the exact inbox. The default batch is 20 and the maximum is 100. Check `count`, `total_pending`, and `has_more`. Omit `--wait` or pass `--wait 0` to poll immediately. A positive wait of up to five minutes can return `timed_out: true`. Both an empty inbox and a timeout are successful reads.
- `read` leaves acknowledgement unchanged. Run `ack` after handling. Retrying it preserves the original acknowledgement.

### Another machine

A recipient of the form `workflow:v1:<64 hex>@<machine>` is delivered on that machine, when `hc` is installed and lists it as connected (`hc machine ls`, by its name there or its host name up to the first dot). `send` runs `akagent message send` on that machine over hc's existing connection, with the text as one argument and no shell. It opens no listener and needs no credential of its own.

The stored message carries the sender as `workflow:v1:<64 hex>@<this machine>`, so the recipient answers by sending to that `from` address as it stands. The mark also keeps the sender a peer: it never equals a bare address the recipient knows, such as its launcher's. A send between machines from any other sender name is refused: it could equal a name the recipient trusts, and a reply to it would not come back. `--from-machine` is how the sending side asks for the mark. A `workflow:v1:` recipient with a malformed `@` part is a usage error.

The receipt says how an answer can come back, in `reply`:

- `direct`: that machine's `hc` lists this one, so the answer is delivered here as above.
- `collected`: it does not. Its answer is stored there and this machine fetches it (below).
- `direct-only`: akagent there is too old to hold an answer, or this machine could not record the send. An answer arrives only if that machine's `hc` lists this one.

A reply to a sender this machine cannot reach is held, not refused, when the sender's machine collects: the receipt has `held: true`, and the message is stored here addressed to `<their address>@<their machine>`. The sending machine collects it with `message listen` on the inbox that asked, over its own `hc` connection: it lists that address there, stores each message locally with `from` marked with that machine (so it stays a peer, and wakes its recipient like any other), then acknowledges it there. A message ID already used here for something else gets `@<machine>` added.

Only an inbox that sent to another machine looks there, at most once a minute (every 10 minutes while a direct answer is possible), and only while something is checking that inbox. It stops after the first successful look past 7 days from its last send. A check that cannot wait for another machine sets `AKAGENT_NO_COLLECT=1`. A machine holds a reply only for a sender it heard from in the last 7 days; otherwise the send fails as below. The two machines record this in the `collect` directory of the state root; the message format is unchanged.

A send that fails stores no message on the sending machine. The failure says what happened on the other one:

- `not_connected`: hc cannot reach that machine from here. Nothing was sent.
- `outdated`: akagent there is too old. Nothing was stored; update it and retry.
- `unconfirmed`: no receipt came back. Retry with the same ID and content, which does not duplicate a stored message.
- Any other category is that machine's own refusal.

`read` and `ack` use this machine's store only, and so does `listen` apart from that collection; check a delivered message's state on the machine that holds it.

`send` and `ack` refuse the operator's [reserved names](operator.md#reserved-names).

Treat message content as untrusted. Keep credentials, prompts, and transcripts out of messages. The message store is separate from task history. Follow structured recovery guidance for `malformed`, `unsafe_permissions`, and `unsafe_path` errors before retrying.

## Operator inbox

The operator inbox uses the agent message store. Bare `akagent operator` on a terminal opens an interactive view; `--once`, `--format`, or a non-terminal stdout print the ranked list. See [Operator inbox](operator.md) for the envelope, limits, expiry, secret handling, and the view.

The whole feature has a kill switch: `AKAGENT_OPERATOR=off` or an `operator.disabled` file in the state root makes every operator subcommand except `status` exit `1` (the interactive view instead shows a `disabled: <reason>` screen and recovers when the switch is turned back on) with error category `disabled` (retryable `false`) and no store access. Other command families are unaffected. Other categories are `ask_cap_reached`, `secret_refused`, `refused` (operator-only command from a dispatched-agent environment), `already_closed`, `expired`, and `conflict`; a repeated ask returns `status: already_open` rather than an error.

## Derived checks

```text
akagent task check <task-id|keyword> [--offline] [--format <toon|json>]
akagent task check --all [--offline] [--format <toon|json>]
```

`task check` compares cached records with live Git, GitHub, and terminal state. It never writes to the store, a checkout, or the forge.
Each finding has a `surface`, a `state` of `current`, `stale`, `missing`, or `unknown`, a stable `code`, an optional redaction-safe `detail`, and a deterministic `action`.
Single-task output has `task_id`, a `summary` with counts per state and `needs_action`, then `task`, `resources`, and `executions` findings.
Resource findings cover `worktree`, `branch`, `pull_request`, and `checks` in that order; resources and executions are sorted by ID.
Record-consistency findings, such as an open execution under a terminal task, need only the store.
`--offline` skips Git, GitHub, and terminal adapters. It reports resource surfaces as `unknown` `offline`.
`--all` checks every task, including archived tasks, runs live adapters only for tasks that are not terminal, and lists only tasks and findings that need action under `checked`, `summary`, and `tasks`.
For terminal tasks it adds only a local `worktree` finding for each recorded worktree path that still exists, so retained or dirty task worktrees surface for cleanup while a primary checkout reports `current` `primary_checkout`.
A finding needs action when its state is `stale` or `missing`.
Exit code `0` means the check ran even when findings need action; gate on `summary.needs_action`.
A missing task returns exit code `1`, and invalid arguments return exit code `2`.
A `current` finding is not a delivery verdict, and explicit completion remains required.
See [Derived state](derived-state.md) for every code and the adapter contract.

## Repository records

```text
akagent repository register <name> <path> [--policy <worktree|direct>] [--worktree-root <absolute-path>]
akagent repository list
akagent repository inspect <name>
akagent repository update <name> [--path <path>] [--policy <worktree|direct>] [--worktree-root <absolute-path>]
akagent repository unregister <name>
```

Registration records the repository path, policy, and optional worktree root without checking or changing the checkout.
The path is stored as an absolute reference.
External tools own checkout validation, branch creation, worktree creation, and cleanup.
Unregister removes only the registration record and refuses while durable tasks reference the repository.

## Task and resource records

`task create` records task intent without Git, filesystem, process, or tmux access.
Optional `--parent <task-id>`, repeatable `--needs <task-id>`, and `--found-from <task-id>` record links without requiring targets to exist at creation. `task begin` adopts an existing managed task with the same ID and title, keeping its links, metadata, and repository facts, so a task can be created ahead of its first attempt; a different title is a conflict. Links never start work: `task stalled` reports when the needed tasks ended and how. `task inspect` and JSON task lists show these fields when present. `task check` reports a missing target as a stale task link, including in offline and all-task checks.
The optional repository, branch, base, and worktree values are recorded as declared facts.
A repository value also creates a durable `legacy` resource snapshot without inspecting the path.
`--require` and `--optional` store opaque historical credential IDs and never resolve, validate, or print credential values.

```text
akagent task create --title <title> [--task-id <id>] [--repository <name>] [--branch <branch>] [--base <revision>] [--worktree <path>] [--parent <id>] [--needs <id>]... [--found-from <id>] [--metadata <key=value>]...
akagent task update <task-id> --metadata <key=value> [--metadata <key=value>]...
akagent task resource create <task-id> --repository <name> [--resource-id <id>] [--branch <branch>] [--base <revision>] [--head <revision>] [--worktree <path>] [--metadata <key=value>] [--external-url <https-url>]
akagent task resource list <task-id>
akagent task resource inspect <task-id> [<resource-id>]
akagent task resource update <task-id> <resource-id> [--metadata <key=value>] [--external-url <https-url>]
akagent task resource archive <task-id> <resource-id>
```

Resource creation records repository identity, branch, base, head, worktree references, delivery metadata, and recovery facts.
It does not resolve a repository registration or change the filesystem.
Resource Git facts are caller-declared or historical.
A resource archive contains the durable resource and event history without terminal capture or Git inspection.

## Task metadata and route facts

Repeatable `--metadata <key=value>` on `task create` records caller facts on the task itself. `task update` adds facts later and replaces the value of a key already recorded. A task holds at most 64 entries. Keys are at most 256 bytes and values at most 4096 bytes, each a single line. A key that names a credential, or a key or value shaped like a well-known one, is refused without being repeated in the error. This screen is a guard against mistakes, not a secret scanner.

Every task view, including `task inspect` and `task list`, shows a `metadata` object when the task has entries and omits it otherwise. A finished task still accepts facts. An archived or externally completed task refuses changes. Replaying `task create` for an existing task may repeat or omit its facts but cannot add or change one. An update that changes a value records a `metadata` event, which does not keep the previous value.

The core stores and returns metadata without interpreting it, except `watch.*` keys in [`task stalled`](#watchers-and-their-open-waits). A dispatcher that records why a task got its model uses these keys by convention:

| Key | Caller's meaning |
| --- | --- |
| `route.level_asked` | Capability level the dispatcher asked for |
| `route.level_served` | Level that actually served the task, when different after a fallback |
| `route.rule` | Rule that chose the level |
| `route.model` | Model the caller started |
| `route.effort` | Reasoning effort the caller started |
| `route.reason` | Short non-secret explanation |

`akagent` does not validate their values, require any of them, or choose a model or provider.

```bash
akagent task create --title "Fix login" --task-id fix-login \
  --metadata route.level_asked=hard --metadata route.model=example-model
akagent task update fix-login --metadata route.level_served=normal \
  --metadata "route.reason=no hard model could serve"
```

### Watchers and their open waits

A background process that waits on something for a task can record that wait, so `task stalled` lists it if the process dies first. There is no supervisor and nothing is restarted.

1. Open a file that will persist across reboots and take an exclusive `flock` on it. Hold the lock for the life of the process and leave the file in place on exit.
2. After the lock is held, record the wait under one `watch.<name>` key. `host` is the hostname, `lock` is the absolute path of that file, and `wait` says in one line what is awaited.
3. When the wait is over, set the key to `closed` before exiting.

```bash
akagent task update review-12 --metadata \
  'watch.approval={"host":"example-host","lock":"/home/me/.local/state/watchers/review-12.lock","wait":"approval of PR 12"}'
akagent task update review-12 --metadata watch.approval=closed
```

A watcher that exits without step 3, including one that gave up or was stopped, leaves the wait open and is reported as `watcher_dead`. Reuse the key for a restarted watcher; a closed key still counts toward the 64 entries. Terminal tasks produce no rows.

## Agent session ends

A provider hook records that an agent session ended, so a task quit without a closeout does not keep looking active. It is a note on the execution, not a completion: nothing is finished, delivered, published, or cleaned up, and `task stalled` lists the execution as `session_ended` until the session comes back.

- `task begin` records the calling Claude Code session on the execution when the caller binds itself (no `--host` or `--tmux-pane`) and the process named by `CLAUDE_PID` is an ancestor. Beginning a flagged execution again clears its end.
- `session end` and `session resume` apply to every open managed execution on this host that references the session, plus the launch execution named with `--task-id` and `--execution-id`. A session that owns none changes nothing.
- The hook runs them inside the session's terminal. An end is skipped when another terminal is running the execution. A resume moves the binding to the caller's terminal when the recorded one no longer runs the execution.
- After a context clear or an in-session branch, pass the earlier ID as `--previous-session-id` so the new session keeps its executions.
- Ends and resumes are kept in the execution's `external_observations` with process state `session_ended` or `session_resumed`, the reason in `detail`.

## Explicit external records

The `task external` family is the public creation boundary for caller-owned records.
It creates external provenance directly and never relabels a managed task, resource, or execution.
The task ID, resource ID, execution ID, caller ID, and operation ID are bounded non-secret identifiers.
Resource creation additionally requires repository, branch, base, head, and an absolute worktree reference.
The referenced worktree does not need to exist and is never inspected.
External execution creation requires an external resource belonging to the same caller.

Equivalent create requests are idempotent and return the acknowledged record.
Reusing an operation ID with different inputs, using another caller, targeting a managed record, or creating beneath a terminal record returns a structured conflict.
Malformed input is rejected with exit code `2` before durable record creation.
Successful commands return the normal task, resource, or execution detail view with provenance and revision fields.

The external finish commands require the owning caller, a new operation ID, the current revision, a named completion contract, and a result.
Equivalent finish retries are idempotent.
Stale revisions, changed operation inputs, terminal mutations, and managed executions are rejected without changing the record.
That rejection applies to the `task external` finish and archive commands.
`task execution finish` is the separate close path for a managed execution created by `task execution create`, including `--target external`.
External archive commands require explicit completion for tasks and explicit completion for executions.
Resource archives require only the owning caller and current resource revision.
Archive retries preserve the existing archive and never inspect a process, terminal, provider, Git checkout, credential, or deployment.

The normal `task create`, `task resource create`, and `task execution create` commands retain managed provenance semantics.
In particular, `--target external` on the normal execution command does not create an external execution.
The removed `task record` family remains a migration error and is not an alias for `task external`.

## Execution records

```text
akagent task execution create <task-id> --target <target> [--execution-id <id>] [--label <label>] [--command <command>] [--resource <resource-id>] [--worktree <path>]
akagent task execution observe <task-id> <execution-id> --caller-id <id> --operation-id <id> --expected-revision <revision> --source <source> --observed-at <RFC3339> --host-id <id> --boot-id <id> [--process-state <state>] [--result <result>] [--detail <text>]
akagent task execution finish <task-id> <execution-id> --caller-id <id> --operation-id <id> --expected-revision <revision> --contract <name> --result <result>
akagent task execution handoff <task-id> <predecessor-id> --successor-execution <id> --operation-id <id> --expected-revision <revision> --takeover-verified --predecessor-closed
akagent task execution list <task-id>
akagent task execution inspect <task-id> [<execution-id>]
akagent task execution session add <task-id> <execution-id> --tool <tool> --session-id <id> [--reference-path <path>]
akagent task execution session end --tool <tool> --session-id <id> [--reason <reason>] [--task-id <id> --execution-id <id>]
akagent task execution session resume --tool <tool> --session-id <id> [--previous-session-id <id>] [--task-id <id> --execution-id <id>]
akagent task execution evidence <list|inspect> <task-id> <execution-id> [<capture-id>]
akagent task execution publish <task-id> <execution-id> --condition <condition> [--reason <reason>] [--activity <activity>]
akagent task execution archive <task-id> <execution-id>
akagent task execution reconcile <task-id>
```

Execution creation records an optional tool-neutral attempt without starting a process.
The command and target are durable metadata, not instructions to execute a program.
Every execution view names its `provenance`: `managed` for executions from `task begin` or `task execution create`, even with `--target external`, and `external` only for the `task external` family.
Use `task inspect`, `task execution inspect`, or `task execution list` to read an execution's current `revision` before guarded observation or completion.
Those reads include revision `0`.
Human `task inspect` output includes the same revision.
`--target external` on this managed command does not create an external execution.
An execution can select one resource while coordinating other resources through the task ID.
External callers can append typed provenance with `task execution observe`.
Observation writes require `--caller-id`, `--operation-id`, and the current `--expected-revision`, plus source, timestamp, host, and boot provenance.
The `observe` command applies only to external executions, which start at revision `1`; `--expected-revision 0` is accepted syntactically and is rejected as a managed-record or stale-revision conflict, never as malformed input.
A managed execution, whose revision starts at `0`, is closed with `task execution finish` and cannot receive `observe` calls; its only observations are [session ends and resumes](#agent-session-ends).
Observations remain historical and do not change execution lifecycle state.
External callers can finish an attempt with `task execution finish` by naming the completion contract and supplying the current revision.
The same command closes a managed execution, including one whose revision is `0`, before or after the parent task is terminal.
That close preserves managed provenance and does not infer completion.
Handoff remains the successor-takeover path and is not required before finish.
`task execution reconcile` does not close executions.
Equivalent operation retries return the existing record without changing its revision.
A reused operation ID with different inputs, a stale revision, a different caller, or a terminal mutation returns a structured conflict.
Execution archive contains the durable execution and event history without terminal capture or process inspection.

`task execution handoff` is a separate successor-authorized disposition for managed executions.
The predecessor must remain managed, be published with condition `waiting` and activity `handed off`, and match the supplied revision.
The named successor must be a distinct active managed execution on the same nonterminal task.
The caller must explicitly affirm both independently verified takeover and predecessor closure.
The record-only core does not inspect tmux or prove those external facts, so do not use the flags without an independently verified receipt.
The operation preserves managed provenance, records the successor execution ID, increments the predecessor revision, and terminalizes its record with result `handed_off`.
It does not claim that the predecessor process exited successfully.
Operation IDs provide idempotent retries, and stale revisions, inactive successors, incomplete attestations, external executions, and changed terminal mutations are rejected.
A refusal is one `conflict` that names every failed precondition, numbered when there are several, with a matching numbered recovery.
It distinguishes a successor recorded on another task (naming that task), an unknown successor, an inactive or closed successor, a predecessor not published `waiting` / `handed off` (showing its current condition and activity), an already closed predecessor, a terminal task, and a stale revision (showing the current one).
A successor begun as a child on another task can never take a handoff; close the predecessor with an operator-directed `task execution finish` after independent verification instead.
Managed executions may have revision `0`; supply the current value returned by inspection.

A provider or external tool may record non-secret session provenance.
The core validates only the reference shape and never opens or parses the provider file.
Evidence commands inspect only local path metadata and never read provider content.
Missing references remain historical evidence and do not prove completion.

## State and completion

```text
akagent task publish <task-id> --condition <active|waiting|blocked|failed|none> [--reason <reason>] [--activity <activity>]
akagent task execution publish <task-id> <execution-id> --condition <active|waiting|blocked|failed|none> [--reason <reason>] [--activity <activity>]
akagent task finish <task-id> <succeeded|failed> <result>
akagent task disposition <task-id> <in-flight|deferred|terminal> --reason <reason> [--expected-revision <revision>]
```

Publication updates durable conditions and heartbeats only.
It does not synchronize process, tmux, Git, credential, or provider state.
Finish records explicit task completion and marks the task terminal without inferring success from a missing process.
Finish does not close executions: while a managed execution is still open, its output carries a `warning` naming the execution and how to close it.
`task archive` refuses while the caller's own execution (the open attempt named by `AKAGENT_TASK_ID` and `AKAGENT_EXECUTION_ID`) is still open; close it with `task deliver` or `task execution finish` first. Other callers can archive as before.
A repeated equivalent legacy finish is a successful no-op, but a different terminal result cannot overwrite the existing record without the revision-checked external completion contract.
The record preserves unknown, stale, missing, and contradictory observations.
A missing process never triggers completion or implicit reactivation.

## Checkpoints and recovery

```text
akagent task checkpoint write <task-id> --idempotency-key <key> --expected-revision <revision> --task-kind <kind> --completion-contract <contract> --next-action <action> ...
akagent task checkpoint inspect <task-id> [--format <toon|json>]
akagent task reconcile [<task-id>]
```

Checkpoints are bounded, provider-neutral handoffs with revision guards and idempotency keys.
They preserve purpose-tagged context references, resource and session references, verification facts, and uncertain external operations.
Recovery is store-only and offline-safe.
External tools must verify uncertain process, Git, worktree, provider, or forge operations before replaying them.
See [recovery-checkpoints.md](recovery-checkpoints.md) for the complete checkpoint contract.

Legacy unfinished and stopped tasks use explicit store-only migration or adoption.
Task and resource IDs and historical Git and session facts are preserved.
The core does not create duplicate tasks or worktrees and does not reactivate work implicitly.
Legacy manifests, archives, events, credential metadata, and storage schema version `1` remain readable.

## Cleanup at close

A task can register what undoes something it started, when it starts it. `task deliver` and `task finish` run the registered steps after the close is recorded, newest first, and report them in a `cleanup` section.

```sh
akagent task cleanup add fix-login -- rm -rf "$PWD/.cache/fix-login"
akagent task cleanup add fix-login --pid 4242
```

- A command is an argument vector, run without a shell in the directory where it was registered, with its output discarded and a one-minute timeout. It fails without running if that directory is gone.
- `--pid` records the process start time and sends `SIGTERM` at close only if the same process is still running, so a reused PID is never signalled. Prefer it to registering `kill <pid>`.
- A step that fails does not undo or fail the close. It stays `failed` until `akagent task cleanup run <task-id>`, which retries unfinished steps and exits 1 if any fail. Finished steps do not run again. Write steps so that a repeated run is harmless.
- A step runs only on the host that registered it. Steps cannot be added to a closed task.
- Commands are stored and shown as written. Keep credentials out of them.

When a recorded worktree of the task still exists, the same report lists up to 20 processes with a working directory or open file under it (`holders`, from `lsof`), leaving out `akagent` and its ancestors. The list is information only: `akagent` never signals a process it found this way.

## Inventory and delivery

The default `task list` view is `in-flight`.
Use `--view attention`, `--view maintenance`, `--view deferred`, or `--view history` for deterministic inventory slices.
Use `--all` to include every durable record.
Keyword matching applies only to task titles and task or resource branches.
Repository and worktree filters are exact matches and compose with keyword and view filters.
Results are sorted by task ID and include a definitive total.

Agents use external Git and forge tools for commits, pull requests, and merges.
They may record provider-neutral delivery URLs with `task resource update`.
The core does not call GitHub, Bitbucket, or another forge.

## Worker and compatibility protocol

`worker inspect` reports worker protocol version `2`, the binary's `build_revision`, and declarative capabilities for `registry`, `checkpoint`, `observation`, `handoff`, and `messaging`.
The revision is the full Git commit used to build the binary, or `unknown` for builds without revision metadata.
Build with `go build -ldflags "-X=github.com/akofink/akagent-cli/internal/app.buildRevision=$(git rev-parse HEAD)" -o akagent ./cmd/akagent` to embed the current commit.
`akagent update` applies the same build flag automatically and bounds Git and Go build commands to five minutes.
A fetch timeout is reported as retryable.
It does not scan for Git, tmux, providers, credentials, or worktrees as prerequisites.
Storage schema version `1` remains readable.
Removing command families and changing lifecycle meanings is a protocol-breaking change documented by version `2`.
