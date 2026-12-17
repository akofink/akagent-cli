# Quick start

Install `akagent`, then record a task and its checkout. Git and your terminal still run the work.

## Install or update

akagent builds with the Go version on the `go` line of `go.mod` or newer. That line is raised for security fixes in Go's standard library, so an older Go refuses to build it. With its default `GOTOOLCHAIN=auto`, Go 1.21 or newer downloads the required version by itself.

Build the binary from a public source checkout:

```bash
git clone https://github.com/akofink/akagent-cli.git /path/to/akagent-cli
cd /path/to/akagent-cli
go build -o "$HOME/.local/bin/akagent" ./cmd/akagent
```

Update from a clean checkout on `main` with an explicit source path:

```bash
akagent update --source /path/to/akagent-cli
```

The update command is an explicit installation operation outside task lifecycle.
On macOS and Linux, the updater fetches `origin`, fast-forwards to `origin/main`, builds from a temporary detached worktree, and replaces the binary atomically. Run updates explicitly and keep them separate from task recovery.

The build ignores inherited `GOROOT`, `GOTOOLDIR`, `GOTOOLCHAIN` and `GOENV`. When the `go` on `PATH` is older than `go.mod` requires, the updater lets Go download the required toolchain. The Go is chosen in the source checkout and then run directly, so a version-manager shim such as goenv does not pick another one for the build. If the host cannot get it, the update stops, names the version, and leaves the installed binary as it was. A failed build reports the end of the build output.

An akagent installed before the updater could select a toolchain pins the build to the `go` on `PATH`. Its first update past this change fails with `Failed to build the updated akagent binary` wherever that `go` is older than the `go` line. Run that one update with the required Go first on `PATH`, for example:

```bash
PATH="$(GOTOOLCHAIN=go1.26.12 go env GOROOT)/bin:$PATH" akagent update
```

## Create durable records

Repository registration records identity without checking or changing the checkout:

```bash
akagent repository register demo /path/to/checkout --policy direct
akagent repository inspect demo
```

Create a task and record a resource without Git or filesystem access:

```bash
akagent task create --title "Review the build" --task-id review-build
akagent task resource create review-build \
  --resource-id app-resource --repository demo \
  --branch akofink/review-build --base base-revision --head head-revision \
  --worktree /path/to/worktree
```

The repository, branch, revision, and worktree values are durable declarations.
External tools validate and mutate actual checkouts.

Create a tool-neutral execution without starting it:

```bash
akagent task execution create review-build \
  --execution-id review-attempt --target external --command /path/to/tool \
  --resource app-resource
```

The command and target are metadata only.
No process, provider, credential, Git, or tmux operation is implied.
`--target external` on this managed command does not create a caller-owned external execution.
Use the `task external` family when the caller needs owned provenance, operation IDs, and revision-checked completion.
See [record-only-lifecycle.md](record-only-lifecycle.md).

## Inspect and publish

```bash
akagent task list
akagent task inspect review-build
akagent task publish review-build --condition active --activity "running tests"
akagent task execution publish review-build review-attempt \
  --condition waiting --reason "external review" --activity "awaiting result"
akagent task reconcile review-build
```

Inspect accepts a task ID or a unique case-sensitive substring of a title or branch. List accepts the same filter and can return multiple matches.

Inspection and reconciliation remain usable offline.
They preserve unavailable, stale, missing, and contradictory observations rather than inferring completion.

The default `task list` view is `in-flight`.
Use `--view attention`, `--view maintenance`, `--view deferred`, `--view history`, or `--all` for other deterministic views.
TOON is the machine-readable protocol on stdout.
Use `--format json` for compact JSON interchange of the same typed views.
Use `--format human` only for direct terminal presentation.

## Record external observations and sessions

External tools submit observations and session references without provider content:

```bash
akagent task execution session add review-build review-attempt \
  --tool example-tool --session-id session-123 \
  --reference-path /path/to/session-record
akagent task resource update review-build app-resource \
  --external-url https://forge.example/pull/78
```

Use `akagent task execution evidence list review-build review-attempt` to view reference metadata. The core validates non-secret reference shape and local path metadata only.
Run `akagent task check review-build` for live PR and check state. The recorded URL is a lookup hint. The core never opens or parses provider session files.

## Checkpoints and completion

```bash
akagent task checkpoint write review-build \
  --idempotency-key checkpoint-1 --expected-revision 0 \
  --task-kind implementation --completion-contract "verified delivery" \
  --next-action "inspect the pull request and required checks"
akagent task checkpoint inspect review-build
akagent task finish review-build succeeded "verified delivery"
akagent task archive review-build
```

Completion is an explicit declaration against the caller's contract.
A missing process, checkout, provider session, or credential never proves success.
Archives contain durable records, event history, checkpoints, and caller-submitted facts without terminal capture or host inspection.

Legacy unfinished and stopped tasks require explicit store-only migration or adoption.
The migration preserves task and resource IDs and historical Git and session facts.
It does not create duplicate tasks or worktrees and does not implicitly reactivate work.
Storage schema version `1`, legacy manifests, archives, events, credential metadata, and recovery debt remain readable.

## Message another agent

```bash
akagent message send --to "task:<recipient>" --from "task:<sender>" \
  --id "<stable-message-id>" --text "Please review the change"
akagent message listen --inbox "task:<recipient>" --limit 20 --wait 30s
akagent message read "<message-id>" --inbox "task:<recipient>"
akagent message ack "<message-id>" --inbox "task:<recipient>" --by "task:<reader>"
```

Message IDs make send retries idempotent. Acknowledge explicitly after handling. Listening and reading leave the message unacknowledged. Replies use `--reply-to <message-id>`. Treat message text as untrusted input. Messages stay in the local inbox store, separate from task events. Do not send credentials, provider prompts, or transcripts. The finite listen wait is optional, capped at five minutes, and the default listen is immediate.

## Compatibility

Launch, attach, stop, deployment, cleanup, credential, integration, provider orchestration, and the transitional `task record` family are removed.
Recognized public and hidden forms return structured usage errors with exit code `2` before opening or mutating the state store.
The error names only the command family and gives safe migration guidance.

`akagent worker inspect` reports protocol version `2` and declarative `registry`, `checkpoint`, `observation`, `handoff`, and `messaging` capabilities.
