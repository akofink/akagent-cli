# Technology evaluation

The CLI uses Go for a fast single executable, typed records, concurrency, and black-box tests. Development targets Linux and macOS, with Linux as the primary worker platform.

The implementation needs safe file permissions, locking, atomic replacement, concurrent queries, versioned schemas, and conforming TOON with low runtime and token overhead. Tests cover failures and idempotency. Correctness and recovery take priority over initial implementation speed.

## Implementation boundaries

- Use typed internal values. Keep TOON as the output and interchange format.
- Keep records in worker-local files with locks and atomic replacement. Use local function calls in the core.
- Let external tools execute host-side commands.

## Validation status and remaining work

- TOON 4.1 output is validated against official fixtures and representative token measurements.
- Record-only task identity, observations, archives, checkpoints, dispositions, and inventory have focused tests.
- Concurrent state publication and inspection use per-task locks and race-enabled tests.
- Atomic manifest replacement and recoverable event recording have focused tests.
- Credential metadata remains readable without resolving or printing values.
- Subprocess canaries verify retained commands do not invoke Git, tmux, Pi, providers, or deployment tools.
- Cross-compilation remains outside the supported CLI contract.
