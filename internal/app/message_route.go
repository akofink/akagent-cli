package app

// A workflow inbox address may end "@<machine>". `message send` delivers such a
// message by running `akagent message send` on that machine, over the
// connection hc already holds. It passes --from-machine, so that machine marks
// the sender's address with this one's name and the recipient can answer the
// same way; an older build there refuses the flag and stores nothing. The
// sender stays a peer: a routed message never carries a bare workflow address
// as its sender, so it cannot match an address the recipient trusts. A reply
// that cannot travel back this way is collected: see message_collect.go.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/akofink/akagent-cli/internal/derived"
	"github.com/akofink/akagent-cli/internal/store"
)

var (
	workflowAddressPattern = regexp.MustCompile(`^(workflow:v1:[0-9a-f]{64})(?:@([A-Za-z0-9][A-Za-z0-9._-]*))?$`)
	machineNamePattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

var (
	messageRunner   derived.Runner = derived.CommandRunner{}
	messageHostname                = os.Hostname
)

// Both bounds together stay under the 15 seconds the inbox adapters allow a send.
const (
	machineListTimeout = 3 * time.Second
	remoteSendSeconds  = "8"
	remoteSendTimeout  = 10 * time.Second
)

func shortHost(host string) string {
	name, _, _ := strings.Cut(host, ".")
	return name
}

// splitRemoteRecipient returns the bare address and the other machine it names.
// An address naming this machine, or no machine, returns an empty machine.
func splitRemoteRecipient(to string) (string, string) {
	match := workflowAddressPattern.FindStringSubmatch(to)
	if match == nil || match[2] == "" {
		return to, ""
	}
	if own, err := messageHostname(); err == nil && strings.EqualFold(match[2], shortHost(own)) {
		return match[1], ""
	}
	return match[1], match[2]
}

// Another sender name could equal one the recipient trusts, such as its
// launcher's, and a reply to it would stay on the recipient's machine.
const (
	unmarkableSender         = "A message between machines needs a workflow:v1: sender; nothing was sent"
	unmarkableSenderRecovery = "Send with your own workflow inbox address as --from"
)

// markedSender marks a workflow sender with machine, replacing any mark it came
// with.
func markedSender(from, machine string) string {
	match := workflowAddressPattern.FindStringSubmatch(from)
	if match == nil {
		return from
	}
	return match[1] + "@" + machine
}

// connectedMachine is the name hc uses for machine and its host name, matched by
// hc's name first and then by the host name. A non-empty third result says why
// there is none to use.
func connectedMachine(machine string) (string, string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), machineListTimeout)
	defer cancel()
	data, err := messageRunner.Run(ctx, "hc", "machine", "ls", "--json")
	var listing struct {
		Machines []struct {
			Name  string `json:"name"`
			Host  string `json:"host"`
			State string `json:"state"`
		} `json:"machines"`
	}
	if err != nil || json.Unmarshal(data, &listing) != nil {
		return "", "", "hc cannot list machines here"
	}
	var byName, byHost []int
	for index, entry := range listing.Machines {
		if strings.EqualFold(entry.Name, machine) {
			byName = append(byName, index)
		} else if strings.EqualFold(shortHost(entry.Host), machine) {
			byHost = append(byHost, index)
		}
	}
	if len(byName) == 0 {
		byName = byHost
	}
	switch {
	case len(byName) == 0:
		return "", "", "hc has no machine of that name here"
	case len(byName) > 1:
		return "", "", "hc has more than one machine of that name here"
	}
	entry := listing.Machines[byName[0]]
	if entry.State != "connected" {
		return "", "", "hc reports it " + entry.State
	}
	if entry.Name == "" || strings.HasPrefix(entry.Name, "-") {
		return "", "", "hc has no usable name for it"
	}
	return entry.Name, entry.Host, ""
}

// messageSendRemote delivers values to the bare address on machine. The text
// travels as one argument with no shell between this process and that one.
func messageSendRemote(stdout io.Writer, values map[string]string, to, machine, format string) int {
	if !workflowAddressPattern.MatchString(values["--from"]) {
		return writeError(stdout, "refused", unmarkableSender, false, unmarkableSenderRecovery)
	}
	name, _, reason := connectedMachine(machine)
	if reason != "" {
		if held, code := holdReply(stdout, values, to, machine, format); held {
			return code
		}
		return writeError(stdout, "not_connected", fmt.Sprintf("Cannot reach machine %s: %s; nothing was sent", machine, reason), false,
			"Keep the message; retry with the same --id once `hc machine ls` shows that machine connected")
	}
	own, err := messageHostname()
	if err != nil {
		return writeError(stdout, "internal", "Cannot read this machine's host name; nothing was sent", false, "Fix the host name and retry")
	}
	args := []string{"exec", "--on", name, "--timeout", remoteSendSeconds, "--env", collectEnv + "=1", "--", "akagent", "message", "send",
		"--to", to, "--from", values["--from"], "--from-machine", shortHost(own), "--id", values["--id"], "--text", values["--text"], "--format", "json"}
	for _, flag := range []string{"--reply-to", "--artifact"} {
		if values[flag] != "" {
			args = append(args, flag, values[flag])
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteSendTimeout)
	defer cancel()
	data, runErr := messageRunner.Run(ctx, "hc", args...)
	if runErr != nil && strings.HasPrefix(string(data), "error:\n  category: usage\n") && strings.Contains(string(data), "Usage: akagent message send") {
		return writeError(stdout, "outdated", "akagent on machine "+machine+" is too old to take a message from another machine; nothing was stored", false,
			"Run `akagent update` there, then retry with the same --id")
	}
	// Any other refusal there is already the error this command would print.
	if runErr != nil && strings.HasPrefix(string(data), "error:\n  category: ") {
		if _, err := stdout.Write(data); err != nil {
			return 1
		}
		return 1
	}
	inbox := workflowAddressPattern.FindStringSubmatch(values["--from"])[1]
	var reply messageSendResult
	if runErr != nil || json.Unmarshal(data, &reply) != nil || reply.Message.ID != values["--id"] {
		// It may be stored there and answered, so look for a held answer. A
		// failure to record that is covered by the retry asked for here.
		_ = expectReply(inbox, name, replyCollected)
		return writeError(stdout, "unconfirmed", "No receipt from machine "+machine+"; the message may or may not be stored there", true,
			"Retry with the same --id and the same content; a stored message is not duplicated")
	}
	reply.Message.To = values["--to"]
	switch {
	case reply.Reply == "":
		reply.Reply = replyDirectOnly
		reply.Notice = "akagent on machine " + machine + " cannot hold a reply: one arrives only if that machine's hc lists this one. Run `akagent update` there"
	case reply.Reply != replyDirect && reply.Reply != replyCollected:
		reply.Reply = replyDirectOnly
	case expectReply(inbox, name, reply.Reply) != nil:
		reply.Reply = replyDirectOnly
		reply.Notice = "This machine could not record where to collect a reply; retry the same send"
	}
	return writeMessageFormat(stdout, reply, format)
}

// holdReply stores a reply to a sender this machine cannot reach, when that
// sender's machine collects held replies. It reports whether it wrote a result.
func holdReply(stdout io.Writer, values map[string]string, to, machine, format string) (bool, int) {
	// Opening the store creates it, which a send that fails must not do.
	if !store.HasCollect() {
		return false, 0
	}
	state, err := openMessageStore()
	if err != nil || !collectsThere(state, to, machine) {
		return false, 0
	}
	message := store.Message{ID: values["--id"], To: heldInbox(to, machine), From: workflowAddressPattern.FindStringSubmatch(values["--from"])[1],
		Text: values["--text"], ReplyTo: values["--reply-to"], Artifact: values["--artifact"], CreatedAt: time.Now().UTC()}
	created, result, err := state.CreateMessage(message)
	if err != nil {
		return true, messageError(stdout, err)
	}
	view := presentMessage(result)
	view.To = values["--to"]
	return true, writeMessageFormat(stdout, messageSendResult{Message: view, Created: created, Held: true,
		Notice: "Stored here; machine " + machine + " collects it when the recipient next checks its inbox"}, format)
}
