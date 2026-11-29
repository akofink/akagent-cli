# Work inventory

Run `akagent task list` to see unfinished commitments, including those with no running process.

## Disposition

| Disposition | Meaning |
| --- | --- |
| `in-flight` | Accepted, unfinished work |
| `deferred` | Intentionally paused, hidden from the default view |
| `terminal` | Complete or explicitly closed |

Disposition is record-only metadata.
`akagent task disposition <task-id> <in-flight|deferred|terminal> --reason <reason>` changes neither a process, a terminal, a Git worktree, nor archive or cleanup state.
The reason is required for auditability.
Use `--expected-revision <revision>` for a compare-and-set transition when multiple writers may update the same task.
The transition is idempotent when disposition and reason already match.
A normal `task finish` records a terminal disposition so completed work cannot remain in-flight accidentally.

The command returns a conflict rather than overwriting a newer disposition when the expected revision does not match.
Disposition audit events carry the resulting disposition revision, and retries repair a missing event only for that exact revision while the task lock prevents duplicate repairs.
The revision starts at zero for legacy records and increments only when an explicit disposition or reason changes.

Legacy records without disposition remain readable.
A legacy task is inferred as `terminal` only when it has an explicit finished outcome.
All other legacy records are conservatively treated as `in-flight`, including waiting, blocked, interrupted, and stopped records without a completion outcome.

## Inventory views

`akagent task list` defaults to the `in-flight` view.
`--all` retains the compatibility behavior of including every record.
Choose another view with `akagent task list --view <view>`.

| View | Includes |
| --- | --- |
| `in-flight` | Unfinished work, including waiting and blocked tasks |
| `attention` | In-flight work with a condition, stale or unknown observation, or recovery debt that needs attention |
| `maintenance` | Cleanup, archive, recovery, or resource debt in any disposition |
| `deferred` | Explicitly deferred work |
| `history` | Terminal work, including legacy records with an explicit finished outcome |

Finished work with `archive_state: complete` is history, even when leftover create-time `in-flight` disposition remains.
Explicit `deferred` disposition is preserved.
Terminal cleanup debt is shown by `maintenance` and is not included in the in-flight view or the default inventory.
The views are read-only sweeps.
Age, process absence, archive state, cleanup state, and reconciliation never implicitly transition a task to terminal.

All list output remains deterministic TOON by default.
`--format json` emits compact JSON of the same typed views.
`--format human` remains available for direct terminal presentation.
