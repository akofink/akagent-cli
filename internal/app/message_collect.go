package app

// A machine that was reached over hc may have no way back: its own hc does not
// list the sender's. Its reply is then stored there, addressed to the sender's
// marked address, and the sender's machine collects it over the connection it
// already has, when the sender next checks its inbox. Both halves are recorded:
// the sending machine notes where it expects replies from, and the answering
// machine notes which senders collect, so it never holds a reply nobody will
// fetch. An address that sent nothing to another machine costs nothing.

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

const (
	// collectEnv tells the other machine that this build collects held replies.
	// It is an environment variable so that an older build there ignores it.
	collectEnv = "AKAGENT_COLLECTS"
	// noCollectEnv is set by a check with too short a deadline to wait for
	// another machine; a later check collects.
	noCollectEnv = "AKAGENT_NO_COLLECT"

	replyDirect     = "direct"
	replyCollected  = "collected"
	replyDirectOnly = "direct-only"

	// collectExpect is kept by the sender, collectOwed by the answering machine.
	collectExpect = "expect"
	collectOwed   = "owed"

	// How long after the last message a reply is still held and collected.
	collectFor = 7 * 24 * time.Hour
	// The shortest time between two looks at one machine, when a reply can only
	// be collected and when it could also arrive directly.
	collectEvery       = time.Minute
	collectEveryDirect = 10 * time.Minute

	// One collection stays under the 15 seconds the inbox adapters allow a check.
	collectBudget        = 9 * time.Second
	remoteCollectSeconds = "5"
)

var messageNow = time.Now

// noteSender records, on the answering machine, that address on machine
// collects held replies, and says which way a reply will travel.
func noteSender(state *store.Store, address, machine string) string {
	err := state.UpdateCollect(collectOwed, address, func(links map[string]store.CollectLink) {
		links[strings.ToLower(machine)] = store.CollectLink{Until: messageNow().Add(collectFor).UTC()}
	})
	if err != nil {
		return replyDirectOnly
	}
	if _, _, reason := connectedMachine(machine); reason != "" {
		return replyCollected
	}
	return replyDirect
}

// expectReply records, on the sending machine, that inbox may have a reply held
// on machine.
func expectReply(inbox, machine, reply string) error {
	state, err := openMessageStore()
	if err != nil {
		return err
	}
	return state.UpdateCollect(collectExpect, inbox, func(links map[string]store.CollectLink) {
		links[machine] = store.CollectLink{Direct: reply == replyDirect, Until: messageNow().Add(collectFor).UTC()}
	})
}

// collectsThere reports whether address on machine collects replies held here.
func collectsThere(state *store.Store, address, machine string) bool {
	links, err := state.ReadCollect(collectOwed, address)
	if err != nil {
		return false
	}
	link, ok := links[strings.ToLower(machine)]
	return ok && messageNow().Before(link.Until)
}

// collectReplies fetches replies held for inbox on the machines it wrote to. It
// never fails the check it is part of: what it cannot fetch stays there.
func collectReplies(state *store.Store, inbox string) {
	if os.Getenv(noCollectEnv) == "1" {
		return
	}
	match := workflowAddressPattern.FindStringSubmatch(inbox)
	if match == nil || match[2] != "" {
		return
	}
	links, err := state.ReadCollect(collectExpect, inbox)
	if err != nil || len(links) == 0 {
		return
	}
	now := messageNow()
	var due []string
	for machine, link := range links {
		every := collectEvery
		if link.Direct {
			every = collectEveryDirect
		}
		// One past Until stays until a look there succeeds after it: a reply
		// held in time is fetched however late this inbox is next checked.
		if now.Sub(link.Checked) >= every {
			due = append(due, machine)
		}
	}
	if len(due) == 0 {
		return
	}
	own, err := messageHostname()
	if err != nil {
		return
	}
	// Claimed before looking, so that two checks do not both go.
	err = state.UpdateCollect(collectExpect, inbox, func(links map[string]store.CollectLink) {
		for _, machine := range due {
			link := links[machine]
			link.Checked = now.UTC()
			links[machine] = link
		}
	})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), collectBudget)
	defer cancel()
	var finished []string
	for _, machine := range due {
		if collectFrom(ctx, state, inbox, heldInbox(inbox, shortHost(own)), machine) && !now.Before(links[machine].Until) {
			finished = append(finished, machine)
		}
	}
	if len(finished) > 0 {
		// Nothing is held there past Until, so this was the last look.
		_ = state.UpdateCollect(collectExpect, inbox, func(links map[string]store.CollectLink) {
			for _, machine := range finished {
				// Unless a send renewed it during the look.
				if !now.Before(links[machine].Until) {
					delete(links, machine)
				}
			}
		})
	}
}

// heldInbox is where a reply to address on machine waits to be collected. Both
// machines build it, so the name's case does not matter.
func heldInbox(address, machine string) string {
	return address + "@" + strings.ToLower(machine)
}

// collectFrom moves the replies held on machine under outbox into inbox. Each is
// acknowledged there only once it is stored here; storing one twice is a no-op.
// It reports whether everything held there is now stored here.
func collectFrom(ctx context.Context, state *store.Store, inbox, outbox, machine string) bool {
	name, host, reason := connectedMachine(machine)
	if reason != "" || ctx.Err() != nil {
		return false
	}
	peer := shortHost(host)
	if !machineNamePattern.MatchString(peer) {
		peer = name
	}
	remote := []string{"exec", "--on", name, "--timeout", remoteCollectSeconds, "--", "akagent", "message"}
	data, err := messageRunner.Run(ctx, "hc", append(remote, "listen", "--inbox", outbox, "--format", "json")...)
	var held messageListenResult
	if err != nil || json.Unmarshal(data, &held) != nil {
		return false
	}
	all := !held.HasMore
	for _, message := range held.Messages {
		// The other machine is a peer: it chooses neither the recipient nor a
		// sender or ID this machine gives a meaning to.
		if message.To != outbox || !workflowAddressPattern.MatchString(message.From) || isReservedReplyID(message.ID) {
			continue
		}
		if !storeCollected(state, inbox, markedSender(message.From, peer), peer, message) {
			all = false
			continue
		}
		// If this fails, the next look finds it stored and acknowledges it then.
		_, _ = messageRunner.Run(ctx, "hc", append(remote, "ack", message.ID, "--inbox", outbox, "--by", outbox)...)
	}
	return all
}

func storeCollected(state *store.Store, inbox, from, peer string, held messageView) bool {
	created, err := time.Parse(time.RFC3339Nano, held.CreatedAt)
	if err != nil {
		created = messageNow()
	}
	message := store.Message{ID: held.ID, To: inbox, From: from, Text: held.Text, ReplyTo: held.ReplyTo, Artifact: held.Artifact, CreatedAt: created}
	_, _, err = state.CreateMessage(message)
	if store.IsKind(err, store.KindConflict) {
		// Another message here already has that ID, which the sender could not
		// know. Keep both.
		message.ID += "@" + peer
		_, _, err = state.CreateMessage(message)
	}
	return err == nil
}
