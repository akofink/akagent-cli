# Derived state and deterministic checks

This document defines how `akagent` stops asking agents to hand-record facts that drift from their real source of truth.
It decides which record fields stay, which become derived, and which are retired, and it defines the adapter contract and the `task check` command.

## Problem

The record-only registry asks agents to publish conditions, observations, Git facts, and delivery metadata that describe systems akagent does not own.
Those copies drift after a rebase, merge, branch deletion, terminal restart, provider quota stop, or lost machine.
In daily use, stores accumulated dozens of executions still `active`, `waiting`, or `created` under tasks that had already finished, and no inventory view surfaced them.
Resource views printed `committed: false`, `dirty: false`, and `untracked: false` for every resource even though no current command ever observes those facts.
Operators then reconciled records by hand against Git, GitHub, and terminal panes, which is the work akagent should do deterministically.

## Principles

- The real system is the authority for its own state: Git for checkouts and branches, the forge for pull requests and checks, the terminal host for panes, and the provider for sessions.
- akagent keeps only identity, intent, bindings, lineage, and explicit decisions, and derives everything else at read time.
- The local akagent store is a cache.
  The operator's durable work record lives outside akagent, and every kept field must be reconstructable from it or from live sources.
  Losing the store must never lose the only copy of a decision.
- Derived state is observed, never written back.
  `task check` does not mutate the store, a checkout, the forge, a pane, or a provider session.
- `task inspect`, `task list`, reconciliation, and every write path stay offline and never call an adapter.
  Only `task check` reads live systems, and only when asked.
- `unknown` is not `missing`, `missing` is not completion, and a green check is not delivery.
  Completion stays an explicit, guarded declaration against a named contract.
- Output is deterministic for the same store snapshot and the same adapter responses.
  It contains no timestamps, credentials, command output, file paths from provider state, or provider content.

## Sources of truth

| Fact | Authority | How akagent gets it |
| --- | --- | --- |
| Task identity, title, intent, disposition, completion | Operator work record and explicit akagent commands | Kept (cache) |
| Repository, branch, and worktree binding | Agent declaration at creation | Kept (cache) |
| Worktree existence, registration, branch, dirty and untracked state | Git | Git adapter |
| Local branch existence and head | Git | Git adapter |
| Pull request identity, state, and head | Forge | GitHub adapter |
| Check runs and commit statuses on the PR head | Forge | GitHub adapter |
| Execution identity, lineage, command label, session references | Agent declaration | Kept (cache) |
| Whether an execution's agent is still running, idle, or done | tmux on the execution's host | Terminal adapter (phase 2) |
| Whether a provider session record still exists | Provider | Provider adapter (designed below, not shipped) |
| Consistency between kept records | akagent store | Record-consistency rules (offline) |

## Record disposition

"Keep" means akagent stores it as a cache that the operator record can restore.
"Derive" means `task check` computes it live and akagent stops asking agents to write it.
"Legacy" means the field stays readable for compatibility and is no longer presented or recommended; removal waits for a versioned protocol migration.

### Tasks

| Field | Decision | Notes |
| --- | --- | --- |
| ID, title, provenance, caller, revision | Keep | Identity and guarded-write anchors. |
| Disposition (`in-flight`, `deferred`, `terminal`) | Keep | Operator decision, not derivable. |
| Condition, reason, activity | Keep as a claim | Agent-declared; `task check` flags claims contradicted by records or live state. |
| Finish result, external completion, archive | Keep | Explicit completion is never derived. |
| Checkpoints, events | Keep | Bounded handoff and audit history. |
| Task-level branch, base, worktree | Legacy | Superseded by resources. |
| Task-level `committed`, `dirty`, `untracked` | Legacy | Already omitted from views unless a legacy record set them. |
| Cleanup, worktree cleanup, credential cleanup states, cleanup debt | Legacy | Cleanup is derived from worktree and branch existence after delivery. |

### Resources

| Field | Decision | Notes |
| --- | --- | --- |
| ID, repository, branch, worktree path, base revision | Keep | The binding every adapter starts from. |
| External URLs | Keep as a hint | The GitHub adapter verifies a linked PR against the repository and branch; a URL alone is never proof. |
| `head` (`--head` at creation) | Legacy | A creation-time snapshot; the Git adapter reports the live head. |
| `committed`, `dirty`, `untracked` | Derive | No v2 command sets them; views omit them unless a legacy record set them. |
| Delivery metadata such as `delivery=pull-request-opened` | Derive | The GitHub adapter reports PR state; stop recording it by hand. |
| Observation history | Keep as history | Never displayed as present truth. |
| Cleanup states and debt | Legacy | As for tasks. |

### Executions

| Field | Decision | Notes |
| --- | --- | --- |
| ID, predecessor, command label, target, resource, working directory | Keep | Identity and lineage for provider or model switches. |
| Session references | Keep | The binding the terminal and provider adapters start from. |
| Lifecycle and condition | Keep as a claim | Compared with task state offline and with live adapters when they ship. |
| Typed observations (`--process-state`, `--result`) | Keep as history | Still useful on hosts without a terminal adapter; stop recommending them where an adapter covers the host. |
| Guarded finish, external completion, handoff disposition | Keep | Explicit completion is never derived. |

### Repositories

Repository registrations stay as cached local paths and policies.
They let the Git adapter find the primary clone for worktree registration checks.

## Findings

Each check produces findings with a fixed shape:

```text
surface  what was checked: task, worktree, branch, pull_request, checks, or execution:<id>
state    current | stale | missing | unknown
code     stable machine-readable reason
detail   optional redaction-safe value such as a PR URL, head commit, or check names
action   deterministic next step for an agent or operator
```

`current` means the live source agrees with the record, or the record needs nothing.
`stale` means a record, claim, or live state disagrees and needs a decision.
`missing` means the bound thing does not exist where it should.
`unknown` means the adapter could not observe the surface: unsupported remote, unreachable host, absent credentials, network failure, ambiguous match, or no adapter yet.
A finding needs action when its state is `stale` or `missing`.
`unknown` findings are shown but never counted as action or as success.

Codes are part of the public protocol.
Adding a code is compatible; renaming or repurposing one is a breaking change.

### Record-consistency rules

These rules read only the store and run even with `--offline`.

| Surface | Condition | State and code |
| --- | --- | --- |
| `execution:<id>` | Task is terminal and the execution is not finished, stopped, completed, or handed off | `stale` `task_terminal` |
| `execution:<id>` | Execution is finished, stopped, completed, or handed off | `current` `closed` |
| `execution:<id>` | Task and execution are open and no liveness adapter applies | `unknown` `adapter_unavailable` |
| `task` | Task condition is `active`, it has executions, and every execution is closed | `stale` `no_open_execution` |
| `task` | `--all` could not load the task's records | `stale` `record_unreadable` |

A task is terminal when it is finished or stopped, externally completed, or archived.

### Live rules

| Surface | Condition | State and code |
| --- | --- | --- |
| `worktree` | Bound path is registered with the repository, on the bound branch, and clean | `current` `registered` |
| `worktree` | Registered but has tracked or untracked changes | `stale` `dirty` |
| `worktree` | Registered but on another branch | `stale` `branch_mismatch` |
| `worktree` | Still registered after the task is terminal | `stale` `retained_after_finish` |
| `worktree` | The repository's main worktree (primary checkout) after the task is terminal | `current` `primary_checkout` |
| `worktree` | Not in `git worktree list` or absent from disk while the task is open | `missing` `not_registered` or `path_missing` |
| `worktree` | Not in `git worktree list` after the task is terminal | `current` `removed_after_finish` |
| `branch` | Local ref exists | `current` `local_ref`, detail is the live head |
| `branch` | Local ref is gone while the task is open | `missing` `local_ref_missing` |
| `branch` | Local ref is gone after the task is terminal | `current` `removed_after_finish` |
| `pull_request` | Exactly one PR on the bound repository and head branch | `current` `open` or `merged`, detail is the PR URL |
| `pull_request` | That PR is closed without merge | `stale` `closed` |
| `pull_request` | No PR | `missing` `not_found` |
| `pull_request` | No PR on the branch while a PR URL is recorded | `stale` `link_mismatch` |
| `checks` | Every check run and commit status on the PR head succeeded | `current` `reported_success` |
| `checks` | Any is pending or failed | `stale` `pending` or `failed`, detail lists check names |
| `checks` | None reported | `missing` `none_reported` |
| `checks` | The local branch head differs from the PR head | `stale` `head_mismatch` |
| `task` | Task is open, it has resources, and every resource has a merged PR | `stale` `delivered_unfinished` |

Adapter failures, ambiguous matches, truncated results, and unsupported remotes are `unknown` with a specific code.
One adapter's failure never hides another adapter's findings.
`reported_success` does not name the repository's required check: the agent still verifies the named delivery gate.

## The `task check` command

```text
akagent task check <task-id|keyword> [--offline] [--format <toon|json>]
akagent task check --all [--offline] [--format <toon|json>]
```

Single-task mode reports every finding for the task, including `current` ones.
`--all` checks every task in the store, including archived ones.
It runs live adapters only for tasks that are not terminal, runs record-consistency rules for all of them, and prints only tasks and findings that need action.
For a terminal task it reads only local Git, and only for a resource whose recorded worktree path still exists: it reports that resource's `worktree` finding (for example `retained_after_finish` or `dirty`) and never calls the forge or checks the branch.
A removed worktree path costs one path probe and no Git call.
A terminal task bound to the repository's primary checkout reports `current` `primary_checkout`, because the task never owned that checkout, so an automatic cleanup sweep must not remove it.
Its summary counts every finding it evaluated.
`--offline` skips live adapters and reports their surfaces as `unknown` `offline` in single-task mode; with `--all` it also skips the terminal-task worktree reads.

Exit code `0` means the check ran, even when findings need action.
Exit code `1` means the store could not be read or the task does not exist.
Exit code `2` means invalid arguments.
Callers gate on `summary.needs_action`, not on the exit code.

## Adapters

### Contract

An adapter is an in-process, read-only Go function in `internal/derived` that takes a record snapshot and a `Runner` and returns typed findings.
`Runner` executes one argument-vector command with a bounded context; it never uses a shell and never receives a secret as an argument.
Adapters authenticate only through the external tool's own credential store, such as the `gh` login.
Failures become `unknown` findings with stable codes; raw command output and error text are never copied into findings.
Adapters run in a fixed order, and findings are sorted by resource ID and execution ID.

To add an adapter:

1. Name the surface and its binding: which kept fields it starts from, and which host it must run on.
2. Define its states and codes in this document before shipping.
3. Implement it against `Runner` so tests use fixtures, not the network or a real terminal.
4. Cover current, stale, missing, unavailable, ambiguous, and truncated responses, plus redaction of command failure text.
5. Wire it into the check projection without changing any write path.

External plugin executables are out of scope.
They would reintroduce an orchestration surface and make output depend on unknown code.

### Git

The Git adapter resolves the repository's registered path, falling back to the bound worktree path.
It verifies that the worktree is listed by `git worktree list --porcelain`, that it exists, that its current branch equals the bound branch, and whether `git status --porcelain` reports changes.
It resolves `refs/heads/<branch>` exactly, so a branch name cannot be interpreted as an option.
It never fetches, so remote-tracking refs are not consulted.
A worktree or branch on another host is `unknown`, not `missing`, because the path cannot be resolved locally.

### GitHub

The GitHub adapter derives the owner and repository from the checkout's `origin` URL, accepting only exact `github.com` HTTPS, SSH, and SCP-style remotes without embedded credentials.
It lists PRs for `owner:branch` in every state through `gh api` and filters to the same head repository.
A recorded PR URL only chooses among several PRs on the branch; a single PR on the branch wins over an unrelated URL.
It then reads check runs and combined commit status for the PR head commit.
A PR head that differs from the local branch head makes the checks `stale`, because checks on another commit say nothing about local work.

### Terminal: tmux phase 2

At execution creation, capture the hostname and `$TMUX_PANE` as immutable, optional binding fields.
Explicit creation flags support external dispatch and historical adoption; a mismatch on retry is a conflict, not a silent rebind.
The pane identifier is not a session reference or proof of liveness.
If no pane was bound, report `unknown` `pane_unbound`; if the host differs, report `unknown` `remote_host` without contacting another host.
If tmux cannot be contacted or its output is invalid, report `unknown` `tmux_unavailable`.
Only an exact pane ID on a reachable local host is a match.
For an open execution, `tmux list-panes -a -F` reads pane and window IDs and the window-scoped `@agent_state` option without sending keys or reading scrollback.
If several panes share the window, its option cannot be attributed to this execution and the finding is `unknown` `shared_window`.
A bound pane absent from a successful listing is `missing` `no_live_pane`, never completion.
`task begin` also records the tmux server identity (`#{pid}:#{start_time}`) read from the owning pane as `tmux_server`; it is best effort and omitted when tmux cannot be read.
When a record has that identity and the listed pane ID belongs to a server with a different identity, a restart reused the ID: the finding is `missing` `pane_reused`, so a predecessor and a successor on the same pane ID are distinguishable.
Older records without `tmux_server` keep the pane-ID-only behavior.
The hooks clear the window-scoped option for `working` and `idle`, so a present pane with no option is `current` `live` without claiming which of those states applies.
A present pane with `@agent_state=blocked` or `waiting` is `current` `live`, and with `done` is `stale` `agent_done` pending independent verification.
An unrecognized option is `unknown` `state_unavailable`, not an invented status.
Offline checks do not contact tmux; terminal executions retain the offline consistency rules.
Closed executions remain `current` `closed`, and terminal tasks retain `stale` `task_terminal` for open executions regardless of pane state.
No adapter ever closes a record.

### Terminal: hc

An execution begun in an hc terminal without a tmux pane has no pane to read.
When `$HC_TERMINAL_ID` is set and `$TMUX_PANE` is not, `task begin` reads `hc get --json <terminal>` on the owning host and records an `hc` binding: the terminal address, its `created_ms`, and the foreground program name.
It records nothing unless hc answers with a well-formed record naming that address in state `live` with a foreground program, so an unobserved terminal stays `unknown` `pane_unbound`.
A check re-reads `hc get --json <terminal>` for an open execution on this host and reports:

- `current` `live` only when the address still has the recorded `created_ms`, hc reports it `live`, and the foreground name equals the recorded one.
- `unknown` `foreground_changed` when the terminal is live but the bound program is no longer in the foreground, for example a shell after the agent exited.
- `missing` `hc_terminal_reused` when the address now names a terminal with a different `created_ms`.
- `missing` `hc_terminal_ended` when hc reports the terminal `finished`, `exited` or `dead`.
- `unknown` `hc_unavailable` when hc is missing, times out, exits non-zero (including an unknown address) or returns anything other than one record for that address; `unknown` `state_unavailable` for any other state; `unknown` `remote_host` for another host without contacting it.

An unreachable hc is therefore never live, and `task repair superseded-execution` keeps its guard unchanged: it requires the successor's finding to be `live` and still needs the operator's `--verified-ended` attestation for the predecessor.
Records created before this binding, or in a terminal hc could not read, keep `pane_unbound`.

### Lifecycle shortcuts and explicit repair

`task begin <task-id> --title <title> --execution-id <id> --command <label>` creates or adopts a managed task and execution, sets both conditions active, and captures tmux binding at execution creation.
It is idempotent for matching identities and inputs, refuses conflicting titles, bindings, external-provenance records, and terminal tasks, and can resume after a partial write by inspecting and reconciling the task.
It does not launch an agent or infer activity from a pane.
Its execution records `target` `external` as metadata only; views show `provenance: managed`, and only the `task external` family creates `provenance: external`.
`task deliver <task-id> <execution-id> --contract <name> --result <succeeded|failed> --summary <text> --verified` is an explicit verified-delivery declaration: it closes the selected managed execution with its current guarded revision, finishes the task with the named result, and archives it, supporting retries after partial writes.
It refuses delivery while another execution remains open, naming that execution and how to close it.
It also refuses an attempt that is already closed by another path, such as `task execution finish` or a handoff, naming how it was closed; terminal records are never reopened.
When every attempt is closed, record the independently verified outcome with `task finish <task-id> <succeeded|failed> <summary>` and then `task archive <task-id>`.
A retry whose attempt already carries deliver's own completion remains idempotent.
The caller must verify the task-kind delivery contract before invoking it; missing panes and green checks alone never authorize it.
The old create, publish, finish, and archive commands remain available through guidance migration.

`task repair terminal-executions [--task-id <id>] [--execution-id <id>]` selects only open managed executions beneath explicitly terminal tasks.
The default is a deterministic dry-run with IDs, revisions, and proposed actions; it performs no writes.
`--apply --task-id <id> --execution-id <id> --expected-revision <revision> --contract <name> --verified-ended` requires independent attestation for exactly one attempt and records result `unverified` rather than inferring delivery from a missing pane.
A changed revision or ineligible candidate is a conflict.
Externally owned executions require their original owner and stay outside this repair path.
Recheck after each apply; never batch-apply closure to an unverified historical inventory.

### Provider sessions (designed, not shipped)

The provider adapter checks that a session reference path still exists and is a regular file owned by the current user.
It never opens, parses, or indexes session content, and it reports no modification times, because age thresholds are not deterministic.
An absent session file is `missing` `session_record_missing`, which is evidence for the operator, not completion.

## What agents still write

Agents still name task and execution identities, intent and resource bindings at creation because no adapter can decide which work belongs to an agent.
Use `task begin` once to create or adopt both identities and mark them active, rather than separate publishes or activity strings.
A caller still records a provider session reference only when resumption needs it, and a checkpoint or disposition only when a decision or handoff cannot be derived from a host.
After independently verifying the named delivery contract, use `task deliver --verified` to explicitly close the execution and task; failure and waiting work require a stated reason and next action rather than implied completion.
For historical terminal tasks, use the dry-run repair preview and individually attest ended attempts before `--apply`; an absent pane alone is never sufficient.

`task check` derives checkout, branch, PR, checks, and local tmux pane status at read time.
Agents do not manually publish routine execution activity, heartbeat, process observations, Git dirty flags, PR delivery metadata, or claims of current terminal state where adapters can read their source.
Remote hosts, unavailable tmux servers, and ambiguous shared windows remain `unknown`, never successes.
Legacy commands stay supported until all agent guidance has migrated.

## Durability

The akagent store is disposable.
Every kept field must also live in the operator's durable work record or in the live system it describes.
Today `task check` needs the cached task and resource bindings, so a lost store cannot yet be checked.
A later importer will rehydrate the cache from a versioned, committed binding block in the work record.
It must be idempotent, leave conflicting identities unresolved for operator review, and never overwrite live truth.
Until it ships, do not claim that akagent survives store loss.

## Trims

Safe in this rollout:

- Resource views omit `committed`, `dirty`, and `untracked` unless a legacy record set them, matching task views.
- Guidance stops recommending `--metadata delivery=...` and `--head`; agents record the binding and a PR URL hint, then run `task check`.
- Guidance recommends `task check` before completion and during recovery instead of hand triage.

Deferred to a versioned protocol migration, after active clients prove compatible:

- Removing legacy task Git fields, resource `head` and Git flags, and cleanup state fields from storage.
- Rejecting `--head` on resource creation.
- Retiring liveness observations on hosts where the terminal adapter is shipped.

Never removed: explicit task finish, guarded execution finish, external completion, and archive.
Archival is retention, not cleanup authorization.

## Future phase: managed notes worktrees

This phase is design only.
It is not part of the current implementation, and nothing in this section ships until the operator decides to adopt it.

### Context

The operator's durable work record is a private notes repository with a `direct` repository policy.
Agents commit straight to `main` and run `syncdots`, which takes a shared lock, runs `git pull --rebase --autostash` and `git push` for the dots and notes checkouts, and then reapplies agent skill links from the notes checkout.
That flow stays unchanged for now.
Its known costs are shared-checkout conflicts between concurrent agents, autostash surprises, and no isolation for half-finished edits.
Agents should not take on manual worktree steps to avoid them.

The goal of this phase is isolation with no extra agent steps: akagent creates, lands, and removes a per-task worktree deterministically, so an agent only edits and commits.

### Boundary change

Every other part of this design is read-only.
This phase would be the first akagent command family that mutates Git, so it must be a separate, explicit decision rather than a side effect of `task check`.
It is limited to repositories registered with a new opt-in policy, called `managed` here, and it never touches a forge, a PR, or any repository with the `worktree` or `direct` policy.

### Commands

```text
akagent task worktree open <task-id> --repository <name>
akagent task worktree land <task-id> --repository <name>
akagent task worktree close <task-id> --repository <name>
```

`open` fetches `origin`, then creates a worktree at `<worktree-root>/<task-id>` on the local branch `akagent/<task-id>` from `origin/main`, and records the binding as a task resource.
Rerunning it returns the existing worktree when the binding and branch match, and refuses when they do not.

`land` requires a clean worktree and only signed commits.
It takes the same lock file as `syncdots`, fetches `origin`, rebases the task branch onto `origin/main`, and pushes `HEAD:main` without force.
Rebasing is safe because the task branch is local and never pushed as a branch; shared `main` is never rewritten.
A non-fast-forward rejection means another writer landed first: `land` re-fetches and retries a bounded number of times.
A rebase conflict aborts the rebase, leaves the worktree and branch intact, and reports the conflict for the agent to resolve.
After a successful push, `land` runs the repository's configured sync command, such as `syncdots`, so the primary checkout fast-forwards and skill links are reapplied by the tool that already owns them.

`close` removes the worktree and deletes the local branch only when the worktree is clean and the branch tip is an ancestor of `origin/main`.
It refuses otherwise, and it never deletes unlanded commits.

Each command is idempotent by task ID, holds no state beyond the task resource, and can be rerun after a crash.

### Fit with the direct flow

Direct agents and worktree agents can coexist, because both converge on `origin/main` under the same lock.
A direct agent keeps committing on the primary checkout and running `syncdots`.
A worktree agent's edits reach the primary checkout only after `land` and the sync command, so an agent editing its own skills must land before relying on them.
Gitignored scratch space stays in the primary checkout, because a task worktree and everything in it is removed on `close`.
Adopting it means updating the notes repository's registration from `direct` to `managed`.
The repository's own instructions currently forbid worktrees and branches, so adoption also requires changing those instructions.

### Checks

`task check` would report a `managed_worktree` surface for the binding:

| Condition | State and code |
| --- | --- |
| Clean and fully landed | `current` `landed` |
| Commits not yet on `origin/main` | `stale` `unlanded` |
| Uncommitted changes | `stale` `dirty` |
| Task terminal and the worktree removed | `current` `removed_after_finish` |
| Task terminal with unlanded commits or changes | `stale` `unlanded_after_finish`, never deleted automatically |

### Open questions

- Whether `land` should call the sync command or only fast-forward the primary checkout and leave skill links to the next `syncdots` run.
- Whether the lock should move from the sync script into a small shared helper so akagent does not depend on its path.
- Whether a merge commit is preferable to a rebase when a task branch carries many commits.

## Rollout and phase 2 PR sequence

Phase 1 shipped the design, Git and GitHub adapters, record-consistency checks, and safe trims.
Phase 2 lands as separate small PRs in this order, each based on the preceding merged main:

1. Design-only PR: specify the tmux binding and codes, lifecycle and repair contracts, and the remaining write boundary (this document).
2. Tmux PR: add optional immutable execution host and pane fields, creation-time capture, and a read-only tmux adapter with fixture tests for live, done, missing, remote, unavailable, and offline cases.
3. Lifecycle PR: add idempotent begin and deliver shortcuts with verified-delivery input and partial-write recovery, retaining every old command.
4. Repair PR: add dry-run-by-default terminal-execution repair with explicit attestation, guarded closure, tests, and the final agent write/derived-state guidance in this document.

Do not install an intermediate binary.
After green CI and the final merge, update the installed binary and demonstrate the before and after `task check --all` counts using only the explicit repair path.
Later work may add a provider session adapter, notes-backed importer, and versioned legacy-field migration.
Managed notes worktrees remain design only, gated by a separate opt-in decision.
The adapter is read-only; lifecycle shortcuts and repair write only the local record store and never control a process.

## Non-goals

- Writing derived facts back into records, or auto-finishing work from a green check, merged PR, or missing pane.
- A daemon, poller, or background cache refresher.
- Reading provider transcripts or terminal scrollback.
- Adapters that mutate Git, the forge, a terminal, or a provider; the only planned Git mutation is the separately gated phase 7.
