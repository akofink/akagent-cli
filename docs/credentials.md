# Credential metadata boundary

Use external tools to check, inject, rotate, or clean up credentials. Submit only redacted observations or recovery debt to the CLI.

Existing task, resource, execution, and archive records can include historical credential IDs, source references, requirements, warnings, and cleanup debt. Inspection and migration preserve this metadata without resolving values. Recovery and maintenance views can still show it. Storage schema `1` remains readable.

Use explicit store-only migration or adoption for unfinished or stopped legacy work. Missing credentials or processes never establish completion or reactivate work.

## Removed commands

The former credential command family, including list, inspect, doctor, and clean, is removed.
Each recognized command returns the structured usage error contract with exit code `2` before opening or mutating the state store.
The error names only the `credential` command family and provides safe migration guidance.

## Security contract

Credential values must not appear in TOON output, errors, logs, events, prompts, process arguments, session references, or diagnostics.
Provider files and terminal content remain outside the core and are never opened by record inspection, archive, reconciliation, or migration.
