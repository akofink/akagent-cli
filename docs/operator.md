# Operator inbox

The operator inbox is a per-machine channel for agents to ask the operator for attention in a standard, rankable form.
It is a thin layer over the [message store](task-cli.md#agent-messaging): an ask is an ordinary message addressed to a reserved address, and an answer is an ordinary reply.
The core message store has no operator-specific behavior.

## Kill switch

The whole feature can be turned off without a rebuild and without touching any other command.
Either of these disables it:

- Set the environment variable `AKAGENT_OPERATOR=off` (also `0`, `false`, `no`, or `disabled`).
- Create an empty marker file named `operator.disabled` in the akagent state root (`$XDG_STATE_HOME/akagent`, default `~/.local/state/akagent`).

```bash
touch "${XDG_STATE_HOME:-$HOME/.local/state}/akagent/operator.disabled"   # off
rm "${XDG_STATE_HOME:-$HOME/.local/state}/akagent/operator.disabled"      # on again
```

While disabled, every `akagent operator ask|list|answer|ack-fyi` (and bare `akagent operator`) exits with code `1` and this structured error, before any flag parsing and with no message-store read or write (the state root is not even created):

```text
error:
  category: disabled
  message: "The operator inbox is disabled: environment AKAGENT_OPERATOR=off"
  retryable: false
  recovery: "Fall back to your normal escalation path: report_up to your parent or orchestrator, or ask in your own pane. ..."
```

Agents seeing `disabled` must use their normal escalation path instead.
`akagent operator status` is the only subcommand that still runs; it reports `enabled`, the `reason`, the marker path, the operator address, and whether the current environment looks like a dispatched agent.
An unreadable marker path fails closed (disabled).
`akagent message`, `task`, `repository`, and `worker` commands never consult the switch; tests assert their output is identical with it on and off.

## Address and ids

The operator address is `operator:<sanitized short hostname>`, for example `operator:akwin`.
Agents never guess it: `akagent operator ask` fills it in.
Nothing in the store reserves the address, so the inbox is advisory.
Ask ids are global: `ask-<sender>-<dedupe-key-or-uuid>` with the sender's address characters outside `A-Za-z0-9._+-` replaced by `-`.
The answer is `ans-<ask-id>` and an expiry reply is `exp-<ask-id>`, both sent to the asker with `--reply-to <ask-id>`.

## Commands

```text
akagent operator ask --from <addr> --type <confirm|poll|multi|text|provide|ack> --title <title>
    [--kind decision|approval|blocked|fyi|review] [--urgency now|high|normal|low] [--blocking]
    [--option key=label]... [--recommended key[,key]] [--min n] [--max n] [--task <id>]
    [--expires <absolute RFC3339>] [--default <key|none>] [--dedupe <key>] [--detail <text>]
    [--artifact <ref>] [--id <ask-id>] [--format toon|json]
akagent operator list [--format toon|json]        # also what bare `akagent operator` and --once do
akagent operator answer <ask-id> (--choice <key> | --choices <k,k> | --text <answer>) [--note <note>]
akagent operator ack-fyi [--sender <addr>]
akagent operator status
```

### Envelope

`--text` carries `akagent.ask/v1 {json}` and `--artifact` carries one reference.
Types: `confirm` (two options, default `y`/`n`), `poll` (2 to 9 options), `multi` (1 to 9 options, optional `min`/`max`), `text`, `provide` (the operator supplies a value or instruction), and `ack` (a notice needing no answer, never blocking).
Limits: at most 9 options, detail up to 1 KB, whole envelope under 8 KB, title up to 200 characters.
`recommended` and `default` must be option keys; the sender, not the operator tooling, applies `default` when an ask expires.

### Deterministic envelopes

`--expires` must be an absolute RFC3339 time with a zone offset; it is normalized to UTC.
Relative values (`2h`, `in 2h`, `now`) and zoneless times are rejected with a usage error because they would change between retries and turn an idempotent resend into a store conflict.
The envelope contains no wall-clock field.
Retrying an ask with the same dedupe key (or `--id`) returns `status: already_open` (or `already_closed` once answered) instead of an error; a new ask after the old one closed needs a new key.

### Limits

Each sender may have 5 open asks.
The 6th is refused with category `ask_cap_reached`, naming the cap and the open ids; the agent should not retry but wait, merge questions, or use its normal escalation path.
There is no global rejecting cap and no rate limit, because refusing asks can stall agents.
The message store lists only the oldest 100 pending messages, so `list` shows a `notice` from 81 pending and a `banner` ("showing oldest 100 of N") above 100, and it expires stale asks as it reads.
The per-sender cap is counted within that same 100-message view.

### List

`list` is ranked by blocking first, then urgency (`now`, `high`, `normal`, `low`), then oldest, then id.
Counts come first (`open`, `blocking`, `fyi`, `malformed`, `expired`, `total_pending`), then the ask table.
Titles and other untrusted fields have control, escape, and invisible formatting characters replaced with `?` and are length capped.
Messages with a missing or invalid envelope are still listed, marked `malformed`, with the raw text neutralized, so no ask is silently lost.

### Answer

`answer` sends `akagent.answer/v1 {"ask":...,"choice"|"choices"|"text":...,"note":...}` from the operator address to the asker with `--reply-to <ask-id>` and id `ans-<ask-id>`, then acknowledges the ask.
The choice must match the ask type and option keys.
Agents should accept an answer only when it is a `--reply-to` reply to their own ask id.
`answer` and `ack-fyi` refuse to run when launch markers of a dispatched agent are present (`AKAGENT_TASK_ID`, `AKAGENT_EXECUTION_ID`, or `AGENT_INBOX_MODE=unattended`), with category `refused`.
This is a guard rail against accidents, not security: message senders and acknowledgers are caller-asserted, and any process can unset the markers.
There is no signing or verification in this version.
The operator can run from an agent pane with `env -u AKAGENT_TASK_ID -u AKAGENT_EXECUTION_ID akagent operator answer ...`.

### Expiry

When `list`, `answer`, or any other operator command reads an expired ask, it sends an expired reply to the asker (`{"ask":...,"expired":true,"default":"<key>"}`, with `default` when the ask carried one) and acknowledges the ask.
A blocking ask, or one with a default, always gets that reply; a plain fyi expires silently after the ack.

### Secrets

Secret asks and answers are refused with category `secret_refused`.
`ask --secret` is rejected, and `answer` refuses an ask whose envelope is flagged `secret`.
The recovery text sends the operator to the credential path: provision the credential out of band in the owning tool's credential store or environment, and ask only for confirmation that it is in place.
Never type a credential into an ask or answer.

## Reuse by a terminal UI

The logic lives in `internal/operator` (`Service.Ask`, `List`, `Answer`, `AckFYI`, `Rank`, `Neutralize`, `CheckSwitch`, `AgentEnvironment`) and takes a store and a clock, so a later TUI calls the same functions as the CLI.
