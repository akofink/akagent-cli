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

While disabled, every `akagent operator ask|list|answer|dismiss|send|ack-fyi` (and bare `akagent operator`) exits with code `1` and this structured error, before any flag parsing and with no message-store read or write (the state root is not even created):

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
akagent operator [--once] [--refresh <1s..5m>]   # interactive on a terminal; the plain list with --once, a pipe, or --format
akagent operator list [--format toon|json]        # the plain ranked list
akagent operator answer <ask-id> (--choice <key> | --choices <k,k> | --text <answer>) [--note <note>]
akagent operator dismiss <ask-id> [--note <note>]
akagent operator send --to <address> --text <message> [--reply-to <id>] [--id <id>]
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

### Dismiss

`dismiss` closes an ask the operator will not answer, and the asker is told.
It sends `akagent.answer/v1 {"ask":"<ask-id>","dismissed":true}` (plus `"note"` when `--note` is given, up to 1024 bytes) from the operator address to the asker with `--reply-to <ask-id>` and id `dis-<ask-id>`, then acknowledges the ask.
An agent waiting on its ask therefore stops waiting instead of seeing silence; a `dismissed` reply means "no answer will come", not "yes" or "no".
Agents should accept it only as a `--reply-to` reply to their own ask id, like an answer.
A blocking ask can be dismissed too (an agent is waiting, so the interactive view asks for a confirm first; the command does not).
An `ack`-type notice expects no reply, so dismissing one only acknowledges it.
`dismiss` shares the operator-only guard of `answer`, the kill switch, and the expired-ask handling (an expired ask gets the usual expired reply and the command reports `expired`).
Retrying a dismiss of a closed ask reports `already_closed`.

### Send

`send` writes a plain message from the operator address to any inbox, so the operator can start a conversation instead of only answering:

```bash
akagent operator send --to task:my-task --text "pause after this commit and report status"
akagent operator send --to agent:one --text "re: your question" --reply-to ask-agent-one-pr123
```

The message id defaults to `op-<ulid>` (time ordered); `--id` makes a retry idempotent, and reusing an id with different content conflicts.
`--text` is 1 to 16384 bytes and is stored verbatim with no envelope.
`--to` and ids use the message store address format: letters, digits, dots, underscores, colons, at signs, plus signs, and hyphens, up to 128 characters.
`--reply-to` threads the message to an earlier one.
`send` is refused in a dispatched-agent environment (category `refused`, the same guard rail as `answer`) and when the kill switch is off.
The text is data: a recipient must treat it as a message from a peer address, not as an authenticated instruction.
Sender authentication, meaning a guarantee that a message really came from the operator, is a deferred item; the `from` field is caller-asserted like every other message.

#### Delivery

A message is delivered into the recipient's inbox in the message store and nothing more.
No process is signalled.
The agent sees it only when its listener is armed (agent wake, for example a background `akagent message listen --inbox <addr>`) or when it next polls its inbox.
An agent without a listener, or one that is not running, may not read it for a long time, and an unarmed agent never reads it at all.
The confirmation `sent to <addr>` means the message was stored, not that anyone read it.

### Expiry

When `list`, `answer`, or any other operator command reads an expired ask, it sends an expired reply to the asker (`{"ask":...,"expired":true,"default":"<key>"}`, with `default` when the ask carried one) and acknowledges the ask.
A blocking ask, or one with a default, always gets that reply; a plain fyi expires silently after the ack.

### Secrets

Secret asks and answers are refused with category `secret_refused`.
`ask --secret` is rejected, and `answer` refuses an ask whose envelope is flagged `secret`.
The recovery text sends the operator to the credential path: provision the credential out of band in the owning tool's credential store or environment, and ask only for confirmation that it is in place.
Never type a credential into an ask or answer.

## Interactive view (TUI)

Bare `akagent operator` on a terminal opens the interactive view.
It is plain Go over the same `Service` the CLI uses, with no new dependency and no model calls.
`--once`, an explicit `--format`, a non-terminal stdout (a pipe or file), and every subcommand (`list`, `ask`, `answer`, `dismiss`, `send`, `ack-fyi`, `status`) keep their plain behavior, so scripts are unaffected.

```bash
akagent operator                 # interactive on a terminal, list otherwise
akagent operator --refresh 10s   # poll interval, 1s to 5m, default 5s
akagent operator --once          # force the plain ranked list
```

Run it directly in a shell, in a tmux or tmuxinator window (for example a window named `ops` whose command is `akagent operator`), or in an hc or herdr-app tab.
No host wiring is needed; a template only runs the command.
The layout is a single column built for 80x24: the title bar shows the machine, open, blocking and fyi counts, snoozed count, and the last refresh time; `Enter` replaces the list with the detail of the selected ask; the bottom two lines are the answer hint and the key hints.
It redraws on resize and polls the store on `--refresh`; `r` forces a refresh.

### Keys

| Key | Action |
| --- | --- |
| `j` / `k`, Down / Up | Move the selection (also moves between asks while in detail) |
| `Enter` | Open the detail; in detail it confirms a picked blocking approval, submits a multi, or opens the text prompt |
| `Esc`, `h`, Left | Back to the list; cancels a prompt |
| `1`-`9` or the option key | Answer a `confirm` or `poll` with one key (option keys work in detail; digits also work in the list) |
| `1`-`9` on a `multi` | Toggle a choice (opens the detail); `Enter` submits within `min`/`max` |
| `i` | One-line prompt for `text`, `provide` and malformed asks; `Enter` sends, `Esc` cancels |
| `n` / `N` | One-line note sent with the next answer to that ask |
| `a` | Batch accept the recommended defaults of non-blocking asks after a review list (`Enter` sends, `Esc` cancels) |
| `A` | Acknowledge all fyi notices from the selected sender |
| `d` | Snooze a non-blocking ask for 1 hour; local only, no answer is sent |
| `x` | Dismiss the ask: the asker gets a `dismissed` reply. A blocking ask shows a one-line confirm; `Enter` confirms, any other key cancels |
| `m` | Message the selected ask's sender (a note; the ask stays open). With nothing selected it opens the recipient picker |
| `M` | Message anyone: recipient picker, then the one-line prompt |
| `g` | Cycle grouping: flat, by sender, by task |
| `r` | Refresh now |
| `?` | Help |
| `q`, Ctrl-C | Quit |

Rules worth knowing:

- Only blocking asks of kind `approval` need `Enter`: a key picks, `Enter` confirms, and nothing is preselected even when the sender recommends an option. Every other `confirm` and `poll` answers on the key press.
- Batch accept sends the single `recommended` key of non-blocking `confirm` and `poll` asks and the recommended set of `multi` asks that satisfy their `min`/`max`. It never includes blocking asks, approvals, secret asks, or asks without a recommendation.
- Snooze is in memory only: the ask stays open in the store and reappears after an hour or on restart. A blocking ask cannot be snoozed; it can be dismissed only after the `x` then `Enter` confirm because an agent may be waiting.
- fyi notices collapse to one row per sender at the bottom. An ask that expires within 10 minutes carries an `[exp 7m]` badge; the detail shows the absolute expiry and the sender's default. Expired asks are closed with the usual expired reply on the next refresh.
- The title bar notice from the service shows from 80 pending ("answer or expire stale asks") and the banner "showing oldest 100 of N" above 100.
- Titles, labels, details and senders are neutralized: control, escape, and invisible formatting characters render as `?`.
- A `provide` or other ask flagged `secret` is refused with the credential-path guidance; nothing is sent.
- When the process environment carries dispatched-agent markers (`AKAGENT_TASK_ID`, `AKAGENT_EXECUTION_ID`, or `AGENT_INBOX_MODE=unattended`) the view is read-only: every answering key is refused, and a `read-only` line shows under the title bar.
- No undo timer, signing, or web view in this version.

### Messaging an agent from the view

`m` starts a message. With an ask selected (in the list or the detail) the recipient is that ask's sender and the message goes out with `--reply-to <ask-id>`, as a note that does not answer or close the ask.
With no ask selected, or with `M`, a recipient picker opens first. It lists, in order, recent senders of open asks, recipients you messaged earlier in this session, and active akagent tasks as `task:<task-id>`.
Agent inbox addresses are caller-chosen, so the task entries are a convention that may not match the address an agent actually listens on; the last entry, `t` (type an address), always works.
Typing an address validates the format and shows the allowed characters before it accepts it.

After the recipient, a one-line prompt appears: type the text, `Enter` sends, `Esc` cancels (from the address prompt it goes back to the picker).
`Ctrl-J`, or a trailing backslash before `Enter`, inserts a newline; the prompt shows it as an arrow. The limit is 16384 bytes.
The footer shows `sent to <addr>` after a successful send.
If the send fails (store offline, for example) the draft stays in the prompt with the reason, so it can be retried with `Enter`.
If the kill switch is flipped while composing, the send is refused before the store is touched and the draft is dropped with the disabled screen.
In a dispatched-agent environment `m`, `M` and `x` are refused like every other mutation.
The list footer and `?` help show `m message`, and the empty screen says "m to message an agent".
Delivery semantics and the trust model are those of [Send](#send).

Keystrokes: dismissing the selected non-blocking ask is 1 (`x`), a blocking one is 2 (`x`, `Enter`); sending a one-line message to the selected ask's sender is `m`, the text, and `Enter`, so 2 plus the length of the text.

### Kill switch and offline behavior in the view

The switch is checked when the view starts and again on every refresh, before any store access.
When it is off the whole screen is replaced by `disabled: <reason>` with instructions; the held queue is dropped and no answer can be sent.
Turn the switch back on (remove the marker file or unset `AKAGENT_OPERATOR`) and the next refresh restores the queue without restarting; `r` rechecks immediately.
An answer attempted after the switch is flipped is refused before it touches the store.
A marker path that cannot be checked fails closed to the same disabled screen.

If the store is unreadable the title bar shows `STALE`, an `offline: <reason>` line appears, the last good queue stays on screen, and every refresh retries.

The terminal is restored (alternate screen left, cursor shown, cooked mode back) on quit, Ctrl-C, SIGTERM, SIGHUP, and panic.

### Scripted mode and tests

`akagent operator --keys '<script>' [--size WxH]` applies a key script to the real store and prints the final screen (plain text, no escape codes) to stdout without needing a terminal; it exits `0`.
Characters are literal keys; `<Enter>`, `<Esc>`, `<Up>`, `<Down>`, `<Left>`, `<Right>`, `<Tab>`, `<BS>`, `<C-c>`, `<Space>` and `<lt>` name the rest.
An empty script prints the first screen.
For example `akagent operator --keys 'j2' --size 80x24` moves down and answers the second ask's second option.

Rendering is a pure function of the model and the size, so golden screens at 80x24 and 120x40 live in `internal/operator/tui/testdata` (regenerate with `go test ./internal/operator/tui -run Golden -update`).
Pseudo-terminal tests start the built binary on a real pty (keystrokes, resize, Ctrl-C and SIGTERM restore), tmux tests drive it on a private socket (`tmux -L`, skipped when tmux is absent), and both use a throwaway `XDG_STATE_HOME`.

## Reuse by a terminal UI

The logic lives in `internal/operator` (`Service.Ask`, `List`, `Answer`, `AckFYI`, `Dismiss`, `Send`, `Rank`, `Neutralize`, `CheckSwitch`, `AgentEnvironment`) and takes a store and a clock; the interactive view in `internal/operator/tui` calls the same functions as the CLI.
