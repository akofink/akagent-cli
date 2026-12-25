# Agent guidance

## Start work

- Read the assigned GitHub issue and `docs/handoff.md`. Load `developing-akagent` for issue delivery and protocol checks.
- Create one dedicated branch and worktree from current `origin/main`. Leave the primary `main` checkout for integration.
- Keep to the assigned scope and files. Leave another issue's integration surface to its owner.

## Preserve the CLI contract

- The binary is `akagent`. `aka` is an optional shell alias.
- Keep the CLI protocol stable. Emit concise TOON data and structured errors on stdout. Send opt-in diagnostics to stderr and keep progress out of protocol output.
- Keep credential values out of output, errors, logs, fixtures, process arguments, and commits.
- Use the record-only lifecycle for task, resource, execution, checkpoint, disposition, publication, completion, archive, and recovery facts.
- Let external tools own tmux, Git, worktrees, providers, credentials, and forge operations. Record redaction-safe observations and keep inspection and recovery usable without those tools.
- Require a demonstrated need before adding remote execution, containers, a daemon, or a central store.
- After a possible partial mutation, inspect the task and reconcile before retrying. Never launch a replacement or infer completion from a missing process.

## Verify and deliver

- Run `scripts/check` before delivering. It runs everything the Check and Coverage workflows gate on; `scripts/check <name>...` runs a subset while you work. The tracked pre-push hook in `.githooks` runs it on each pushed commit; do not bypass it.
- For explicitly requested issue delivery, you may create the issue, push the branch, wait for its `test` check to pass on the pushed commit, and merge it to `main` after the checks pass locally. Open a PR only if asked. Fast-forward when possible. Stop on divergence or conflict. Higher-level safety rules apply.
- The maintainer's personal-machine and personal cloud agents need no request to deliver changes here, including `akagent-cli` improvements found necessary during other work: use a task worktree and branch, with no PR: rebase on `main`, verify, push the task branch, wait for its `test` check to pass, fast-forward `origin/main` to that commit, then remove the task worktree and delete the local and remote task branch without asking. Verify before pushing, stop and report on failure, and observe restart boundaries.
- Use one signed Conventional Commit and include `Fixes #<issue>` when delivering a GitHub issue.
- Install only after verifying the integrated CLI, lifecycle skill, and active-agent compatibility on `main`.

## Cloud session start

In a cloud session (`CLAUDE_CODE_REMOTE=true` or `CODEX_ENVIRONMENT_ID` set), before other work bring the attached checkouts up to date and run the cloud setup, then read `agents/global-personal.md` in the notes checkout. This block is self-contained on purpose so a stale checkout can bootstrap itself; keep it stable.

```sh
for r in /workspace/*/ /home/user/*/; do [ -e "$r/.git" ] && [ -z "$(git -C "$r" status --porcelain)" ] && git -C "$r" fetch -q origin main && git -C "$r" merge -q --ff-only origin/main; done
bash "$(ls -d /workspace/dots /home/user/dots 2>/dev/null | head -1)/bin/cloud-session-setup.sh"
```
