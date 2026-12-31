# Protocol

The CLI protocol defines local record identity, transitions, observations, output, errors, inventory, and recovery. External tools define process, Git, tmux, credential, provider, and forge behavior.

## Worker

```toon
worker:
  id: local
  protocol_version: 2
  architecture: arm64
  operating_system: linux
  features[5]: registry,checkpoint,observation,handoff,messaging
```

Worker inspection is declarative.
It does not scan for Git, tmux, providers, credentials, worktrees, or executables.
Capabilities describe retained record operations, including local messaging, not host-side orchestration.

## Records

| Record | Fields |
| --- | --- |
| Task | Immutable ID, title, caller metadata, condition, result, events, observations, checkpoints, disposition, resources, and executions |
| Resource | Repository, branch, base and head revisions, worktree, Git facts, recovery debt, archive state, delivery metadata, and historical credential metadata |
| Execution | Target, command metadata, optional resource ID, lifecycle facts, observations, recovery state, and session references |

All paths, process facts, Git facts, provider references, and delivery URLs are caller-declared or historical facts.
The core does not inspect their targets.
A session reference contains a tool identifier, session ID, and optional absolute reference path.
The path is provider-owned state and is never opened or parsed.

Task and resource IDs remain stable across migration.
UUIDv7 is used when the caller does not provide an ID.
Titles, branches, labels, paths, and session IDs are attributes, not identity.

## State model

Lifecycle phases remain readable as:

```text
created | starting | running | stopped | finished
```

New record-only work is created in `created` and completed as `finished`.
`starting`, `running`, and `stopped` remain readable historical values from legacy orchestration records.
Derived `status` reports `active` for record-only work whose lifecycle is `created` and whose published condition is `active`.
Task and resource `committed`, `dirty`, and `untracked` are legacy facts with no v2 setter and are omitted from views unless set.
A resource `head` is the caller-supplied creation-time value, not the live head; `task check` derives live Git and forge state.

`task check` can verify an exact resource worktree in another clone of the registered repository when its top level, matching origin identity, common directory and Git worktree registration are directly proven. Missing or unverifiable bindings remain findings; the checker never recreates resources.

Explicit resource metadata `delivery_contract=local_only` makes PR/check surfaces inapplicable, not delivered. `delivery_contract=local_publication` instead checks committed-head ancestry against the owning clone's cached `refs/remotes/origin/main` (or an exact `publication_ref=refs/remotes/...`). It never fetches or claims current remote truth. An unpublished active branch is not lost work; unpublished terminal work remains stale. A recorded PR link conflicts with a non-PR contract. Absent or unrecognized contracts retain legacy forge checks. No existing records are automatically relabeled.

Agent conditions are:

```text
active | waiting | blocked | failed | none
```

The core records conditions and observations independently.
It does not derive completion from process absence, archive state, age, or provider data.
Unknown, stale, unavailable, and contradictory observations remain visible.
A caller must explicitly record a finish result.
External execution observations are historical and require the owning caller and current execution revision.
External execution completion requires the owning caller, a unique operation ID, a named completion contract, and the current execution revision.
Inspection always includes that revision, including `0`.
A managed execution created with `task execution create` can use the same finish command before or after its parent task is terminal.
That close preserves managed provenance, records the named contract, and does not infer completion from process absence.
Observation remains limited to externally declared records.
A separate successor-authorized handoff disposition applies only to managed executions published `waiting` / `handed off`.
It requires a distinct active managed successor on the same nonterminal task, the current predecessor revision, a unique operation ID, and caller attestations of independently verified takeover and predecessor closure.
The core records the successor ID and `handed_off` result without changing provenance or claiming process success.
The core cannot verify the external attestations or inspect tmux.
Repeated equivalent operations are idempotent, while stale revisions, changed operation inputs, and terminal mutations are conflicts.
A refused handoff names every failed precondition and its recovery in one conflict.
Terminal records are never reopened; a terminal-mutation conflict says so instead of naming a reopen operation.

## Record-only commands

```text
akagent id generate
akagent repository <register|list|inspect|update|unregister>
akagent task create ...
akagent task update <task-id> --metadata <key=value>...
akagent task external <create|finish|resource|execution|archive> ...
akagent task checkpoint <write|inspect> ...
akagent task disposition ...
akagent task list ...
akagent task inspect ...
akagent task events <task-id>
akagent task publish ...
akagent task finish ...
akagent task archive ...
akagent task reconcile ...
akagent task resource <create|list|inspect|update|archive> ...
akagent task execution <create|observe|finish|handoff|list|inspect|session|evidence|publish|archive|reconcile> ...
akagent message <send|listen|read|ack> ...
akagent update [--source <path>]
akagent worker inspect
```

These commands record durable facts only.
They never invoke Git, tmux, a provider, a credential resolver, a deployment executable, or a terminal reader.
The independent `message` family sends bounded caller-authored messages to stable inbox addresses, reads or listens in finite batches, and records explicit acknowledgements. Message send retries are idempotent by stable message ID; listen/read never imply acknowledgement. Message content is communication data, not authority or task lifecycle history. A send to a [workflow address on another machine](task-cli.md#another-machine) is stored there, over hc.
Create operations are idempotent for equivalent inputs and return a conflict for different immutable inputs.
The explicit external creation family validates caller ownership and immutable inputs before mutation.
Managed creation commands retain managed provenance, including a normal execution created with `--target external`.
Execution views always include `provenance` (`managed` or `external`); stored records are unchanged, and an absent stored provenance reads as `managed`.
Finishing that execution after the parent task is terminal does not relabel it.

The former launch, attach, stop, deploy, clean, credential, integration, provider orchestration, and transitional `task record` commands are removed.
Recognized removed forms return the structured usage error contract with exit code `2` before opening or mutating the state store.
Migration guidance names only the command family and never echoes sensitive input.

## Checkpoints and dispositions

A checkpoint is a bounded, provider-neutral recovery handoff.
It includes an idempotency key, expected task revision, task kind, completion contract, next action, purpose-tagged context references, resource and session references, verification facts, and uncertain external operations.
Checkpoint writes are revision checked and idempotent.
They do not execute the next action.

A disposition records whether accepted work is `in-flight`, `deferred`, or `terminal`, with a required reason and optional expected revision.
Disposition transitions change records only.
They never alter process, Git, worktree, archive, cleanup, or provider state.
Revision-scoped audit identity prevents an earlier event from satisfying a later repair after an A to B to A transition.

## Inventory

The default list view is `in-flight` and includes accepted unfinished work.
Explicit views include `attention`, `maintenance`, `deferred`, and `history`.
`--all` includes every durable record.
Keyword matching is limited to task titles and task or resource branches.
Repository and worktree filters are exact matches.
Results are deterministic and include a definitive total.
Archive, cleanup state, process absence, and reconciliation never hide accepted unfinished work from the in-flight view.

## Recovery and compatibility

Reconciliation is store-only and offline-safe.
It repairs durable artifacts and preserves caller-submitted observations.
It never launches a process, creates a duplicate task or worktree, inspects a provider file, changes Git, or infers completion.

Legacy manifests, archives, events, credential metadata, recovery debt, and storage schema version `1` remain readable.
Legacy unfinished and stopped work requires explicit store-only adoption or migration.
The migration preserves historical IDs and Git and session facts without implicit reactivation.
Missing processes never reactivate or complete work.

Adding optional observation metadata is compatible.
The optional task `metadata` object is additive: it is absent from tasks without entries. An older binary that rewrites a manifest drops it. See [task metadata](task-cli.md#task-metadata-and-route-facts).
External records use the existing schema-1 readable envelopes and add no host-side effects.
Changing lifecycle meanings or removing record fields requires a later breaking protocol version.

## Output and security

Protocol data and errors are TOON on stdout.
`task list` and `task inspect` also accept `--format json` for compact JSON of the same typed views and `--format human` for terminal presentation. `task events <task-id>` returns only existing event sequence, operation, and observation timestamps; it is read-only and omits event payload details.
JSON is an explicit interchange option and does not change the default protocol.
Structured errors remain TOON even when JSON is requested.
Human task views are an explicitly selected presentation and are not a parsing interface.
Diagnostics are not mixed into protocol output.

Credential values, prompt contents, provider session contents, environment values, terminal output, and secret command arguments never enter records, archives, output, errors, logs, references, or diagnostics.
External URLs and session references are non-secret metadata.
