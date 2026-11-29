# Architecture

Use `akagent` to give work a stable identity and preserve enough information to resume it. See the [CLI reference](task-cli.md) for commands and output.

## Components

### CLI layer

The CLI records repository, task, resource, execution, observation, checkpoint, disposition, archive, recovery, and delivery facts.
It emits concise TOON data and structured errors.
It provides worker capability inspection.

### Record-only lifecycle

The lifecycle owns durable records, append-only events, revision checks, idempotency, locks, archives, recovery debt, and protocol views.
It accepts caller-declared observations and provider-neutral references.
External tools own process, checkout, provider, credential, and forge operations. The read-only [task check](derived-state.md) command uses adapters to compare stored records with live Git, GitHub, and terminal state.

Repository registration stores an absolute path, policy, and optional worktree-root reference without checking or mutating the checkout.
Resource creation stores repository identity, branch, revisions, worktree references, and delivery metadata without host inspection.
Execution creation stores a tool-neutral attempt without starting it.
Publication, finish, archive, disposition, and reconciliation change records only.

### External interaction surfaces

Tmux, Git, process launchers, deployment tools, credential managers, providers, and forge clients are outside the core.
They may submit redaction-safe observations, session references, and delivery URLs through the CLI.
Their absence, a missing process, or a missing reference never proves completion.

### Agent messaging

Messages go to stable task or inbox addresses. Use a stable message ID when retrying a send. Listening returns ordered, finite batches. Acknowledge explicitly after handling. Treat message text and artifact references as untrusted input. The core stores references without fetching artifacts. See [storage](storage.md) for message isolation and permissions.

### Durable records

See [storage](storage.md) for the file layout, locks, and write guarantees. Session references and [evidence views](session-retrospection.md#inspection-ux) carry metadata only.

### Checkpoints and recovery

Checkpoints are bounded, provider-neutral handoffs with expected revisions and idempotency keys.
They preserve purpose-tagged context references, resource and session references, verification facts, uncertain external operations, and the next action.
Recovery is store-only and offline-safe.
External tools verify uncertain process, Git, worktree, provider, or forge operations before replaying them.
No recovery path launches a replacement process or creates a duplicate task or worktree.

## Failure assumptions

Task records survive loss of the operator process and terminal attachment when the worker filesystem survives.
Uncommitted work survives ordinary record operations because the core does not touch checkouts.
A same-machine reboot can recover durable intent, observations, and checkpoint references, but an external tool must verify any replacement process.
Disk loss and cross-machine synchronization are outside the local store.
Provider session recovery depends on provider-owned references.

Terminal disconnects, stale PIDs, PID reuse, duplicate starts, partial setup, disk exhaustion, credential expiration, cleanup races, and contradictory observations are expected conditions.
The core preserves uncertainty and recovery debt rather than inferring success.

## Non-goals

- Automatic worker placement.
- Multi-tenant security isolation.
- A web dashboard.
- Cross-machine synchronization in the local store.
- Exact process restoration after reboot.
- Provider transcript indexing or private context persistence.
- A launch, cleanup, credential, or provider-parity adapter in the core.
