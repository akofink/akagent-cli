# Derived state and deterministic checks

`akagent` does not ask agents to hand-record facts about systems it does not own. Git, the forge, the terminal host, and the provider are the authorities for their own state. `akagent task check` reads them live and reports where the records disagree. This page defines what akagent keeps, what it derives, the check findings and codes, and the adapter contract.

## Principles

- akagent keeps only identity, intent, bindings, lineage, and explicit decisions. It derives everything else at read time.
- The local store is a cache. The operator's durable work record lives outside akagent, and every kept field must be reconstructable from it or from live sources.
- Derived state is observed, never written back. `task check` does not mutate the store, a checkout, the forge, a pane, or a provider session.
- `task inspect`, `task list`, reconciliation, and every write path stay offline and never call an adapter. Only `task check` reads live systems.
- `unknown` is not `missing`, `missing` is not completion, and a green check is not delivery. Completion is an explicit, guarded declaration against a named contract.
- Output is deterministic for the same store snapshot and adapter responses. It has no timestamps, credentials, command output, provider file paths, or provider content.

## Sources of truth

| Fact | Authority | How akagent gets it |
| --- | --- | --- |
| Task identity, title, intent, disposition, completion | Operator work record and explicit akagent commands | Kept (cache) |
| Repository, branch, and worktree binding | Agent declaration at creation | Kept (cache) |
| Execution identity, lineage, command label, session references | Agent declaration | Kept (cache) |
| Worktree existence, registration, branch, dirty and untracked state; local branch and head | Git | Git adapter |
| Pull request identity, state, head, and check runs and statuses | Forge | GitHub adapter |
| Whether an execution's agent is still running, idle, or done | tmux or hc on the execution's host | Terminal adapters |
| Whether a provider session record exists | Provider | Provider adapter (designed, not shipped) |
| Consistency between kept records | akagent store | Record-consistency rules (offline) |

## What is kept, derived, or legacy

"Keep" means akagent stores it as a cache the operator record can restore. "Derive" means `task check` computes it and agents stop writing it. "Legacy" means the field stays readable for compatibility but is no longer recommended; removal waits for a versioned protocol migration.

| Record | Keep | Derive or legacy |
| --- | --- | --- |
| Task | ID, title, provenance, caller, revision; disposition (`in-flight`, `deferred`, `terminal`); finish result, external completion, archive; checkpoints and events. Condition, reason, and activity are kept as claims that `task check` flags when contradicted. | Legacy: task-level branch, base, worktree, `committed`, `dirty`, `untracked`; cleanup states and debt (cleanup is derived from worktree and branch existence). |
| Resource | ID, repository, branch, worktree path, base revision; external URLs as a hint (the GitHub adapter verifies a linked PR, and a URL alone is never proof); observation history (never shown as present truth). | Derive: `committed`, `dirty`, `untracked`; delivery metadata such as `delivery=pull-request-opened`. Legacy: `head` (the Git adapter reports the live head); cleanup states. |
| Execution | ID, predecessor, command label, target, resource, working directory; session references; guarded finish, external completion, handoff disposition. Lifecycle and condition are kept as claims. | Typed observations (`--process-state`, `--result`) stay as history for hosts without a terminal adapter; do not recommend them where an adapter covers the host. |
| Repository | Cached local path and policy, so the Git adapter can find the primary clone. | |

Never removed: explicit task finish, guarded execution finish, external completion, and archive. Archival is retention, not cleanup authorization. Resource views omit `committed`, `dirty`, and `untracked` unless a legacy record set them, and guidance recommends `task check` before completion and during recovery instead of hand triage. Removing legacy fields, rejecting `--head` on resource creation, and retiring liveness observations on hosts with a terminal adapter wait for a versioned migration.

## Findings

Each check produces findings of a fixed shape:

```text
surface  task, worktree, branch, pull_request, checks, publication, or execution:<id>
state    current | stale | missing | unknown
code     stable machine-readable reason
detail   optional redaction-safe value such as a PR URL, head commit, or check names
action   deterministic next step for an agent or operator
```

| State | Meaning |
| --- | --- |
| `current` | The live source agrees with the record, or the record needs nothing. |
| `stale` | A record, claim, or live state disagrees and needs a decision. |
| `missing` | The bound thing does not exist where it should. |
| `unknown` | The adapter could not observe the surface: unsupported remote, unreachable host, absent credentials, network failure, ambiguous match, or no adapter. |

A finding needs action when it is `stale` or `missing`. `unknown` findings are shown but never counted as action or as success. Adding a code is compatible; renaming or repurposing one is a breaking change.

### Record-consistency rules

These read only the store and run even with `--offline`. A task is terminal when it is finished, stopped, externally completed, or archived.

| Surface | Condition | State and code |
| --- | --- | --- |
| `execution:<id>` | Task is terminal and the execution is not finished, stopped, completed, or handed off | `stale` `task_terminal` |
| `execution:<id>` | Execution is finished, stopped, completed, or handed off | `current` `closed` |
| `execution:<id>` | Task and execution are open and no liveness adapter applies | `unknown` `adapter_unavailable` |
| `task` | Condition is `active`, it has executions, and every execution is closed | `stale` `no_open_execution` |
| `task` | More than one open execution reports `live` | `stale` `multiple_live_executions` |
| `task` | `--all` could not load the task's records | `stale` `record_unreadable` |

### Live rules

| Surface | Condition | State and code |
| --- | --- | --- |
| `worktree` | Registered with the repository, on the bound branch, and clean | `current` `registered` |
| `worktree` | Tracked or untracked changes | `stale` `dirty` |
| `worktree` | Registered on another branch | `stale` `branch_mismatch` |
| `worktree` | Still registered after the task is terminal | `stale` `retained_after_finish` |
| `worktree` | It is the repository's primary checkout and the task is terminal | `current` `primary_checkout` |
| `worktree` | Not registered or absent from disk while the task is open | `missing` `not_registered` or `path_missing` |
| `worktree` | Not registered after the task is terminal | `current` `removed_after_finish` |
| `branch` | Local ref exists | `current` `local_ref`, detail is the live head |
| `branch` | Local ref is gone while the task is open | `missing` `local_ref_missing` |
| `branch` | Local ref is gone after the task is terminal | `current` `removed_after_finish` |
| `pull_request` | Exactly one PR on the bound repository and head branch | `current` `open` or `merged`, detail is the PR URL |
| `pull_request` | That PR is closed without merge | `stale` `closed` |
| `pull_request` | No PR | `missing` `not_found` |
| `pull_request` | No PR on the branch while a PR URL is recorded | `stale` `link_mismatch` |
| `checks` | Every check run and status on the PR head succeeded | `current` `reported_success` |
| `checks` | Any is pending or failed | `stale` `pending` or `failed`, detail lists check names |
| `checks` | None reported | `missing` `none_reported` |
| `checks` | Local branch head differs from the PR head | `stale` `head_mismatch` |
| `task` | Task is open, has resources, and every resource has a merged PR | `stale` `delivered_unfinished` |

Resources with `delivery_contract` metadata of `local_only` or `local_publication` have no PR: `pull_request` and `checks` are `current` `not_applicable` (not delivery proof), or `stale` `contract_conflict` if a PR link is recorded. For `local_publication`, the `publication` surface compares the committed head with a cached remote-tracking ref (metadata `publication_ref`, default `refs/remotes/origin/main`, never fetched): `current` `published_cached` (verify remote freshness before delivery), `current` `unpublished`, `unknown` `publication_unverified`, or `unknown` `publication_ref_invalid`. After the task is terminal, `unpublished` becomes `stale` `unpublished_after_finish`.

Failures are `unknown` with a specific code, never copied error text, and one adapter's failure never hides another's findings:

| Code | Cause |
| --- | --- |
| `repository_unavailable`, `binding_missing`, `git_unavailable` | Repository path not resolvable on this host, no recorded branch or worktree path, or a Git command failed |
| `unsupported_remote`, `github_unavailable`, `pr_unverified` | Remote is not an exact github.com HTTPS, SSH, or SCP URL, or `gh` could not answer |
| `result_truncated`, `ambiguous_pulls` | The PR list was truncated or matched several PRs |
| `head_missing`, `checks_unavailable`, `checks_truncated`, `statuses_unavailable` | The PR head or its check data could not be read completely |
| `offline` | `--offline` skipped the live adapter |

`reported_success` does not name the repository's required check: the agent still verifies the delivery gate.

## The `task check` command

```text
akagent task check <task-id|keyword> [--offline] [--format <toon|json>]
akagent task check --all [--offline] [--format <toon|json>]
```

- Single-task mode reports every finding, including `current` ones.
- `--all` checks every task, including archived ones, and prints only tasks and findings that need action. It runs live adapters only for non-terminal tasks. For a terminal task it reads local Git only, and only when a resource's recorded worktree path still exists, reporting that `worktree` finding and never calling the forge. A removed path costs one probe and no Git call. The summary counts every finding evaluated.
- A terminal task bound to the primary checkout reports `current` `primary_checkout`: the task never owned it, so a cleanup sweep must not remove it.
- `--offline` skips live adapters and reports their surfaces as `unknown` `offline`; with `--all` it also skips the terminal-task worktree reads.

| Exit | Meaning |
| --- | --- |
| `0` | The check ran, even when findings need action |
| `1` | The store could not be read or the task does not exist |
| `2` | Invalid arguments |

Callers gate on `summary.needs_action`, not the exit code.

## The `task stalled` command

```text
akagent task stalled [--idle <duration>] [--format <toon|json>]
```

Lists non-terminal tasks that may have stopped without anything happening that would wake an agent. It reads cached records, the same terminal adapters as `task check`, and recorded watcher lock files, on this host only, and writes nothing. No row is evidence of completion, and no row authorizes closing, archiving, or repairing anything.

| Kind | Rule |
| --- | --- |
| `session_ended` | The agent session working on an open execution ended and has not been resumed, as recorded by [`task execution session end`](task-cli.md#agent-session-ends). It replaces the terminal rows for that execution, and applies even while the terminal shows an agent or the execution has no terminal. |
| `execution_gone` | An open execution's bound pane or hc terminal is absent, reused, or ended. Unlike `task check`, this includes tmux answering that no server is running and hc answering `not_found`. Any other adapter failure is not a row. |
| `agent_not_running` | An open execution's hc terminal is live with another foreground program, or its tmux pane reports `@agent_state=done`. |
| `no_open_execution` | The task is `active`, has executions, and all of them are closed. |
| `wait_cleared` | Every `--needs` target finished `succeeded` and no execution of this task is confirmed live. A missing target is not cleared. |
| `wait_failed` | A `--needs` target finished `failed`, whatever the other targets are doing, and no execution of this task is confirmed live. The task is not ready to start. |
| `wait_unverified` | No `--needs` target finished `failed`, and at least one ended without a recorded success (a `terminal` disposition, a `stopped` task, or an external completion with another result) or has no task record on this host, whatever the other targets are doing. The detail names which. |
| `watcher_dead` | A `watch.*` entry in the task's metadata records an open wait on this host and no process holds the lock on its recorded file. A live agent execution does not suppress it. A closed or malformed entry, another host, and a lock file that is missing or cannot be probed are not rows. See [watchers](task-cli.md#watchers-and-their-open-waits). |
| `idle` | No other row applies, no execution is confirmed live, and the newest task or execution event is at least `--idle` old (default `72h`). |

Tasks with disposition `deferred` report only `session_ended`, `execution_gone`, `agent_not_running` and `watcher_dead`. `checked` counts non-terminal tasks, `total` counts rows, and `unreadable` names tasks whose records could not be loaded. Exit codes match `task check`.

## Adapters

An adapter is an in-process, read-only Go function in `internal/derived` that takes a record snapshot and a `Runner` and returns typed findings. `Runner` executes one argument-vector command with a bounded context, never uses a shell, and never receives a secret as an argument. Adapters authenticate only through the external tool's own credential store, such as the `gh` login. Raw command output and error text are never copied into findings. Adapters run in a fixed order, and findings are sorted by resource ID and execution ID. External plugin executables are out of scope: they would reintroduce an orchestration surface and make output depend on unknown code.

To add an adapter: name its surface and binding (the kept fields it starts from, and its host); define its states and codes here before shipping; implement it against `Runner` so tests use fixtures; cover current, stale, missing, unavailable, ambiguous, and truncated responses plus redaction of failure text; and wire it into the check projection without changing any write path.

### Git

The adapter resolves the repository's registered path, falling back to the bound worktree path. It verifies that the worktree is listed by `git worktree list --porcelain`, exists, and is on the bound branch, and whether `git status --porcelain` reports changes. It resolves `refs/heads/<branch>` exactly, so a branch name cannot act as an option. It never fetches. A worktree or branch on another host is `unknown`, not `missing`.

### GitHub

The adapter derives owner and repository from the checkout's `origin`, accepting only exact `github.com` HTTPS, SSH, and SCP-style remotes without embedded credentials. It lists PRs for `owner:branch` in every state through `gh api` and filters to the same head repository. A recorded PR URL only chooses among several PRs on the branch; a single PR on the branch wins over an unrelated URL. It then reads check runs and combined status for the PR head commit. A PR head that differs from the local branch head makes checks `stale`, because checks on another commit say nothing about local work.

### Terminal: tmux

`task begin` records the hostname and `$TMUX_PANE` as immutable, optional binding fields, plus the tmux server identity (`#{pid}:#{start_time}`) as `tmux_server` when readable. Explicit creation flags support external dispatch and adoption; a mismatch on retry is a conflict, not a silent rebind. The pane ID is not a session reference or proof of liveness. Only an exact pane ID on a reachable local host matches. For an open execution, `tmux list-panes -a -F` reads pane and window IDs and the window-scoped `@agent_state` option, without sending keys or reading scrollback.

| Condition | State and code |
| --- | --- |
| No pane bound | `unknown` `pane_unbound` |
| Bound on another host (no contact is made) | `unknown` `remote_host` |
| tmux cannot be contacted or its output is invalid | `unknown` `tmux_unavailable` |
| Several panes share the window, so its option cannot be attributed | `unknown` `shared_window` |
| Bound pane absent from a successful listing | `missing` `no_live_pane`, never completion |
| Pane ID belongs to a server with a different identity (a restart reused it) | `missing` `pane_reused` |
| Pane present, no option, or `blocked` or `waiting` | `current` `live` |
| Pane present with `@agent_state=done` | `stale` `agent_done`, pending independent verification |
| Unrecognized option | `unknown` `state_unavailable` |

The hooks clear the option for `working` and `idle`, so a live pane with no option does not claim which applies. Records without `tmux_server` keep pane-ID-only behavior. Offline checks do not contact tmux. Closed executions stay `current` `closed`, and open executions of terminal tasks stay `stale` `task_terminal` regardless of pane state. No adapter ever closes a record.

### Terminal: hc

An execution begun in an hc terminal without a tmux pane has no pane to read. When `$HC_TERMINAL_ID` is set and `$TMUX_PANE` is not, `task begin` reads `hc get --json <terminal>` on the owning host and records an `hc` binding: the terminal address, its `created_ms`, and the foreground program name. It records nothing unless hc returns a well-formed record for that address in state `live` with a foreground program, so an unobserved terminal stays `unknown` `pane_unbound`. The one exception is a caller that cannot read hc at all, such as an agent in a sandbox that denies the hc socket: when `hc get` itself fails, `task begin` records `AKAGENT_HC_LAUNCH` (`<terminal>:<execution-id>:<created_ms>:<foreground>`, set by the launcher from its own hc read just before it execs the agent) if the terminal equals `$HC_TERMINAL_ID` and the execution ID equals `--execution-id`. A readable hc always takes precedence. A check re-reads `hc get --json <terminal>` for an open execution on this host:

| Condition | State and code |
| --- | --- |
| Same `created_ms`, hc reports `live`, foreground name equals the recorded one | `current` `live` |
| Terminal is live but the bound program is no longer in the foreground, such as a shell after the agent exited | `unknown` `foreground_changed` |
| The address now names a terminal with a different `created_ms` | `missing` `hc_terminal_reused` |
| hc reports `finished`, `exited`, or `dead` | `missing` `hc_terminal_ended` |
| hc is missing, times out, exits non-zero (including an unknown address), or does not return exactly one record for the address | `unknown` `hc_unavailable` |
| Any other hc state | `unknown` `state_unavailable` |
| Another host (no contact is made) | `unknown` `remote_host` |

An unreachable hc is never live. `task repair superseded-execution` keeps its guard: it needs the successor's finding to be `live` and still needs the operator's `--verified-ended` attestation for the predecessor. Records created before this binding, or in a terminal hc could not read, keep `pane_unbound`.

### Provider sessions (designed, not shipped)

The adapter would check that a session reference path still exists and is a regular file owned by the current user. It never opens, parses, or indexes session content and reports no modification times. An absent file is `missing` `session_record_missing`: evidence for the operator, not completion.

## What agents still write

Agents name task and execution identities, intent, and resource bindings at creation, because no adapter can decide which work belongs to an agent. Use `task begin` once to create or adopt both identities and mark them active. Record a provider session reference only when resumption needs it, and a checkpoint or disposition only when a decision or handoff cannot be derived from a host. After independently verifying the named delivery contract, use `task deliver --verified`. Failure and waiting work need a stated reason and next action, never implied completion.

Agents do not publish routine activity, heartbeats, process observations, Git dirty flags, PR delivery metadata, or claims of terminal state where an adapter can read the source. Remote hosts, unavailable tmux servers, and ambiguous shared windows stay `unknown`, never success. Legacy commands stay supported until all guidance has migrated.

### Lifecycle commands

`task begin <task-id> --title <title> --execution-id <id> --command <label>` creates or adopts a managed task and execution, sets both conditions active, and captures the terminal binding. It is idempotent for matching identities and inputs, refuses conflicting titles, bindings, external-provenance records, and terminal tasks, and can resume after a partial write by inspecting and reconciling. A first begin with invalid execution inputs or a missing takeover predecessor leaves no new task record. It does not launch an agent or infer activity from a pane. A new attempt is refused while another execution of the task is open, naming it. Two exceptions admit it: the other attempt published `waiting` with activity `handed off`, or `--takeover-from <execution-id>` names it as the attempt being replaced. Repeating an existing execution ID is not refused for this reason, and `task execution create` permits multiple open executions on a nonterminal task. Activating a `waiting`, `blocked`, or `failed` record drops its reason and activity, so `begin` first keeps them in a `replaced` task event, and prints them in a `replaced` list, as `task events` does. Repeating a handed off execution ID is refused while another execution that is not handed off is open, because activating it would remove the marker the handoff needs; publish it `active` explicitly to abandon the handoff. Naming a predecessor does not close it; close it with `task execution handoff` or `finish` after verifying it ended. The execution shows `target` `external` as metadata only and `provenance: managed`; only the `task external` family creates `provenance: external`.

`task deliver <task-id> <execution-id> --contract <name> --result <succeeded|failed> --summary <text> --verified` closes the selected managed execution with its current guarded revision, finishes the task with the result, and archives it, and supports retries after partial writes. Delivery is final, and `--contract` is free text; `--dry-run` in place of `--verified` runs the same checks and writes nothing. It refuses while another execution is open, or when the attempt was already closed by another path such as `task execution finish` or a handoff, and names how to close or how it was closed. Terminal records are never reopened. The caller verifies the task-kind delivery contract first; a missing pane or green check never authorizes it. Without `deliver`, finish with `task finish <task-id> <succeeded|failed> <summary>` and then `task archive <task-id>`; finish warns while an execution is open, and archive refuses while the caller's own execution is open.

`task repair terminal-executions [--task-id <id>] [--execution-id <id>]` selects only open managed executions beneath explicitly terminal tasks. The default is a deterministic dry run with IDs, revisions, and proposed actions. `--apply --task-id <id> --execution-id <id> --expected-revision <revision> --contract <name> --verified-ended` attests exactly one attempt and records result `unverified`, never inferring delivery from a missing pane. A changed revision or ineligible candidate is a conflict. Externally owned executions stay outside this path. Recheck after each apply, and never batch-apply closure to an unverified inventory.

## Durability

The akagent store is disposable: every kept field must also live in the operator's durable work record or the live system it describes. Today `task check` needs the cached task and resource bindings, so a lost store cannot yet be checked. A later importer would rehydrate the cache from a versioned, committed binding block in the work record, idempotently, leaving conflicting identities for operator review and never overwriting live truth. Until it ships, do not claim akagent survives store loss.

## Non-goals

- Writing derived facts back into records, or auto-finishing work from a green check, merged PR, or missing pane.
- A daemon, poller, or background cache refresher.
- Reading provider transcripts or terminal scrollback.
- Adapters that mutate Git, the forge, a terminal, or a provider.

## Design only: managed notes worktrees

Nothing in this section ships until the operator decides to adopt it. The operator's notes repository uses a `direct` policy: agents commit to `main` and run `syncdots`. That stays unchanged for now. Its costs are shared-checkout conflicts, autostash surprises, and no isolation for half-finished edits. The aim of this phase is isolation with no extra agent steps: akagent would create, land, and remove a per-task worktree so an agent only edits and commits.

It would be the first akagent command family that mutates Git, so it is a separate, explicit decision, limited to repositories registered with an opt-in `managed` policy. It never touches a forge, a PR, or a `worktree` or `direct` repository.

```text
akagent task worktree open <task-id> --repository <name>
akagent task worktree land <task-id> --repository <name>
akagent task worktree close <task-id> --repository <name>
```

- `open` fetches `origin`, creates `<worktree-root>/<task-id>` on local branch `akagent/<task-id>` from `origin/main`, and records a task resource. Rerunning returns the existing worktree when binding and branch match, and refuses otherwise.
- `land` requires a clean worktree and only signed commits. It takes the same lock as `syncdots`, fetches, rebases the task branch onto `origin/main`, and pushes `HEAD:main` without force. The branch is local and never pushed, so shared `main` is never rewritten. A non-fast-forward rejection re-fetches and retries a bounded number of times. A rebase conflict aborts the rebase, keeps the worktree and branch, and reports it. After a push it runs the repository's sync command so the primary checkout fast-forwards and skill links are reapplied.
- `close` removes the worktree and deletes the local branch only when the worktree is clean and the branch tip is an ancestor of `origin/main`. It never deletes unlanded commits.

Each command is idempotent by task ID and holds no state beyond the task resource. Direct and worktree agents coexist because both converge on `origin/main` under one lock, but a worktree agent's edits reach the primary checkout only after `land`, so an agent editing its own skills must land first. Gitignored scratch stays in the primary checkout, because `close` removes the worktree. Adoption means changing the repository's registration from `direct` to `managed` and updating its instructions, which currently forbid worktrees and branches.

`task check` would report a `managed_worktree` surface:

| Condition | State and code |
| --- | --- |
| Clean and fully landed | `current` `landed` |
| Commits not yet on `origin/main` | `stale` `unlanded` |
| Uncommitted changes | `stale` `dirty` |
| Task terminal and the worktree removed | `current` `removed_after_finish` |
| Task terminal with unlanded commits or changes | `stale` `unlanded_after_finish`, never deleted automatically |

Open questions: whether `land` should call the sync command or only fast-forward the primary checkout; whether the lock should move into a shared helper so akagent does not depend on the sync script's path; and whether a merge commit beats a rebase for branches with many commits.
