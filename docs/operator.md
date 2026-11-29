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
akagent operator withdraw <ask-id> --from <addr> [--reason <text>] [--format toon|json]   # agents: clear an ask that is no longer relevant
akagent operator listeners [--format toon|json]   # who can hear a message: listening agents first, every row tagged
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
A message that starts with `akagent.ask/v1` but has a missing or invalid envelope is still listed, marked `malformed`, with the raw text neutralized, so no ask is silently lost.
Any other message in the operator inbox, plain text or `akagent.msg/v1`, is not an ask: it is a [thread message](#threads) and never shows as malformed.
Each ask row also carries `from_name`, the readable [name](#readable-names) of the sender; `from` stays the raw address.

### Answer

`answer` sends `akagent.answer/v1 {"ask":...,"choice"|"choices"|"text":...,"note":...}` from the operator address to the asker with `--reply-to <ask-id>` and id `ans-<ask-id>`, then acknowledges the ask.
The choice must match the ask type and option keys.
Agents should accept an answer only when it is a `--reply-to` reply to their own ask id.
`answer` and `ack-fyi` refuse to run when launch markers of a dispatched agent are present (`AKAGENT_TASK_ID`, `AKAGENT_EXECUTION_ID`, or `AGENT_INBOX_MODE=unattended`), with category `refused`.
This is a guard rail against accidents, not security: message senders and acknowledgers are caller-asserted, and any process can unset the markers.
There is no signing or verification in this version.
The operator can run from an agent pane with `env -u AKAGENT_TASK_ID -u AKAGENT_EXECUTION_ID akagent operator answer ...`.

### Withdraw

An agent clears an ask that no longer matters, for example because the blocker is gone, so the operator is not left answering a stale question:

```bash
akagent operator withdraw ask-agent-one-pr123 --from agent:one --reason "the PR was closed"
```

`withdraw` is for agents and is allowed in dispatched-agent environments (unlike `answer`, `dismiss`, and `send`).
It is refused with the usual structured `disabled` error when the kill switch is off, before anything is read or written.
It sends `wd-<ask-id>` from the caller's `--from` address to the operator inbox with `--reply-to <ask-id>` and the body `akagent.withdraw/v1 {"ask":"<ask-id>","reason":"..."}` (the reason is optional, up to 1024 bytes).
Nothing is ever sent back to the agent: the agent asked for it, and a `dis-` or `ans-` reply would look like a decision.

The operator side closes the ask as `withdrawn` at its next refresh (any operator view, `operator list`, `threads`, or `thread` that may write does it): it records `withdrawn by <name>: <reason>` in the thread history of the asker, acknowledges the ask, and acknowledges the withdraw message.
The ask therefore leaves the main queue at the next refresh. The thread history entry counts as `withdrawn N` in the interactive title bar until the thread is opened.
A read-only view (agent environment) hides a withdrawn ask without closing it.
If the operator answers or dismisses in the window between the agent's withdraw and that refresh, `answer` and `dismiss` report category `already_closed` with `withdrawn by sender` and send nothing to the agent.

Results: `withdrawn` (queued for the operator view), `already_withdrawn` (an idempotent retry, with the same or a different reason; the first reason stands), `already_closed` (the ask was already answered, dismissed, or expired; nothing is sent), `not_found` (no such ask, or the id is not an ask), and `refused` (the caller's `--from` is not the ask's original sender).
The same-sender check compares `--from` with the ask's sender, on the agent side and again on the operator side, so a forged `wd-` message from another address is ignored with a warning. It is a convention that prevents accidents, not security: any process can claim any address, like every other `from` field here.
A withdrawn ask does not count toward the per-sender cap of five open asks.
If the thread index cannot be written, the ask still closes and a warning says the history entry is missing.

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
`--text` is 1 to 16384 bytes and is stored verbatim with no envelope, unless `--thread <id>` is given: then the text is wrapped in an `akagent.msg/v1` envelope carrying the thread id (see [Threads](#threads)), and the wrapped message must still fit 16384 bytes.
`--task <id>` optionally adds a task id to that envelope.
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

### Listeners

`operator listeners` prints the same candidates as the `M` picker, as TOON or JSON with full addresses, so scripts can find who can hear a message:

```bash
akagent operator listeners --format json
```

Every row is tagged `listening` or `no listener`, listening first (most recent heartbeat first), then the rest.
`listening` means a live inbox receiver is registered on that exact address.
`no listener` rows are the `task:<id>` convention entries (task records carry no inbox address) and finished or archived tasks with no live receiver: a message to them is stored but nothing reads it.
A real agent listens on `workflow:v1:<64 hex characters>`; a message sent to its `task:<id>` convention address is never read.
Fields: `name`, `tag`, `cli`, `age`, `where` (when known), `address`, `source` (`listener` or `task-convention`), `task`, `wake`, `wake_held`, `session`, `mode`, `why` (for no listener).

#### What receiver discovery reads, and what it could not find

Discovery is read-only and best effort; it never fails a command or the view.
There is no stable cross-root listing CLI: `agent-workflow control` and `control-pilot` operate on one `--domain` at a time (`status`, `doctor --to`, `receipt --to --id`), so akagent reads the adapter's per-root receiver files directly. These files are the adapter's, not an akagent contract; unknown fields are ignored and a changed format degrades to "no listeners" plus a `malformed_receiver_files` count.

- Where: `<state-home>/agent-workflow/v1/<install>/<domain-root>/receivers/<sha256(address)>/<generation>.json` (`$XDG_STATE_HOME`, default `~/.local/state`; `AKAGENT_WORKFLOW_STATE` overrides the `agent-workflow` directory). `workflow-root.json` next to `receivers/` names the host and the domain. A receiver file not touched for 10 minutes is not even read, because a live receiver rewrites it about every 20 seconds.
- A receiver is `listening` only when its `state` is `ready`, its registration has not expired, it runs on this host, and its pid is alive. Otherwise it is `no listener` with the reason (`receiver process is gone`, `receiver registration expired`, `receiver unavailable`, `runs on another host`).
- Wake: the receiver's `wake.state`. `ready` and `woke` mean an idle agent is signalled. Anything else (`unarmed`, `unsupported`, `gate_unavailable`, `deferred`, `busy_or_paused`, ...) is `wake_held`: the picker and compose screen say "agent may not see this until its next turn". A receiver with no wake state (Pi) omits the note.
- Names, never invented: a receiver maps to an akagent task only when `sha256` of the compact JSON `[host, task, execution]` for an execution akagent holds equals the receiver's registered address (the formula the adapter uses), or when its CLI session id appears in an execution's session references. The task title is then the name. Otherwise the name is the CLI plus the first 8 characters of the session id, for example `Claude Code 8c33ee08`, and the CLI is `Claude Code`, `Codex`, `Pi`, or the raw client name. A receiver in a task domain whose address matches no known execution is not named after the task.
- Where it runs: only when `hc` is installed and one of its live local terminals has the receiver's CLI process as its foreground process, shown as `hc t31 (dev / inbox)`. The receiver file itself carries no terminal, tmux pane, or herdr tab, and akagent does not guess one; where hc cannot tell, the field is empty. hc is queried at most every 30 seconds, with a 2 second timeout, and its absence is silent.
- Delivery state (below) uses the adapter's `consumed/<sha256(address)>/<sha256(message-id)>.json` marker, which holds `consumed_at`; its absence only means the state stays `queued`.
- Not found: any receiver registered by a different adapter or layout, receivers on other machines, and a stable machine-readable terminal or tab for a CLI session. The adapter root being absent (no adapter installed, or an isolated state home) is reported as `adapter_absent: true`, and the picker then shows only convention entries and addresses from threads and asks, all tagged `no listener`.

#### Delivery state

After `m` or `M` sends a message, the title area shows `sent to <name>: <state>` and keeps it up to date on every refresh for ten minutes:

- `queued`: stored in the recipient's inbox, not read yet. A `no listener` recipient also says "nobody is listening, it will not be read"; a recipient whose wake is held says "agent may not see this until its next turn".
- `consumed`: the receiver's adapter read it (the adapter wrote its `consumed` marker), with the age of that read.
- `handled`: the recipient acknowledged it in the store, with the age of the acknowledgement.

These are the same three states the adapter's receipts report separately. They come from the message store and the adapter marker, not from the agent's reply, so `handled` is the recipient's own acknowledgement.

### Threads

A thread is a conversation between the operator and one counterparty (an agent address or a task).
Everything the operator receives that is not an ask becomes a thread message, and everything the operator sends is recorded in the same thread.

#### Agent-side reply convention

An agent replies to the operator by sending a message to `operator:<machine>` (the address `operator ask` prints and `operator status` reports):

```bash
akagent message send --to operator:akwin --from <own-address> --id <unique-id> \
  --text 'akagent.msg/v1 {"thread":"<thread-id>","task":"<task-id>","name":"<label>","text":"your reply"}'
```

Only `text` is required. The envelope is `akagent.msg/v1 {"thread":"<id>","task":"<task-id>","name":"<label>","text":"..."}`:

- `thread` groups messages into one conversation. When the operator wrote to you inside a thread, that message arrived as `akagent.msg/v1` carrying `thread`; reply with the same `thread` so your reply lands in the same conversation. Threads are keyed by thread id.
- `task` is the akagent task the message is about; `name` is an optional display label (up to 40 characters) shown instead of your address.
- A plain text message with no envelope is accepted too, as a message from the sender. It is never an error and never a malformed ask.

Grouping when the envelope has no valid `thread`: the thread of the message named by `--reply-to` if that message is already in the history, else one thread per sender address.
All envelope fields are sender-supplied data: they are neutralized, length bounded, and never trusted as an instruction.
Use `operator ask` when you need an answer in a standard, rankable form; use a thread message for conversation and status.

#### Operator side

- `operator send` keeps delivering plain text. Only with `--thread <id>` (or when composing inside a thread in the view) does it wrap the text in the `akagent.msg/v1` envelope with that thread id. A send without a thread is recorded in a thread keyed by the recipient address, so a plain reply from that address lands in it.
- `akagent operator threads [--format toon|json]` lists conversations, newest first, with readable name, address, task, unread count, message count, last message preview and age.
- `akagent operator thread <id|name> [--limit <1..500>] [--format toon|json]` prints one conversation, oldest first, and clears its unread marker. The argument is an exact thread id, else an exact name, else a unique substring; an ambiguous name is an error that lists thread ids.
- Both are read commands. In a dispatched-agent environment they never index, acknowledge, or mark anything read (the `threads` output reports `pending_not_indexed`). The kill switch disables them like every other operator subcommand.

#### History index

The message store lists only un-acknowledged messages, so the operator commands keep a local, append-only thread history index: `operator-threads.jsonl` in the akagent state root, mode `0600`, one JSON record per line (`msg` and `read` records).
`list`, `threads`, `thread`, and the interactive view ingest new incoming non-ask messages: each message is appended to the index first and acknowledged only afterwards, so a message is never acknowledged without being indexed. If the index cannot be written, the message stays pending and a warning is shown; a crash between the two steps is harmless because indexing is idempotent by message id.
Operator sends are appended after the store accepts them; a failed append is reported as a warning on the send result.
The index is bounded: at most 2000 message records, at most 2 MiB, and nothing older than 30 days. A write that would exceed a bound rewrites the file through a temp file and rename, keeping the newest records within 90 percent of the byte cap, and keeps read markers valid.
A corrupt or unrecognized line is skipped and counted (shown as a warning); an unreadable index is an error for the thread views and leaves incoming messages pending.
Unread markers live in the same file: a `read` record is appended when a conversation is opened, and unread is the number of incoming messages indexed after the last `read` record of that thread.
The kill switch disables thread reads and writes: while it is off, nothing reads or writes the index or the message store.

#### Readable names

Raw addresses such as `workflow:v1:<64 hex characters>` are not human friendly, so lists show a derived name and the detail views and `--format json` output keep the raw address next to it (`address`, `from`).
Order of derivation:

1. `task:<id>`: the title from the task manifest (`Title (task <id>)` in headers), else `task <id>`.
2. The `name` the sender put in an `akagent.msg/v1` envelope.
3. The title of the task the sender named in its envelope `task` field, if that task exists (labelled as such; it is a claim by the sender).
4. A short stable fallback: `agent <first 8 characters>` for an address whose last segment is a long hex or UUID value, otherwise the address itself.

What the records expose, verified for this change: akagent task manifests, executions, resources and session references carry no agent inbox address, and the agent inbox registry address (`workflow:v1:<hash>`) is an opaque hash that no akagent record binds to a task or role (it appears only in free-text result fields).
So no mapping from such an address to a task is invented; the `task:<id>` convention and sender-supplied fields are the only sources.
`json` rows report `name_source` (`task`, `sender`, `claimed-task`, `fallback`).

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
`--once`, an explicit `--format`, a non-terminal stdout (a pipe or file), and every subcommand (`list`, `ask`, `withdraw`, `answer`, `dismiss`, `send`, `ack-fyi`, `threads`, `thread`, `listeners`, `status`) keep their plain behavior, so scripts are unaffected.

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
| `j` / `k`, Down / Up | Move the selection. In detail they scroll while the text is longer than the pane, otherwise they move to the next or previous ask |
| `PgUp` / `PgDn` (also `b` / Space), `g` / `G`, Home / End | Scroll the detail or a conversation a page, or to the top or bottom (in the list, `g` still cycles grouping) |
| `T` | Toggle the threads view; `Enter` opens a conversation, `m` replies in it, `Esc` goes back |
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
| `m` | Reply to the selected ask's sender. The screen says `Replying to <name> about: <ask title>`, the address, and whether anything is listening; it is a plain note and the ask stays open. On a thread row, in the threads view, or inside a conversation it replies in that thread. With nothing selected it opens the recipient picker |
| `M` | Message anyone: recipient picker (listening agents first, then no-listener entries), then the prompt; selecting starts or continues a thread |
| `R` | Restart into a newer installed `akagent` (the title bar shows `UPDATED: R restarts` and a line says `updated: press R to restart`) |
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

### Wrapping and scrolling

All multi-line or long text wraps at the pane width on word boundaries, with a hard wrap for a token longer than a line, and it never splits a double-width character (widths come from the same table as the rest of the view). Control, escape, and invisible formatting characters render as `?`.
The ask detail (title, detail, options, notes), conversations, and the compose draft are shown in full; when they are longer than the pane, `PgUp`/`PgDn`, `g`/`G` and `j`/`k` scroll and the footer shows `[lines a-b of n]`.
A conversation opens at its newest message and keeps following new ones until you scroll up; `G` follows again.
The list shows one-line previews: a long name, title, or preview ends with an ellipsis (`…`) at the pane width and never wraps onto a second row; open the row to read the whole text. Rows prefer short labels: an agent without a task record is `Claude Code 8c33ee08` rather than its 64 character address, which stays in the detail line and in `operator listeners`.
The draft is shown wrapped under `draft:` and the prompt line keeps the end of it.

### Threads in the view

The main list shows open asks first, then threads with unread messages (rows marked `thr`, `N new`), and a footer hint says how many threads have new messages.
The title bar adds `unread N` when there are any, and `withdrawn N` for asks agents took back (see [Withdraw](#withdraw)) until the thread is opened; a withdrawn ask shows in the thread history as `withdrawn by <name>: <reason>`.
`T` toggles the threads view: every conversation, newest activity first, with its readable name, unread count, last message preview and age.
`Enter` opens the conversation (oldest first, newest at the bottom, new messages flagged `[new]`) and clears its unread marker; `m` replies in the thread; `Esc` goes back one level.
A reply goes out inside an `akagent.msg/v1` envelope with the thread id and, when the last message came from the other side, with `--reply-to` of that message; the compose screen says whether it is a reply or a new thread. A note sent with `m` on an ask stays plain text with `reply-to` set to the ask.
An unreadable index shows `threads: <reason>` under the title bar and leaves incoming messages pending; corrupt lines show a count.
The kill switch drops the thread data from the screen like everything else.
In a dispatched-agent environment the view reads the existing history but never ingests, acknowledges, marks read, or sends.

Keystrokes: open an unread thread and reply with a short line is `T`, `Enter`, `m`, the text, `Enter`, so 4 plus the length of the text from the empty or list screen (the newest thread is the first row; each row down adds one `j`). Start a new thread through the picker is `M`, `Enter` (the first, best ranked recipient), the text, `Enter`: 3 plus the length of the text.

### Messaging an agent from the view

`m` starts a message. With an ask selected (in the list or the detail) the recipient defaults to that ask's sender and the message goes out with `--reply-to <ask-id>`, as a note that does not answer or close the ask. The compose screen says so on screen:

```text
Replying to Release owner about: What should the release be called?
address workflow:v1:3333...
[listening] Claude Code, hc t7 (dev / ops)
this note does not answer the ask; the ask stays open until you answer it
```

With no ask selected, or with `M`, a recipient picker opens first. Every row is tagged `[listening]` or `[no listener]` and shows the readable name, the CLI, the age of the receiver's heartbeat, and where it runs when known; the selected row's full address, session, and wake note are shown below the list.
Listening agents sort first. The `task:<id>` convention entries, finished tasks, and recent counterparties nobody is registered for are `[no listener]` and sort last (see [Listeners](#listeners) for how listening is decided and what could not be discovered). The last entry, `t` (type an address), always works.

Discovery reads the adapter's receiver files each refresh, and task manifests (at most 600, plus the executions of at most 60 open tasks, at most 15 tasks shown) when the picker opens; unreadable records are skipped, and the picker never fails the view.
Selecting a recipient starts a thread: it continues the latest existing thread with that counterparty, otherwise a new thread keyed by the address, and the first message goes out in the `akagent.msg/v1` envelope with that thread id.
Typing an address validates the format and shows the allowed characters before it accepts it.

After the recipient, a one-line prompt appears: type the text, `Enter` sends, `Esc` cancels (from the address prompt it goes back to the picker).
`Ctrl-J`, or a trailing backslash before `Enter`, inserts a newline; the prompt shows it as an arrow. The limit is 16384 bytes.
Sending to a `[no listener]` recipient needs an explicit confirm after `Enter`: `nobody is listening; it will not be read. Send it anyway?`. `Enter` sends, any other key returns to the draft, which is kept. A listening agent needs no confirm.
After a send the title area shows the delivery state from the store (`queued`, `consumed`, `handled`; see [Delivery state](#delivery-state)) and updates it on refresh, instead of a bare "sent".
If the send fails (store offline, for example) the draft stays in the prompt with the reason, so it can be retried with `Enter`.
If the kill switch is flipped while composing, the send is refused before the store is touched and the draft is dropped with the disabled screen.
In a dispatched-agent environment `m`, `M` and `x` are refused like every other mutation.
The list footer and `?` help show `m message`, and the empty screen says "m to message an agent".
Delivery semantics and the trust model are those of [Send](#send).

Keystrokes: dismissing the selected non-blocking ask is 1 (`x`), a blocking one is 2 (`x`, `Enter`). Replying to the selected asker is `m`, the text, `Enter`: 2 plus the text (3 if nobody is listening on the asker's address, for the confirm). Sending a new message to the best listening agent through the picker is `M`, `1`, the text, `Enter`: 3 plus the text.

### Restarting after an update

When the view starts it records the build revision and the identity (modification time, inode, and size) of the installed `akagent` binary. When `akagent update` replaces that file while the view runs, the next poll shows `UPDATED: R restarts` in the title bar and `updated: press R to restart into the new akagent (running build <rev>)` under it. `?` shows the build revision the view started with.
`R` restores the terminal (leaves the alternate screen, cooked mode) and then re-execs the installed binary with the same arguments, so the operator lands in the new build in the same shell, window, or tab. A pending draft is not carried over.
If the new binary is missing or not executable, `R` stays in the view and says `cannot restart (...); quit and rerun akagent operator`. Without an update `R` says `no update found`. `--keys` scripted runs have no update detection, so their output stays deterministic and `R` is a no-op there.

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
Wrapping, scrolling, thread grouping, the index bounds, names, picker ranking and tags, withdrawals, receiver discovery, delivery states, and restart detection have unit tests; threads, conversation, wrapped detail, scrolled, reply compose, the listening and no-listener picker, the no-listener confirm, the replying-to line, delivery states, the withdrawn count and history, and the update notice have goldens.
Pseudo-terminal tests start the built binary on a real pty (keystrokes, resize, Ctrl-C and SIGTERM restore), tmux tests drive it on a private socket (`tmux -L`, skipped when tmux is absent), and both use a throwaway `XDG_STATE_HOME`. The restart test builds two binaries in a throwaway directory, replaces one by rename while the view runs, and presses `R`. A tmux test runs two views over one store: a withdraw or an answer makes the item disappear from the other view without errors, and concurrent writers to the thread index lose and duplicate no line.

## Reuse by a terminal UI

The logic lives in `internal/operator` (`Service.Ask`, `Withdraw`, `List`, `Answer`, `AckFYI`, `Dismiss`, `Send`, `Threads`, `Thread`, `Ingest`, `Suggest`, `Recipients`, `Delivery`, `ListenerFinder`, `Rank`, `Neutralize`, `CheckSwitch`, `AgentEnvironment`) and takes a store and a clock; the interactive view in `internal/operator/tui` calls the same functions as the CLI.
