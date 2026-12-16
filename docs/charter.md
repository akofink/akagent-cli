# Durable registry charter

The CLI and its typed schemas define the stable interface. Use it for task, resource, and execution records. External tools own operational side effects.

## Shipped boundary

| Surface | Boundary |
| --- | --- |
| Task, resource, execution, repository, event, archive, checkpoint, disposition, observation, recovery, and delivery records | Retained in the core |
| Provider-neutral session references and metadata-only evidence | Retained in the core; provider interpretation stays external |
| Inspection, list, publication, finish, archive, reconciliation, and migration | Record-only and offline-safe |
| Git, worktree, process, tmux, provider, credential, deployment, cleanup, and forge side effects | External tools and skills |
| `task cleanup` steps | The one side effect the core performs: caller-registered commands or guarded `SIGTERM`s, run at `task deliver`, `task finish`, or `task cleanup run`, plus a read-only listing of processes holding the task's worktrees |
| Launch, attach, stop, deploy, clean, credential, integration, provider orchestration, and `task record` command families | Removed; structured usage refusal before store access |
| Worker inspection | Retained declarative protocol version `2` and capabilities |

The CLI never treats a missing process, terminal, checkout, provider session, credential, or network as proof of completion.
Legacy manifests, archives, event histories, credential metadata, and storage schema version `1` remain readable.

## Ownership rules

- The protocol owns IDs, records, transitions, conditions, observations, recovery debt, references, archives, and structured errors.
- The store owns restrictive paths, envelopes, atomic manifest replacement, append-only events, locks, archives, and store recovery.
- External tools and skills own host observations, process lifecycle, Git and worktree operations, credentials, provider interpretation, cleanup, and delivery.
- The core accepts redaction-safe caller facts and preserves uncertainty without inferring success.
- Task metadata, including `route.*` model-routing facts, is stored and shown without interpretation.
- Credential values, prompt content, provider session content, terminal output, and secret arguments never enter records, output, logs, or diagnostics.

## Recovery and compatibility

Record creation precedes any external side effect when a workflow uses one.
The core itself performs no side effect beyond registered `task cleanup` steps and no recovery replay.
Checkpoints use expected revisions and idempotency keys.
Dispositions are record-only and revision-scoped.
Legacy unfinished and stopped work requires explicit store-only adoption or migration.
Recovery never creates duplicate tasks, resources, executions, branches, or worktrees.

Manifest replacement and audit append are separate writes.
The durability claim is bounded and does not promise crash-atomicity across both files.

Optional observation metadata may be added compatibly, while lifecycle meaning or record-field removal requires a later protocol version.

## Verification gates

The boundary is verified by offline core tests, subprocess canaries for Git, tmux, providers, Pi, and deployment tools, concurrency and race tests, protocol output tests, legacy readability tests, and structured refusal tests.

Before installed-binary changes, verify the integrated CLI, lifecycle skill, repository instructions, and active-agent workflow against `main`.
