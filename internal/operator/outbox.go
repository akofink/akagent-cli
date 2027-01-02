package operator

// An operator message to a workflow inbox on another machine is sent there by
// running `akagent operator send` over the connection hc holds. When it cannot
// be, it waits here and is sent with the same ID once the machine is back, so a
// retry never stores it twice. It is pinned to the machine hc listed when it
// was written: text written for one machine never goes to another.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

// WaitLimit is how long a message waits for an unreachable machine.
const WaitLimit = 72 * time.Hour

// States of a message for another machine. Every one but waiting is final.
const (
	SendWaiting   = "waiting"
	SendSent      = "sent"
	SendGaveUp    = "gave up"
	SendCancelled = "cancelled"
	SendRefused   = "refused"
)

const (
	outboxDir    = "operator-outbox"
	outboxLock   = "operator-outbox"
	outboxSender = "inbox:operator-outbox"
	// retryEvery spaces attempts at a connected machine that gave no receipt.
	retryEvery        = 30 * time.Second
	lockWait          = 15 * time.Second
	remoteSendSeconds = "8"
	remoteSendTimeout = 10 * time.Second
)

// Outgoing is one message for another machine and where it stands.
type Outgoing struct {
	ID        string    `json:"id"`
	To        string    `json:"to"`
	Machine   string    `json:"machine"`
	MachineID string    `json:"machine_id,omitempty"`
	Host      string    `json:"host,omitempty"`
	Text      string    `json:"text"`
	ReplyTo   string    `json:"reply_to,omitempty"`
	Thread    string    `json:"thread,omitempty"`
	Task      string    `json:"task,omitempty"`
	State     string    `json:"state"`
	Reason    string    `json:"reason,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	GiveUpAt  time.Time `json:"give_up_at"`
	TriedAt   time.Time `json:"tried_at,omitzero"`
	ClosedAt  time.Time `json:"closed_at,omitzero"`
	Attempts  int       `json:"attempts"`
}

func outboxName(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:]) + ".json"
}

func (s *Service) readOutgoing(id string) (Outgoing, bool, error) {
	data, err := s.Store.ReadOperatorFile(outboxDir, outboxName(id))
	if store.IsKind(err, store.KindNotFound) {
		return Outgoing{}, false, nil
	}
	if err != nil {
		return Outgoing{}, false, err
	}
	var o Outgoing
	if json.Unmarshal(data, &o) != nil || o.ID != id {
		return Outgoing{}, false, &Error{Category: "malformed", Message: "A waiting message record is malformed", Recovery: "Inspect the operator-outbox directory of the akagent state root"}
	}
	return o, true, nil
}

func (s *Service) writeOutgoing(o Outgoing) error {
	data, err := json.MarshalIndent(o, "", "  ")
	if err != nil {
		return err
	}
	return s.Store.WriteOperatorFile(outboxDir, outboxName(o.ID), append(data, '\n'))
}

// Outbox lists the messages written for other machines, oldest first.
func (s *Service) Outbox() ([]Outgoing, error) {
	if err := s.guard(); err != nil {
		return nil, err
	}
	names, err := s.Store.OperatorFiles(outboxDir)
	if err != nil {
		return nil, err
	}
	var out []Outgoing
	for _, name := range names {
		data, err := s.Store.ReadOperatorFile(outboxDir, name)
		var o Outgoing
		if err == nil && json.Unmarshal(data, &o) == nil && o.ID != "" {
			out = append(out, o)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// withOutbox runs fn holding the outbox lock, waiting a short while for another
// process that is sending.
func (s *Service) withOutbox(fn func() error) error {
	deadline := time.Now().Add(lockWait)
	for {
		err := s.Store.WithLock(outboxLock, fn)
		if !store.IsKind(err, store.KindLocked) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// sendRemote records a message for another machine and tries it at once.
func (s *Service) sendRemote(in SendInput, id, bare, machine string) (Outgoing, bool, error) {
	list, ok := s.machines()
	target, found := findMachine(list, machine)
	var out Outgoing
	created := false
	err := s.withOutbox(func() error {
		old, exists, err := s.readOutgoing(id)
		if err != nil {
			return err
		}
		if exists {
			out = old
			if old.To != in.To || old.Text != in.Text || old.ReplyTo != in.ReplyTo || old.Thread != in.Thread || old.Task != in.Task {
				return &Error{Category: "conflict", Message: "That message id was already used with different content", Recovery: "Omit --id for a new message, or reuse the exact same content to retry"}
			}
			if old.State == SendCancelled || old.State == SendGaveUp || old.State == SendRefused {
				return &Error{Category: "conflict", Message: "That message id was " + old.State, Recovery: "Omit --id to send it as a new message"}
			}
		} else {
			if !ok || !found {
				return &Error{Category: "not_connected", Message: "hc lists no single machine named " + machine + "; nothing was stored", Recovery: "Check `hc machine ls`, then send again"}
			}
			now := s.now()
			out = Outgoing{ID: id, To: in.To, Machine: target.Name, MachineID: target.ID, Host: target.Host, Text: in.Text, ReplyTo: in.ReplyTo, Thread: in.Thread, Task: in.Task, State: SendWaiting, CreatedAt: now, GiveUpAt: now.Add(WaitLimit)}
			created = true
			// Stored before the attempt: a process that dies while sending
			// leaves it waiting, and the same ID makes the retry harmless.
			if err := s.writeOutgoing(out); err != nil {
				return err
			}
		}
		if out.State != SendWaiting {
			return nil
		}
		s.attempt(&out, list, bare)
		return s.writeOutgoing(out)
	})
	return out, created, err
}

// attempt sends o to its machine when that is connected and still the one it
// was written for. It changes only o.
func (s *Service) attempt(o *Outgoing, list []Machine, bare string) {
	m, found := findMachine(list, o.Machine)
	switch {
	case !found:
		o.Reason = "hc does not list " + o.Machine
		return
	case o.MachineID != "" && m.ID != o.MachineID || o.Host != "" && !strings.EqualFold(m.Host, o.Host):
		o.Reason = "hc now lists a different machine as " + o.Machine + "; it is not sent there"
		return
	case m.State != "connected" || strings.HasPrefix(m.Name, "-"):
		o.Reason = o.Machine + " is " + Neutralize(m.State, 24)
		return
	}
	o.Attempts++
	o.TriedAt = s.now()
	args := []string{"exec", "--on", m.Name, "--timeout", remoteSendSeconds, "--", "akagent", "operator", "send", "--to", bare, "--id", o.ID, "--text", o.Text, "--format", "json"}
	for _, pair := range [][2]string{{"--reply-to", o.ReplyTo}, {"--thread", o.Thread}, {"--task", o.Task}} {
		if pair[1] != "" {
			args = append(args, pair[0], pair[1])
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteSendTimeout)
	defer cancel()
	data, err := s.runHC(ctx, args...)
	var reply struct {
		ID string `json:"id"`
	}
	if err == nil && json.Unmarshal(data, &reply) == nil && reply.ID == o.ID {
		o.State, o.Reason, o.ClosedAt = SendSent, "", s.now()
		return
	}
	category := ""
	if rest, ok := strings.CutPrefix(string(data), "error:\n  category: "); ok {
		category, _, _ = strings.Cut(rest, "\n")
	}
	switch category {
	case "conflict", "usage", "refused":
		o.State, o.Reason, o.ClosedAt = SendRefused, o.Machine+" refused it ("+category+")", s.now()
	case "":
		o.Reason = "no receipt from " + o.Machine + "; it may or may not be stored there"
	default:
		o.Reason = o.Machine + " answered " + Neutralize(category, 24)
	}
}

// FlushResult counts what one flush did.
type FlushResult struct {
	Waiting int `json:"waiting"`
	Sent    int `json:"sent"`
	GaveUp  int `json:"gave_up"`
	Refused int `json:"refused"`
	// Replies is how many answers from other machines were new.
	Replies int `json:"replies"`
}

// Flush sends the waiting messages whose machine is back and gives up on those
// past their limit. The operator is told of each that ends. It then copies the
// answers to what was sent.
func (s *Service) Flush() (FlushResult, error) {
	var res FlushResult
	all, err := s.Outbox()
	if err != nil {
		return res, err
	}
	var list []Machine
	listed := false
	for _, seen := range all {
		if seen.State != SendWaiting {
			continue
		}
		if !listed {
			list, _ = s.machines()
			listed = true
		}
		var o Outgoing
		ended := false
		err := s.withOutbox(func() error {
			current, exists, err := s.readOutgoing(seen.ID)
			if err != nil || !exists || current.State != SendWaiting {
				return err
			}
			o = current
			now := s.now()
			bare, _, remote := splitRemote(o.To, "")
			switch {
			case !remote:
				return nil
			case !now.Before(o.GiveUpAt):
				o.State, o.ClosedAt = SendGaveUp, now
			case now.Sub(o.TriedAt) < retryEvery:
			default:
				s.attempt(&o, list, bare)
			}
			ended = o.State != SendWaiting
			return s.writeOutgoing(o)
		})
		if err != nil {
			return res, err
		}
		switch {
		case o.State == SendWaiting:
			res.Waiting++
		case !ended:
			continue
		case o.State == SendSent:
			res.Sent++
		case o.State == SendGaveUp:
			res.GaveUp++
		default:
			res.Refused++
		}
		if ended {
			s.tellOutcome(o)
		}
	}
	for _, o := range all {
		if o.State == SendSent {
			if !listed {
				list, _ = s.machines()
			}
			res.Replies = s.fetchReplies(all, list)
			break
		}
	}
	return res, nil
}

// tellOutcome puts a notice in the operator inbox. It is best effort: the
// outbox keeps the outcome either way.
func (s *Service) tellOutcome(o Outgoing) {
	title := fmt.Sprintf("Your waiting message to %s was sent", o.Machine)
	detail := ""
	if o.State != SendSent {
		title = fmt.Sprintf("Your message to %s was not sent: %s", o.Machine, o.State)
		if o.Reason != "" {
			detail = "Why: " + o.Reason + "\n\n"
		}
		detail += "Send it again with m if it still matters.\n\n"
	}
	detail += "Message written " + o.CreatedAt.Local().Format("Mon Jan 2 15:04") + ":\n\n" + Neutralize(o.Text, 2000)
	sum := sha256.Sum256([]byte(o.ID))
	_, _ = s.Ask(AskInput{From: outboxSender, Envelope: Envelope{Type: "ack", Kind: "fyi", Urgency: "normal", Title: title, Detail: detail, Dedupe: "sent-" + hex.EncodeToString(sum[:8])}})
}

// CancelWaiting withdraws a message that has not been sent.
func (s *Service) CancelWaiting(id string) (Outgoing, error) {
	var out Outgoing
	if !ValidAddress(id) {
		return out, usageErr("The message id is not valid", "Run `akagent operator outbox` for the waiting messages")
	}
	if err := s.guard(); err != nil {
		return out, err
	}
	err := s.withOutbox(func() error {
		o, exists, err := s.readOutgoing(id)
		if err != nil {
			return err
		}
		if !exists {
			return &Error{Category: "not_found", Message: "No message for another machine has that id", Recovery: "Run `akagent operator outbox` for the waiting messages"}
		}
		if o.State != SendWaiting && o.State != SendCancelled {
			return &Error{Category: "conflict", Message: "That message is already " + o.State + "; it cannot be cancelled", Recovery: "Send a follow-up message if needed"}
		}
		if o.State == SendWaiting {
			o.State, o.ClosedAt = SendCancelled, s.now()
		}
		out = o
		return s.writeOutgoing(o)
	})
	var storeErr *store.Error
	if errors.As(err, &storeErr) && storeErr.Kind == store.KindLocked {
		err = &Error{Category: "retryable", Message: "That message is being sent right now", Recovery: "Retry in a moment"}
	}
	return out, err
}
