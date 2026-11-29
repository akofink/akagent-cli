# akagent

`akagent` keeps a local record of a coding task, its checkouts and attempts, and the information needed to resume or verify delivery. Agents can use it directly without a daemon or parent orchestrator. Git, terminal tools, and providers still run the work.

The installed binary is `akagent`. You can set `aka` as a shell alias.

- [Install and record your first task](docs/quick-start.md)
- [Add akagent to an agent workflow](docs/agent-integration.md)
- [Use the operator inbox](docs/operator.md)
- [Look up commands and output formats](docs/task-cli.md)
- [Browse the documentation](docs/README.md)

```bash
akagent task create --title "Review the build" --task-id review-build
akagent task inspect review-build
```

Use `akagent` for command help and `akagent worker inspect` for protocol capabilities. Stdout defaults to TOON, including structured errors. Task list and inspect offer `--format json` for interchange and `--format human` for terminal reading. See the [TOON contract](docs/toon.md) for the pinned specification and fixtures.
