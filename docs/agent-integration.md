# Agent integration guide

Start with the [AGENTS.md template](AGENTS.md). Add the [lifecycle skill](skills/akagent-lifecycle/SKILL.md) when the agent supports skills. See the [quick start](quick-start.md) for installation and the [CLI reference](task-cli.md) for syntax.

A task records intent. Its resources describe repositories, branches, revisions, worktrees, and delivery links. Its executions identify attempts and their session references. External tools run processes and perform checkout, credential, provider, and forge operations. They can submit redacted facts later if the agent goes offline.

## Progressive workflow

### 1. Adopt or bootstrap

When `AKAGENT_TASK_ID` is supplied, inspect and adopt it instead of creating a duplicate:

```bash
akagent task inspect "$AKAGENT_TASK_ID"
akagent task resource list "$AKAGENT_TASK_ID"
akagent task execution list "$AKAGENT_TASK_ID"
```

When no task exists, record intent and declared facts:

```bash
akagent task create --title "Describe the work" --task-id work-description
akagent task resource create work-description --resource-id source \
  --repository example-repo --branch agent/work-description \
  --worktree /path/to/worktree
```

The commands do not inspect or mutate the checkout.
Use returned IDs rather than guessing identifiers.

### 2. Record an execution

Create an execution when an external tool needs explicit identity:

```bash
akagent task execution create <task-id> \
  --execution-id example-execution --target external \
  --command /path/to/tool --resource source
```

`--target external` sets metadata on the managed attempt. Use `task external` for caller-owned provenance and revision-checked completion. The external tool starts the process and reports observations separately.

### 3. Publish status

```bash
akagent task publish <task-id> --condition active --activity "implementing change"
akagent task execution publish <task-id> <execution-id> \
  --condition waiting --reason "needs review"
```

Publication changes durable records only.
Use `active`, `waiting`, `blocked`, `failed`, and `none` as appropriate.
Never place credentials, private prompts, or sensitive logs in activity, reasons, metadata, URLs, or references.

### 4. Record session and delivery metadata

```bash
akagent task execution session add <task-id> <execution-id> \
  --tool example-tool --session-id <session-id> \
  --reference-path /path/to/session-record
akagent task resource update <task-id> <resource-id> \
  --external-url https://forge.example/pull/123
```

The core stores references but never opens provider files or operates a forge.
Record the PR URL as a hint only; `task check` derives PR and check state, so do not record delivery state as metadata.
Use external forge tooling for delivery.

### 5. Recover safely

After a possibly mutating failure, inspect and reconcile before retrying:

```bash
akagent task inspect <task-id>
akagent task reconcile <task-id>
akagent task execution reconcile <task-id>
akagent task inspect <task-id>
```

Reconciliation is offline and store-only.
It preserves missing, stale, unavailable, and contradictory observations.
It never launches a replacement process, changes Git or worktrees, deletes state, or infers completion.

### 6. Finish and archive

```bash
akagent task finish <task-id> succeeded "Describe the completed result"
akagent task archive <task-id>
```

Use `failed` when work did not complete successfully.
If you began an execution, use `akagent task deliver` instead: finish leaves it open, and archive refuses while your own execution is open.
A missing process, checkout, provider session, or credential never proves success.

## Integration rules

Keep lifecycle state in `akagent`, not in terminal scrollback or a shared text board.
Use TOON stdout as the protocol boundary.
Treat structured errors as recovery guidance.
Prefer idempotent commands and stable IDs.

Worker protocol version `2` reports declarative capabilities.
Storage schema version `1` and legacy records remain readable.

Launch, attach, stop, deployment, cleanup, credential, integration, provider orchestration, and transitional `task record` commands are removed.
They return structured usage errors with exit code `2` before store access.
