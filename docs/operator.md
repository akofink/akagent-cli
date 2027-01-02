# Operator inbox

The operator inbox is where agents ask a person for a decision and where the person talks back. Agents use `akagent operator ask` for a decision and [thread messages](#threads) for conversation or status. The person runs `akagent operator` in a terminal to review and answer. The inbox lives on one machine and uses the [agent message store](task-cli.md#agent-messaging).

## Quick start

An agent asks, then waits for the reply on its own inbox:

```bash
akagent operator ask --from agent:one --type confirm --title "Merge PR 123?" \
  --option y=yes --option n=no --blocking --recommended n --dedupe pr123-merge
```

A dispatched child has no inbox address of its own, so it leaves `--from` out. The sender defaults to `task:<AKAGENT_TASK_ID>`. Follow the ask output's help for how to read the answer:

```bash
akagent operator ask --type confirm --title "Merge PR 123?" --option y=yes --option n=no \
  --blocking --recommended n --dedupe pr123-merge
# If the ask output recommends finite listening, repeat while waiting:
akagent message listen --inbox task:<id> --wait 5m
akagent message ack <message-id> --inbox task:<id> --by task:<id>   # after handling
akagent operator withdraw <ask-id> --reason "moot"   # when the blocker is gone
```

Without `--from` and without `AKAGENT_TASK_ID`, `ask` and `withdraw` fail with a usage error.

The operator opens the interactive view, or prints the ranked list:

```bash
akagent operator            # interactive on a terminal, plain list otherwise
akagent operator --once     # force the plain list
akagent operator answer ask-agent-one-pr123-merge --choice n --note "wait for CI"
```

In the interactive view, press `?` to see the local machine coordinator route.
The view checks the route each time you open help, using `agent-workflow` if
installed. Copy the address when one is available; reopen help to check it again.
The route is a destination hint, not proof of identity or authorization.

The answer comes back as `ans-<ask-id>` with `--reply-to <ask-id>`. A dismissal is `dis-<ask-id>`, an expiry is `exp-<ask-id>`. Agents accept a reply only when it is a `--reply-to` reply to their own ask id. These senders and ids are [reserved](#reserved-names).

### A note alone

Any ask can be answered with a note or [comments](#comments) and no choice or text: `akagent operator answer <ask-id> --note "<words>"`. This covers `confirm`, `poll`, `multi`, `text`, `provide`, malformed and `ack` asks. The reply is `{"ask":...,"note":...,"no_choice":true}` and closes the ask. It picks nothing: read the note as free text, never as the recommended option or the default, and as an approval only when its words clearly approve the action. A `multi` with some picks but fewer than its minimum is still refused. An `ack` notice takes only a note or comments: an answer with neither, or with a choice or text, is refused. An older `akagent` may refuse a note alone, sends nothing and leaves the ask open.

### Comments

Every card takes an optional note and comments on quoted passages, whether or not it asks for a response. `answer` and `dismiss` take `--comment '{"quote":"<passage>","text":"<words>"}'`, repeatable. The JSON object has only these two strings, both required. The reply body (`akagent.answer/v1`) gains `comments`, and its `note` is the typed note followed by each comment, so a reader of `note` alone sees everything:

```json
{"ask":"ask-agent-one-pr123-merge","choice":"y","note":"go\n\n> rollout on Friday\nComment: morning only","comments":[{"quote":"rollout on Friday","text":"morning only"}]}
```

Each quote line is prefixed `> `, then `Comment: <text>` follows; the parts are separated by a blank line. The typed note, quotes and texts are trimmed of surrounding space when there are comments. Without comments `note` is exactly what was typed.

| Limit | Value |
| --- | --- |
| Typed note | 1,024 bytes |
| Comments per reply | 20 |
| One quote | 2,048 bytes |
| One comment text | 1,024 bytes |
| All quotes and texts together | 5,120 bytes |
| Encoded reply with comments | 16,384 bytes |

Over a limit the command is refused with the size and the limit; nothing is cut. `operator list --format json` has top-level `"answer_comments": true` when the installed akagent takes comments and a note alone on any ask. The terminal view and the browser page take notes but not inline comments.

## Commands

```text
akagent operator ask [--from <addr>] --type <confirm|poll|multi|text|provide|ack> --title <title>
    [--kind decision|approval|blocked|fyi|review] [--urgency now|high|normal|low] [--blocking]
    [--option key=label]... [--recommended key[,key]] [--min n] [--max n] [--task <id>]
    [--expires <absolute RFC3339>] [--default <key|none>] [--dedupe <key>] [--detail <text>]
    [--artifact <ref>] [--id <ask-id> | --revise <ask-id>] [--format toon|json]
akagent operator [--once] [--refresh <1s..5m>] [--format toon|json]
akagent operator list [--format toon|json]
akagent operator withdraw <ask-id> [--from <addr>] [--reason <text>] [--format toon|json]
akagent operator answer <ask-id> [--choice <key> | --choices <k,k> | --text <answer>] [--note <note>] [--comment <json>]... [--expected-revision <revision>]
akagent operator dismiss <ask-id> [--note <note>] [--comment <json>]... [--expected-revision <revision>]
akagent operator send --to <address> --text <message> [--reply-to <id>] [--id <id>] [--thread <id>] [--task <id>]
akagent operator ack-fyi [--sender <addr>] [--expected-revision <ask-id>=<revision>]...
akagent operator web [--no-open | --detach] [--card <ask-id>] [--idle <1m..24h>]
akagent operator threads | thread <id|name> | listeners
akagent operator mailboxes [--refresh]
akagent operator outbox [flush | cancel <id>]
akagent operator status [--since <duration>] [--format toon|json]
```

The operator address is `operator:<short hostname>`, for example `operator:akwin`. `ask` fills it in. Treat every sender address as caller-asserted.

## Asking

| Type | Input |
| --- | --- |
| `confirm` | Two options, default `y` and `n` |
| `poll` | 2 to 9 options |
| `multi` | 1 to 9 options with optional `min` and `max` |
| `text` | Free text |
| `provide` | A value or instruction |
| `ack` | Non-blocking notice that needs no answer; it takes an optional note or comments |

- Limits: title up to 200 characters, detail up to 1 KB, whole envelope under 8 KB, `--text` of an answer up to 4 KB, notes up to 1 KB. `recommended` and `default` name option keys. The sender applies a default after expiry.
- Ask ids are `ask-<sender>-<dedupe-key-or-uuid>`, with sender characters outside `A-Za-z0-9._+-` replaced by `-`.
- `--expires` must be an absolute RFC3339 time with a zone offset. Relative or zoneless times are rejected, because they would change between retries.
- `--kind approval` requires `--expires`, on a new ask and on `--revise`, because a revision replaces the whole ask. Without it the command is refused, nothing is stored, and the error prints the same command with a suggested expiry 7 days out. Other kinds need none, and approval asks stored without one stay as they are.
- Retrying with the same `--dedupe` key or `--id` returns `already_open` (or `already_closed` once answered) instead of an error. A new ask after close needs a new key.
- Revise an open ask with `operator ask --revise <ask-id>` and the complete replacement ask flags, using the original sender. The ask ID stays the same; list and the interactive detail show its revision and the fields changed in the latest revision. Closed, withdrawn, or expired asks cannot be revised. Refresh and review the latest revision before answering.
- When `--artifact` is an absolute path to a `.md` or `.markdown` card, the ask keeps a private copy of the card and of the files its inline image links show, under `<state-root>/card-copies/`, so the card still opens after the sender's worktree is removed. Views and `operator list` show the copy's path as the artifact. Sending or revising is refused, and nothing is stored, when the card or a figure is missing or unreadable, a figure is outside the card's folder, the card is over 1 MiB, a figure is over 4 MiB, there are more than 32 figures, or all of it is over 16 MiB. A card already in `<state-root>/card-snapshots/` is not copied.
- When `--artifact` is an absolute path to a readable file, the ask records a digest of that file and, for a `.md` file, of the local files its inline image links show. It is taken when the ask is sent and again when it is revised. After editing the card or a figure, revise the ask with the same flags; a file-only revision shows `changed: card`. Retrying the original ask does not record the edit. See [when the card changed](#when-the-card-changed).
- Each sender may have 5 open asks. The 6th fails with `ask_cap_reached`, which names the open ids. Wait, merge questions, or use your normal escalation path; do not retry. There is no global cap or rate limit, because refusing asks can stall agents.
- Secret asks and answers fail with `secret_refused`. Provision credentials out of band in the owning tool's store and ask only for confirmation. Never type a credential into an ask or answer.

When `list`, `answer`, or any other operator command reads an expired ask, it sends `exp-<ask-id>` to the asker and acknowledges the ask. A blocking ask, or one with a default, always gets that reply, which carries `default` when set. A plain fyi expires silently.

## Listing and answering

`list` is ranked by blocking first, then urgency, then oldest, then id. Counts come first (`open`, `blocking`, `fyi`, `malformed`, `expired`, `total_pending`), then the ask table. Each row has `from_name`, the readable [name](#readable-names), and `from`, the raw address.

The message store lists only the oldest 100 pending messages. `list` shows a `notice` from 81 pending and the banner "showing oldest 100 of N" above 100. The per-sender cap is counted in the same view.

Untrusted fields have control, escape, and invisible characters replaced with `?` and are length capped. `detail` keeps its line breaks, so numbered steps stay one per line in the list, the interactive view and the browser page. A message that starts with `akagent.ask/v1` but has a bad envelope is still listed as `malformed`. Any other message is a [thread message](#threads), never malformed.

| Command | Effect |
| --- | --- |
| `answer` | Sends `ans-<ask-id>` and acknowledges the ask. The choice must match the ask type and option keys, or be left out for [a note alone](#a-note-alone). |
| `dismiss` | Sends `dis-<ask-id>` with `"dismissed":true` (and `note` and `comments`) so the agent stops waiting. A `dismissed` reply means no answer will come, not yes or no. Dismissing an `ack` notice with no note or comments only acknowledges it. A retry reports `already_closed`; an expired ask reports `expired`. |
| `ack-fyi` | Acknowledges fyi notices without a reply, optionally from one `--sender`. With `--expected-revision <ask-id>=<revision>` (repeatable) it acknowledges only the named notices, and leaves one revised since then open, listed in `changed`. |
| `send` | Writes a plain message from the operator to any inbox. |

Each `operator list --format json` row also has `choices`, a list of `{"key", "label"}` objects (empty when the ask has no options), and `created_at`, an RFC3339 UTC time. Read options from `choices`: a label may contain a comma, so the comma-joined `options` field cannot be split reliably. A `multi` row also has `min` and `max` when the ask set them; an absent `max` means every option may be chosen.

Pass the revision shown by `operator list` as `--expected-revision` to `answer` or `dismiss` to refuse a changed ask. An unrevised ask is revision `0`: JSON rows report it, while the default TOON output may omit it. Pass `--expected-revision 0` for it. Omitting the flag preserves the older invocation. A stale or closed ask is not answered or dismissed. The interactive view always passes the revision on screen.

### When the card changed

`answer` checks the recorded card digest first. A refused answer sends nothing and the ask stays open.

| On disk now | Result |
| --- | --- |
| Card and figures unchanged | Answered |
| Card edited, or a figure edited, added, or removed | Refused with category `card_changed`; the sender revises the ask |
| Card with a private copy, and the sender's file or its worktree is gone | Answered from the copy |
| Card missing with no private copy, its copy missing, or either file not a regular file, unreadable, or over 16 MiB | Refused with category `card_unreadable`, because there is nothing to read; the sender revises the ask with a readable card |

`dismiss` never checks the card, so the operator can always close the ask. Asks with no recorded digest are answered without the check: no artifact, a URL or relative reference, a non-Markdown file that was not readable when the ask was sent or revised, and asks stored by an older akagent. This catches accidental edits; it is not protection against tampering.

`answer`, `dismiss`, `send`, and `ack-fyi` are refused with category `refused` when dispatched-agent markers are present: `AKAGENT_TASK_ID`, `AKAGENT_EXECUTION_ID`, or `AGENT_INBOX_MODE=unattended`. This is a guard rail against accidents, not security; any process can unset the markers, and there is no signing or verification. The operator can run from an agent pane with `env -u AKAGENT_TASK_ID -u AKAGENT_EXECUTION_ID akagent operator answer ...`.

## Withdrawing an ask

Agents withdraw an ask when the blocker is gone. Unlike `answer`, `withdraw` works in dispatched-agent environments.

```bash
akagent operator withdraw ask-agent-one-pr123 --from agent:one --reason "the PR was closed"
```

`--from` defaults to `task:<AKAGENT_TASK_ID>` as for `ask`.

It sends `wd-<ask-id>` to the operator inbox with `--reply-to <ask-id>` and body `akagent.withdraw/v1 {"ask":"<ask-id>","reason":"..."}` (reason optional, up to 1024 bytes). No reply goes to the agent. At its next refresh the operator side closes the ask as `withdrawn`, records `withdrawn by <name>: <reason>` in the asker's thread history, and acknowledges both messages. The interactive inbox list drops the ask without anyone opening it; the threads view (`T`) keeps the history, marked `N wd`. An ask the operator is reading or typing on stays on screen, marked withdrawn and refusing answers, until they leave it. A read-only view hides a withdrawn ask without closing it. A withdrawn ask no longer counts toward the cap of five.

| Result or error | Meaning |
| --- | --- |
| `withdrawn` | Queued for the operator view |
| `already_withdrawn` | Safe retry. The first reason stands. |
| `already_closed` | Already answered, dismissed, or expired. Sends nothing. |
| `not_found` | Missing ID or ID belongs to another message type |
| `refused` | `--from` does not match the original sender |

If the operator answers or dismisses between the withdraw and the refresh, `answer` and `dismiss` report `already_closed` with `withdrawn by sender` and send nothing. A `wd-` message from another address is ignored with a warning. If the thread index cannot be written, the ask still closes and a warning says the history entry is missing.

## Threads

A thread is a conversation between the operator and one counterparty, an agent address or a task. Everything the operator receives that is not an ask, and everything the operator sends, is recorded in a thread.

Agents reply by sending to the operator address:

```bash
akagent message send --to operator:akwin --from <own-address> --id <unique-id> \
  --text 'akagent.msg/v1 {"thread":"<thread-id>","task":"<task-id>","name":"<label>","text":"your reply"}'
```

Only `text` is required. Reply with the same `thread` the operator used so the reply lands in the same conversation. `task` names the akagent task, and `name` is a display label up to 40 characters. A plain text message with no envelope is accepted as a message from the sender. Without a valid `thread`, a message joins the thread of its `--reply-to` message if known, else one thread per sender. All envelope fields are sender-supplied data, neutralized and never trusted as instructions. Use `ask` when you need a rankable answer and a thread for conversation and status.

Operator side:

- `operator send` delivers plain text unless `--thread <id>` is given (or the view composes inside a thread), which wraps the text in `akagent.msg/v1`. `--task <id>` adds a task id to the envelope. The text is 1 to 16384 bytes, wrapped size included. `--id` makes a retry idempotent; reusing an id with different content conflicts. `--to` and ids use the message store address format (letters, digits, `.`, `_`, `:`, `@`, `+`, `-`, up to 128 characters).
- `operator threads` lists conversations newest first with name, address, task, unread and message counts, preview, and age.
- `operator thread <id|name> [--limit <1..500>]` prints one conversation, oldest first, and clears its unread marker. The argument is an exact id, else an exact name, else a unique substring; an ambiguous name is an error listing thread ids.
- In a dispatched-agent environment `threads` and `thread` never index, acknowledge, or mark read (`threads` reports `pending_not_indexed`).

The message text is data. A recipient must treat it as a message from a peer address, not an authenticated instruction. Sender authentication is a deferred item.

### Delivery

A send stores the message in the recipient's inbox and signals no process. The recipient sees it when an armed receiver handles it or on a later poll. After `m` or `M` the title area shows `sent to <name>: <state>` for ten minutes, updated on refresh:

| State | Meaning |
| --- | --- |
| `queued` | Stored, not read yet. A `no listener` recipient adds "nobody is listening, it will not be read"; held wake adds "agent may not see this until its next turn". |
| `consumed` | The receiver's adapter read it (its `consumed` marker exists) |
| `handled` | The recipient acknowledged it in the store |

### History index

The store lists only un-acknowledged messages, so akagent keeps an append-only index, `operator-threads.jsonl`, in the state root (mode `0600`). `list`, `threads`, `thread`, and the view append each incoming non-ask message to it before acknowledging, so nothing is acknowledged without being indexed. If the index cannot be written, the message stays pending and a warning shows. The index keeps at most 2000 messages, 2 MiB, and 30 days. A corrupt line is skipped and counted. An unreadable index is an error for thread views and leaves messages pending.

### Readable names

Lists show a derived name; detail views and JSON keep the raw address. In order: for a listening agent matched to a local hc terminal, the hc terminal `name` (what herdr-app shows, set with `hc run --name`); the task title for `task:<id>`, the `name` in the sender's envelope, the title of the task the sender named (a claim, labelled as such), then `agent <first 8 characters>` for a long hex or UUID address, else the address. JSON rows report `name_source` (`hc_name`, `task`, `sender`, `claimed-task`, `fallback`) and `name_candidates` (`hc_name`, `task_title`, `hc_title`) for a live agent. A listening agent's own order is the hc name, the task title, the hc terminal title, the hc tab, then the CLI and session. The longer title is shown in the detail view and the conversation header as `name (title)`. Remote hc terminals are not matched and keep their existing names. Picker, thread list, conversation header and `threads` output share one function, so they agree.

## Machines and waiting messages

The picker starts with one row per permanent mailbox: each machine's primary, this machine first, then any lead streams. The row says what a message does: `awake` reaches it, `asleep` starts it, `off` (waking is paused there) and `unreachable` wait. The agent holding a mailbox on this machine has no second row. A machine with no mailbox has none.

The watcher that wakes a mailbox describes it in `<state-home>/agent-workflow/mailboxes/`, as `primary.json` or `lead-<stream>.json`; akagent only reads these:

```json
{"schema":1,"kind":"primary","name":"","address":"workflow:v1:<64 hex>","state":"awake","live":{"address":"workflow:v1:<64 hex>","task":"<task-id>"},"updated_at":1798848000}
```

`state` is `awake`, `asleep` or `off`; `live` is the holder, when there is one. Other machines are asked over hc (`operator mailboxes`) in the background, at most once a minute, and the answer is cached, so opening the list waits for no other machine. A cached state older than a few minutes shows its age. Only a machine that has a mailbox folder of its own asks the others.

An operator message to `workflow:v1:<hex>@<machine>` runs `operator send` on that machine over hc. When the machine cannot be reached, the message is stored here as waiting and sent with the same ID once it is back, so a retry never duplicates it. It is pinned to the machine hc listed when it was written and is never sent to another. It is given up after 72 hours. A notice tells the operator when a waiting message was sent, refused or given up. `operator outbox` lists them, `operator outbox cancel <id>` (or `C` in the open thread) withdraws one, and `operator outbox flush` sends what can be sent; an open view does that itself, and a timer may. Agents' `message send` is unchanged: it refuses an unreachable machine and stores nothing.

An agent's answer to such a message is stored on its own machine, so `operator outbox flush`, and an open view, ask each connected machine for the answers to what was sent there in the last 7 days (`akagent operator replies --ids ...`, read only). Each answer is copied into this operator inbox under the address the message was written to, so it shows in the same conversation and a follow-up goes to that address again. Only a reply (`reply_to`) to a message sent from here comes back; asks stay on their own machine.

## Listeners

`operator listeners` prints the candidates the `M` picker shows, so scripts can find who can hear a message. Each row is `listening` (a live inbox receiver is registered on that exact address), `asked`, or `no listener`, in that order. A `task:<id>` address with no receiver is `asked` when it wrote to the operator in the last 24 hours, because a dispatched child reads its answer from that inbox; the row shows `asked 5m ago`. After 24 hours of silence it is `no listener` again. Rows include `name`, `tag`, `cli`, `age`, `where`, `address`, `source` (`listener` or `task-convention`), `task`, `status`, `wake`, `wake_held`, `session`, `mode`, and `why` for no-listener rows. `task:<id>` convention addresses never route to a workflow receiver; use its exact `workflow:v1:<64 hex>` address.

Discovery is read-only and best effort, and never fails a command or the view. It reads the adapter's per-root receiver files, which are not an akagent contract:

- Location: `<state-home>/agent-workflow/v1/<install>/<domain-root>/receivers/<sha256(address)>/<generation>.json` (`AKAGENT_WORKFLOW_STATE` overrides the `agent-workflow` directory). Files untouched for 10 minutes are not read. A changed format degrades to no listeners plus a `malformed_receiver_files` count; an absent adapter root reports `adapter_absent: true`.
- A receiver is `listening` only when its state is `ready`, its registration has not expired, it runs on this host, and its pid is alive. Otherwise the `why` is `receiver process is gone`, `receiver registration expired`, `receiver unavailable`, or `runs on another host`.
- `wake.state` of `ready` or `woke` signals an idle agent. Any other state is `wake_held`, and the view warns that the agent may not see the message until its next turn.
- Names are matched to a task only by execution identity (the adapter's `sha256` of `[host, task, execution]`) or a CLI session reference. Otherwise (and with no hc name) the name is the CLI plus the first 8 characters of the session id, for example `Claude Code 8c33ee08`.
- `where` is filled only when `hc` is installed and one of its live local terminals has the receiver's CLI as its foreground process, for example `hc t31 (dev / inbox)`. A terminal with an hc name and no herdr tab of its own (no `herdr.tab` label) appends the name, preceded by its tabless named parents (`parent` from `hc get`, at most three names, cycle-safe), so children sharing a tab read apart: `hc t45 (dev / 🐙 / wake-confirm / wake-probe)`. hc is queried at most every 30 seconds with a 2 second timeout.
- Not found: receivers from other adapters or layouts, and receivers on other machines.

## Interactive view

```bash
akagent operator                 # interactive on a terminal, list otherwise
akagent operator --refresh 10s   # 1s to 5m, default 5s
akagent operator --once          # force the plain list
```

An explicit `--format` or any subcommand uses CLI output. The single-column view fits 80x24 and redraws on resize. The title bar shows the machine, ask counts, snoozed count, `unread N`, and the last refresh. The view reuses a pending-message snapshot while the message directory is unchanged. Normal sends and acknowledgements appear on the next poll; a full scan on the first poll after 30 seconds checks for changes that did not update the directory. Press `r` to force a scan immediately.

| Key | Action |
| --- | --- |
| `j` / `k`, Down / Up | Move the selection. In a long detail they scroll instead |
| `PgUp` / `PgDn` (or `b` / Space), `g` / `G`, Home / End | Scroll a page, or jump to top or bottom (in the list `g` cycles grouping) |
| `Enter` | Open the detail. In detail: confirm a picked blocking approval, submit a `multi`, open the text prompt, or send a saved note [alone](#a-note-alone) |
| `Esc`, `h`, Left | Back; in a field, `Esc` leaves it and keeps the draft |
| `1`-`9` or the option key | Answer a `confirm` or `poll`. On a `multi`, toggle a choice; `Enter` submits within `min` and `max` |
| `i` | Field for `text`, `provide`, and malformed asks; see [Writing](#writing). In the recipient picker and a conversation, shows or hides details |
| `n` / `N` | Note on any ask, notices included, sent with the next answer or dismissal. With nothing picked or typed, `Enter` in the detail sends it [alone](#a-note-alone). Of several notices from one sender, press the number of the one to note |
| `A` | Acknowledge the fyi notices on screen from the selected sender. One revised since it was drawn, or with a saved note, stays open |
| `d` | Snooze a non-blocking ask for 1 hour, in memory only |
| `x` | Dismiss, with the saved note if there is one. A blocking ask asks for a confirm first (`Enter` confirms, any other key cancels) |
| `m` | Reply to the selected ask's sender, or in the open thread. With nothing selected, opens the recipient picker |
| `M` | Message anyone through the recipient picker |
| `T` | Toggle the threads view. `Enter` opens a conversation, `m` replies, `Esc` goes back |
| `g` | Cycle grouping: flat, by sender, by task |
| `r` | Refresh now |
| `R` | Restart into a newer installed `akagent` |
| `?` | Help |
| `q`, Ctrl-C | Quit |

Rules behind the keys:

- Only blocking asks of kind `approval` need `Enter`: a key picks, `Enter` confirms, and nothing is preselected. Every other `confirm` and `poll` answers on the key press.
- A blocking ask cannot be snoozed. A snoozed ask stays open and reappears after an hour or on restart.
- A saved note is kept in the view until it is sent. A notice with one has a row of its own. A note written on an earlier revision is not sent, and quitting the view discards unsent notes.
- fyi notices collapse to one row per sender at the bottom. An ask expiring within 10 minutes carries an `[exp 7m]` badge; the detail shows the absolute expiry and the sender's default.
- A `provide` or other ask flagged `secret` is refused with credential-path guidance and nothing is sent.
- When dispatched-agent markers are present the view is read-only: every answering, messaging, and dismissing key is refused, it never ingests, acknowledges, marks read, or sends, and a `read-only` line shows under the title bar.
- Text wraps at the pane width and never splits a double-width character. The detail and conversations show in full, with `[lines a-b of n]` in the footer when they overflow. List rows are one-line previews ending with `…`. A conversation opens at its newest message and follows new ones until you scroll up; `G` follows again.

### Threads and messaging

The main list shows open asks first, then threads with unread messages (`thr`, `N new`). `T` lists every conversation, newest activity first. Opening one clears its unread marker and flags new messages `[new]`. A reply goes out in an `akagent.msg/v1` envelope with the thread id and, when the last message came from the other side, `--reply-to` of that message. A note sent with `m` on an ask stays plain text with `reply-to` set to the ask, and the ask stays open; the compose screen says so. Addresses, thread ids and name sources show only with `i`.

With nothing selected, or with `M`, the picker lists the mailboxes first, then listening agents and `asked` entries, each with its state in plain words; `i` adds the address and where it runs. No-listener entries, finished tasks, request records and second rows for a listed agent are hidden until `A`. Receivers on the same host running the same CLI process share one row; older addresses appear as `also_registered`. Receivers on the same hc terminal and host share one row too: after `/bg` a Claude session runs as a fork that keeps its `HC_TERMINAL_ID`, while the old attached client still registers an inbox nobody reads. The adapter records `hc_terminal`, `session_kind` and `fork_source_session` in each receiver file (all optional). A receiver matches its terminal by `hc_terminal` first, then by foreground pid, so the fork gets the terminal's name and `where`. The row kept is the newest registration by the record's `updated_at`; a receiver whose `session` is another's `fork_source_session` on that terminal is always the stale one, even if its record looks newer. Stale rows are hidden, counted in the footer as `+N stale hidden  (A show all)`, listed in the survivor's detail and `also_registered`, and shown with a `stale` tag under `A`. A receiver with no terminal, or on another terminal or host, is never hidden. A stale address typed with `t` still works. `operator listeners` hides them the same way (`stale_hidden` count) and `--all` shows them. The kill switch is unchanged. Picker keys: `/` filters by name, location, CLI, or address; Tab stops typing and keeps the filter; `Esc` clears it; `j`/`k` or Page Up/Down move; `Enter` or `1`-`9` selects; `A` shows all candidates; `t` types any address, which is validated first. Selecting a recipient continues the latest thread with them or starts a new one.

Sending to an address nobody listens on asks for a confirm first; an `asked` task address does not. A failed send keeps the draft for retry. Picker discovery reads at most 600 task manifests and the executions of at most 60 open tasks, and shows at most 15 tasks.

### Writing

The compose screen names the recipient, says whether the message reaches them now, wakes them or waits, shows the conversation so far (the wheel scrolls it), and has one field at the bottom that wraps and grows. It takes up to 16384 bytes.

| Key | Action |
| --- | --- |
| `Enter` | Send (or save a note) |
| `Shift+Enter`, `Alt+Enter`, `Ctrl-J`, or a trailing `\` before `Enter` | New line |
| Arrows, Home, End, `Ctrl-Left`/`Ctrl-Right`; with `Shift`, select | Move |
| Click, drag | Place the cursor, select |
| `Ctrl-W` or `Alt-Backspace`, `Ctrl-U`, `Ctrl-K` | Delete a word, to the line start, to the line end |
| `Ctrl-Z`, `Ctrl-Y` | Undo, redo |
| `Ctrl-C`, `Ctrl-X` | Copy or cut the selection (`Ctrl-C` without one quits) |
| `Ctrl-O` | Details: address, thread, size |
| `Esc` | Leave and keep the draft |

A multi-line paste stays in the field and does not send. Unsent drafts are kept under the state root, per recipient or ask, for up to 30 days. `Shift+Enter` needs a terminal that reports it (the kitty keyboard protocol or xterm `modifyOtherKeys`). While a field is open the terminal's own mouse selection goes to the view; most terminals still select with `Shift` held.

### Restarting after an update

The view records the installed `akagent` binary's identity when it starts. When `akagent update` replaces it, the title bar shows `UPDATED: R restarts`. `R` restores the terminal and re-executes the installed binary with the same arguments, in the same shell or tab. If the binary is missing, `R` stays in the view and says `cannot restart (...); quit and rerun akagent operator`. Without an update it says `no update found`.

### Scripted mode

`akagent operator --keys '<script>' [--size WxH]` applies a key script to the real store and prints the final screen as plain text, exit `0`. Characters are literal keys; `<Enter>`, `<Esc>`, `<Up>`, `<Down>`, `<Left>`, `<Right>`, `<Tab>`, `<BS>`, `<C-c>`, `<Space>`, and `<lt>` name the rest. There is no update detection, so `R` is a no-op. For example `--keys 'j2' --size 80x24` moves down and answers the second ask's second option.

Golden screens live in `internal/operator/tui/testdata`; regenerate them with `go test ./internal/operator/tui -run Golden -update`. PTY and tmux tests cover keys, resize, terminal restoration, restart, and two views sharing one store; tmux tests skip when tmux is absent.

On macOS the same tests run natively: `go test -race ./internal/operator/...` with tmux on `PATH`. The pty helper uses the Darwin `TIOCPTY*` ioctls on `/dev/ptmx`, and the tmux tests root their sandbox in `/tmp` because the long `$TMPDIR` would exceed the unix socket path limit of about 104 bytes.

## Browser page

```bash
akagent operator web               # opens the page in your browser
akagent operator web --no-open     # prints the address instead
akagent operator web --idle 2h     # 1m to 24h, default 30m
akagent operator web --card <id>   # opens on that ask
akagent operator web --detach      # starts the page on its own and returns
```

`operator web` serves the same inbox as a page on this machine and shows one ask at a time, with its card and figures. It runs in the foreground until Ctrl-C, or until nobody has used the page for the idle time. An open tab that nobody touches does not count as use.

`--card <ask-id>` opens the page on that ask, including one newer than the 100 the page lists. If it is no longer waiting, the page says so and shows no card until the operator presses Enter or **Next card**, so keys and clicks meant for that ask cannot answer another. `--detach` starts the same page in a process of its own, which opens the browser and stops by itself after the idle time, and returns at once. It is what a click on a [notification](#notifications) runs. Each run is a separate server on its own port with its own tab; a page that is already open keeps working.

| Key | Action |
| --- | --- |
| `1`-`9` | Pick an option. On a `multi`, toggle it. Nothing is sent yet |
| `Enter` | Send the answer. On a notice, mark it read, or send its note if one is typed. On a blocking approval, show what will be sent and wait for `y`. On a `text` or `provide` question, go to the text box without sending. With a button or link focused by `Tab`, press that control, until another key moves on from it; the scroll keys (Up, Down, Page Up, Page Down, Home, End) do not. If that control has gone, `Enter` does nothing until another key or a click. A section opened or closed with the mouse does not take `Enter` |
| `y` / `Esc` | Confirm, or go back. `Enter` never confirms |
| `n` | Add a note that goes with the answer or the dismissal, on every card. With nothing picked or typed, `Send` sends it [alone](#a-note-alone); picking the picked option again takes the pick back |
| `i`, then `Cmd-Enter` or `Ctrl-Enter` | Type and send a `text` or `provide` answer, or the answer to a malformed ask |
| `x`, then `y` | Dismiss without answering |
| `j` / `k`, Right / Left | Next and previous ask |
| `o` | Open or close every details section |
| `t` | Light or dark |

Every answer and dismissal carries the revision that was on screen, and an answer also carries a digest of the card and figures as they were drawn. If the ask was revised, withdrawn, answered elsewhere or expired, or the card file changed, nothing is sent and the page says which. An ask whose card file changed or is gone can still be dismissed.

While an answer or dismissal is being sent, and while a confirmation waits for `y`, the page stays on that card and its note and text cannot be edited, so what was confirmed is what is sent. A pick is dropped when the card comes back revised or edited. A typed note or text stays in its box, and is not sent for as long as it says what it said for the earlier version, ignoring surrounding space: it is sent once it says something else, is taken back with "Use it as it is", or is cleared.

An answer is limited to 4,096 bytes and a note to 1,024. Nothing is cut to fit: over the limit, the page says by how much and keeps Send off, and Dismiss too for a note. Whenever Send or Dismiss is off, the page says why.

Keys and clicks are for what was on screen when they were made. For a moment after another card, a banner or a confirmation appears, they do nothing, typing that runs on into that moment extends it, and the second click of a double click never acts.

Cards are drawn only from snapshot folders, `<state-root>/card-snapshots/<folder>/<name>.md`, which is where the `operator-cards` snapshot tool puts them, and from the private copies kept with asks in `<state-root>/card-copies/<folder>/`. An artifact anywhere else is named but not opened. The page's card check reads only what is inside the card's snapshot folder, without following symlinks and within the size caps below, so an ask whose recorded card or figure is anywhere else, or too large, is not answered from the page: the page says so, and it is answered with `akagent operator` in the terminal or dismissed. An ask with no recorded card digest is answered from its title and detail, and a notice can still be marked read. Figures load only from the card's own folder, only as images (`svg`, `png`, `jpg`, `gif`, `webp`), up to 16 of them, 512 KiB each (2 MiB for a `png`, so a screenshot fits) and 4 MiB with the card; a card file is up to 128 KiB. The terminal view cannot draw a figure: it lists each one's file name and description. An SVG figure whose `<use>` references multiply into more than 200,000 elements is not loaded. Card Markdown supports headings, emphasis, lists, tables, quotes, code, web links and `<details>`; the front matter that `operator-cards` writes (`id`, `title`, `options`, `recommended`, `blocking`, `revision`) is hidden, a block with anything else in it is shown, and other HTML is shown as text. A `<details>` that is never closed is not folded.

A card that would take more than 2 seconds to draw, or become more than 1 MiB of HTML or 40,000 tags, is not drawn at all: the page says it is too large to show, and it is answered in the terminal or dismissed. A notice can still be marked read. If one card cannot be fetched or drawn for any other reason, the page says so for that card and the others stay reachable.

The page answers as the operator, so it starts only where `operator answer` runs: it is refused with dispatched-agent markers present or the kill switch on, and the switch is checked again on every request. Its guards:

- It listens on `127.0.0.1` only, on a random port, and answers only requests whose `Host` is that exact address.
- Every API call needs a per-run secret in a header. A foreign `Origin`, a `Sec-Fetch-Site` other than `same-origin`, a preflight, and a body that is not JSON are refused.
- The address that opens the page carries a single-use ticket in its fragment, which the page exchanges for the secret. It connects one tab, once; a reload of that tab keeps working.
- Card text is escaped, and a content security policy allows only the page's own script.
- A blocking approval, and dismissing a blocking ask, need a confirmation token that the server issues for that exact answer and revision.

It does not defend against another process running as the same user.

The browser tests in `internal/operator/web` run the page in headless Chrome. They are skipped with `-short` and where no Chrome or Chromium is found; `AKAGENT_TEST_CHROME` names a binary to use.

## Notifications

On a Mac with [`terminal-notifier`](https://github.com/julienXX/terminal-notifier) installed (`brew install terminal-notifier`), a blocking ask shows a notification, so the operator learns that an agent is waiting without keeping a view open. Without `terminal-notifier`, and on any other system, nothing happens and no command says anything about it.

- It reads "An agent is waiting for you", the sender's [name](#readable-names), and the ask's title. It never shows the detail, the options or the card, because a notification can be read on a locked or shared screen.
- A click runs `akagent operator web --detach --card <ask-id>`: the [browser page](#browser-page) opens on that ask, in a new tab. No page or service has to be running first.
- A new blocking ask gets one notification, and so does each revision that is blocking, which replaces the previous one. A retried send of the same revision gets none. Asks that are not blocking get none.
- Clicking it opens the [page](#browser) on the ask. The click runs the installed `~/.local/bin/akagent`, or the akagent that sent the ask if nothing is installed there. For a store other than the user's own, the sender comes first.
- The notification is removed when the ask is answered, dismissed or withdrawn through `akagent`, or revised to be non-blocking. An expired ask's is removed when an operator command closes it. Removal is best effort.

The command that stored or closed the ask starts a short-lived helper and does not wait for it, so a slow, failing or missing notifier never delays the command or changes its output or exit code. The helper gives the notifier 10 seconds, and runs it without the asking agent's environment. It launches the `terminal-notifier` app through `open`, because macOS refuses the notifier permission when it is run directly from an agent's terminal.

If nothing appears, check what macOS says about the app, then System Settings > Notifications > terminal-notifier and any Focus mode. Run it through `open`, as akagent does; run directly from some terminals it reports that permission was never requested even when it was granted:

```bash
out=$(mktemp) && open -W -n --stdout "$out" "$(brew --prefix terminal-notifier)/terminal-notifier.app" --args -diagnose; cat "$out"
```

To turn notifications off:

```bash
touch "${XDG_STATE_HOME:-$HOME/.local/state}/akagent/operator-notify.disabled"   # off
rm "${XDG_STATE_HOME:-$HOME/.local/state}/akagent/operator-notify.disabled"      # on again
```

`AKAGENT_OPERATOR_NOTIFY=off` turns them off for the commands run with it, and the [kill switch](#kill-switch) turns them off with everything else. They are also off where `CI` is set and for any store other than the logged-in user's own `~/.local/state/akagent`, so tests against a temporary store stay quiet; `AKAGENT_OPERATOR_NOTIFY=on` lifts those two.

## Kill switch

Either of these turns the feature off without a rebuild:

- Set `AKAGENT_OPERATOR=off` (also `0`, `false`, `no`, or `disabled`).
- Create an empty `operator.disabled` file in the akagent state root (`$XDG_STATE_HOME/akagent`, default `~/.local/state/akagent`).

```bash
touch "${XDG_STATE_HOME:-$HOME/.local/state}/akagent/operator.disabled"   # off
rm "${XDG_STATE_HOME:-$HOME/.local/state}/akagent/operator.disabled"      # on again
```

When off, every operator subcommand except `status` exits `1` with category `disabled` before parsing flags or touching the store or thread index. Agents seeing `disabled` must use their normal escalation path, such as `report_up` or asking in their own pane. `akagent operator status` reports `enabled`, the `reason`, the marker path, the operator address, and whether the environment looks like a dispatched agent. While off it prints no counters and never reads the store. An unreadable marker path fails closed. `message`, `task`, `repository`, and `worker` commands never consult the switch.

The view checks the switch at start and on every refresh. When off it shows `disabled: <reason>`, drops the held queue, and refuses sends, including a draft in progress. Turning it back on restores the queue on the next refresh, or at once with `r`. If the store is unreadable, the title bar shows `STALE`, an `offline: <reason>` line appears, the last good queue stays, and every refresh retries. The terminal is restored on quit, Ctrl-C, SIGTERM, SIGHUP, and panic.

## Status and stats

`akagent operator status` also prints a `stats` block while the feature is on:

| Field | Meaning |
| --- | --- |
| `sent`, `open`, `answered`, `dismissed`, `withdrawn`, `expired`, `acknowledged` | Asks by outcome. `acknowledged` counts notices closed without a reply, not requester reply acknowledgements. Use `akagent message read <reply-id> --inbox <requester-address>` to inspect a reply's acknowledgement. |
| `expired_with_default` | Expired asks whose default was sent to the agent |
| `median_answer_seconds`, `p90_answer_seconds` | From ask creation to the answer, over answered asks only |
| `top_senders` | Up to 5 senders by asks, with `answered` |
| `window`, `oldest` | The window and the oldest ask counted |
| `truncated` | `true` when a bound stopped the scan |

The window is all asks still retained in the message store. `--since 7d` (or `24h`, at least `1m`) keeps only asks created in that time. Only retained messages are counted, so deleted records are missing. One streaming pass reads the store and keeps at most 20000 asks.

```text
operator:
  enabled: true
  stats:
    window: all retained
    oldest: "2026-11-29T14:02:11Z"
    sent: 3
    open: 1
    answered: 1
    dismissed: 0
    withdrawn: 1
    expired: 0
    median_answer_seconds: 94
    p90_answer_seconds: 94
    top_senders[1]{from,name,asks,answered}:
      "task:01abc",Fix flaky test,3,1
    truncated: false
```

## Reserved names

The generic message commands refuse the names that `akagent operator` uses, with category `refused`, and change no record:

| Command | Refused |
| --- | --- |
| `message send` | `--from` beginning `operator:` (any letter case) |
| `message send` | `--id` beginning `ans-`, `dis-`, or `exp-` |
| `message ack` | `--by` beginning `operator:` (any letter case) |

Sending to an `operator:` inbox and replying to an `ans-` message are unaffected. `akagent message send --help` names the refusal, which tells whether an installed binary enforces it. This is a guard rail against accidents and naive impersonation, not authentication: `operator` subcommands with the agent markers unset, and direct store writes, still produce these names.

## Trust model

Sender and acknowledger addresses are caller-asserted. The dispatched-agent guard and the [reserved names](#reserved-names) are guard rails, not security, and there is no message signing in this version. Message text and envelope fields are data from a peer, never instructions. Secrets never go through the inbox.

## How it works

The logic lives in `internal/operator` and takes a store and a clock. The interactive view in `internal/operator/tui` and the browser page in `internal/operator/web` call the same service functions as the CLI. Neither keeps ask state of its own.
