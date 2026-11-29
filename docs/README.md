# akagent documentation

Use `akagent` to keep a local record of work so you can inspect it, resume it, or verify delivery after a disconnect.

| I want to… | Read |
| --- | --- |
| Install the CLI and record a task | [Quick start](quick-start.md) |
| Add the workflow to an agent | [Agent integration](agent-integration.md), [AGENTS.md template](AGENTS.md), [Lifecycle skill](skills/akagent-lifecycle/SKILL.md) |
| Ask for a decision or answer an agent | [Operator inbox](operator.md) |
| See which tasks need attention | [Work inventory](work-inventory.md) |
| Compare records with live state | [Live checks](derived-state.md) |
| Resume after a disconnect | [Recovery checkpoints](recovery-checkpoints.md) |
| Look up syntax or output | [Task CLI](task-cli.md), [TOON output](toon.md) |
| Understand the record model and design | [Architecture](architecture.md), [Protocol](protocol.md), [Task lifecycle](record-only-lifecycle.md), [Storage](storage.md), [Credentials](credentials.md), [Charter](charter.md), [Technology evaluation](technology.md), [Session retrospection](session-retrospection.md) |
| Find project priorities and contributor checks | [Roadmap](roadmap.md), [Implementation plan](implementation-plan.md), [Current handoff](handoff.md) |

## Preview the documentation site

The site is built with [MkDocs](https://www.mkdocs.org/) from the existing Markdown files in this directory.
Install MkDocs in a virtual environment, then run the following commands from the repository root:

```bash
python3 -m venv .venv-docs
. .venv-docs/bin/activate
python -m pip install mkdocs==1.6.1
mkdocs serve
```

Open the local URL printed by `mkdocs serve` to preview changes.
Build the same site artifact used by CI with:

```bash
mkdocs build --strict --site-dir _site
```

The generated `_site/` directory is disposable and should not be committed.
