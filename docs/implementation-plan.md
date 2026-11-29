# Implementation plan

See the [roadmap](roadmap.md) for shipped capabilities and priorities. The near-term focus is compatibility and workflow clarity. The [architecture](architecture.md) defines which operations belong in the CLI.

Recovery operates offline on stored records. Use explicit store-only adoption or migration for unfinished and stopped legacy records. Keep an uncertain external operation as recovery debt until an external tool verifies it. See the [lifecycle contract](record-only-lifecycle.md) for compatibility and [storage](storage.md) for write guarantees.

## Verification

Run the following before delivery:

```bash
go test ./...
go test -race ./...
go vet ./...
git diff --check
git diff --stat
```

Review the final diff for credential values, provider content, process arguments, implicit host inspection, and accidental command-family compatibility.
Do not install the binary until the integrated CLI, skills, and active-agent compatibility gate is complete on `main`.
