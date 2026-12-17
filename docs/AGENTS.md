# Generic agent guidance

Use `akagent` for durable task, resource, execution, status, checkpoint, recovery, disposition, and delivery records. Use tmux, Git, worktree, provider, credential, and forge tools for their own operations.

## Start or adopt work

Adopt the supplied `AKAGENT_TASK_ID`. Inspect it before editing.

```bash
akagent task inspect "$AKAGENT_TASK_ID"
akagent task resource list "$AKAGENT_TASK_ID"
akagent task execution list "$AKAGENT_TASK_ID"
```

If `AKAGENT_EXECUTION_ID` is supplied, inspect that execution too.
If no task ID is available, record intent without requiring repository or process access:

```bash
akagent task create --title "Describe the work" --task-id work-description
akagent task resource create work-description --resource-id source \
  --repository example-repo --branch agent/work-description \
  --worktree /path/to/worktree
```

Reuse existing tasks, resources, executions, branches, and worktrees. Use the returned IDs in later commands.
Use `task external` only when the caller needs owned provenance and revision-checked completion.

## During work

Publish durable activity when work starts, changes condition, waits, or becomes blocked:

```bash
akagent task publish <task-id> --condition active --activity "implementing change"
akagent task execution publish <task-id> <execution-id> \
  --condition waiting --reason "needs review"
```

Publication is record-only.
Keep activity and reasons concise and never put credentials, sensitive prompt content, or private logs in them.

Record non-secret provider session provenance and the delivery URL through the generic commands:

```bash
akagent task execution session add <task-id> <execution-id> \
  --tool example-tool --session-id <session-id> \
  --reference-path /path/to/session-record
akagent task resource update <task-id> <resource-id> \
  --external-url https://forge.example/pull/123
```

The core stores references without parsing provider files. Use the PR URL as a lookup hint. Run `task check` for PR and check state. Keep delivery state out of resource metadata.

## Recover and finish

After a command may have changed durable state but reports an error, inspect before retrying:

```bash
akagent task inspect <task-id>
akagent task reconcile <task-id>
akagent task execution reconcile <task-id>
```

Reconciliation is offline and store-only.
It preserves uncertainty and never launches a replacement process, mutates Git or worktrees, deletes state, or infers completion.

Record an outcome only when the caller's completion contract is satisfied:

```bash
akagent task finish <task-id> succeeded "Describe the completed result"
akagent task archive <task-id>
```

Use `failed` for an unsuccessful result.
If you began an execution, use `akagent task deliver` instead: finish leaves it open, and archive refuses while your own execution is open. Delivery is final; check the call first with `--dry-run`.
A missing process, checkout, provider session, or credential never proves success.

Removed launch, attach, stop, deployment, cleanup, credential, and `task record` commands return structured usage errors with exit code `2`.
For the full workflow, see [agent-integration.md](agent-integration.md) and [skills/akagent-lifecycle/SKILL.md](skills/akagent-lifecycle/SKILL.md).
