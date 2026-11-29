# Current handoff

See the [roadmap](roadmap.md) for shipped features and next priorities.

1. If `AKAGENT_TASK_ID` is set, inspect and adopt it before editing. Otherwise, record task intent and the resources you need.
2. Create an execution when a tool needs its own identity. Use [caller-owned records](record-only-lifecycle.md#explicit-external-record-contract) when you need operation IDs and revision-checked completion. A managed execution with `--target external` is still managed.
3. Publish conditions and activity. Record non-secret session references and delivery URLs. Use [live checks](derived-state.md) to observe Git, GitHub, and terminal state.
4. If a write may have partially failed, inspect and reconcile before retrying. To close a managed execution, pass its displayed revision to `task execution finish`, including `0` when shown. You can do this before or after its task is terminal. Reconcile never infers completion.
5. Verify the caller's completion contract, then finish and archive. See the [lifecycle contract](record-only-lifecycle.md) for recovery and legacy compatibility.

## Verification and compatibility gate

Run:

```bash
go test ./...
go test -race ./...
go vet ./...
git diff --check
```
Do not install the binary until the integrated CLI, lifecycle skill, repository instructions, and active-agent workflow are verified against `main`.
