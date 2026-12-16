package operator

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/akofink/akagent-cli/internal/store"
)

const (
	// WithdrawTag prefixes the JSON body of a withdraw message.
	WithdrawTag = "akagent.withdraw/v1 "
	// withdrawPrefix prefixes the id of a withdraw message: wd-<ask-id>.
	withdrawPrefix = "wd-"
	// MaxReasonBytes bounds a withdraw reason.
	MaxReasonBytes = MaxNoteBytes
	// SysWithdrawn marks a thread record that reports a withdrawn ask.
	SysWithdrawn = "withdrawn"
)

type withdrawBody struct {
	Ask    string `json:"ask"`
	Reason string `json:"reason,omitempty"`
}

func isWithdrawText(text string) bool { return strings.HasPrefix(text, WithdrawTag) }

func decodeWithdraw(text string) (withdrawBody, bool) {
	var b withdrawBody
	if !isWithdrawText(text) || json.Unmarshal([]byte(text[len(WithdrawTag):]), &b) != nil || b.Ask == "" {
		return withdrawBody{}, false
	}
	return b, true
}

// WithdrawInput is an agent's request to clear one of its own asks.
type WithdrawInput struct {
	// From is the sender address the ask was opened with.
	From   string
	AskID  string
	Reason string
}

// WithdrawResult reports the outcome of Withdraw. Status is withdrawn (the
// request is queued for the operator view), already_withdrawn (an idempotent
// retry), or already_closed (the ask was answered, dismissed, or expired).
type WithdrawResult struct {
	Status     string `json:"status"`
	ID         string `json:"id"`
	WithdrawID string `json:"withdraw_id,omitempty"`
	Operator   string `json:"operator"`
}

// Withdraw asks the operator side to close one of the caller's own asks as
// withdrawn. It sends wd-<ask-id> to the operator inbox with reply-to set to
// the ask. Nothing is ever sent to the asker. The same-sender check compares the
// caller's --from with the ask's original sender; that is a convention that
// prevents accidents, not security, because any process can claim any address.
func (s *Service) Withdraw(in WithdrawInput) (WithdrawResult, error) {
	if !strings.HasPrefix(in.AskID, "ask-") || len(in.AskID) > maxIDLen || !ValidAddress(in.AskID) {
		return WithdrawResult{}, usageErr("The ask id must be the id printed by `akagent operator ask`", "Use the exact ask id")
	}
	if !ValidAddress(in.From) {
		return WithdrawResult{}, usageErr("--from is not a valid address", "Use the sender address the ask was opened with")
	}
	if len(in.Reason) > MaxReasonBytes {
		return WithdrawResult{}, usageErr("--reason is limited to 1024 bytes", "Shorten the reason")
	}
	res := WithdrawResult{ID: in.AskID, Operator: s.Address, WithdrawID: withdrawPrefix + in.AskID}
	if err := s.guard(); err != nil {
		return WithdrawResult{}, err
	}
	ask, err := s.Store.ReadMessage(s.Address, in.AskID)
	if err != nil {
		var storeErr *store.Error
		if errors.As(err, &storeErr) && storeErr.Kind == store.KindNotFound {
			return WithdrawResult{}, &Error{Category: "not_found", Message: "No ask with that id is in the operator inbox", Recovery: "Check the id printed by `akagent operator ask`; nothing was sent"}
		}
		return WithdrawResult{}, err
	}
	if !isAskText(ask.Text) {
		return WithdrawResult{}, &Error{Category: "not_found", Message: "That id is not an ask", Recovery: "Use the id printed by `akagent operator ask`"}
	}
	if ask.From != in.From {
		return WithdrawResult{}, &Error{Category: "refused", Message: "Only the sender of an ask can withdraw it", Recovery: "Use the same --from address the ask was opened with; nothing was sent. This is a convention check, not security"}
	}
	if wd, rerr := s.Store.ReadMessage(s.Address, res.WithdrawID); rerr == nil && wd.From == in.From {
		res.Status = "already_withdrawn"
		s.askChanged(in.AskID, toItem(ask).Blocking)
		return res, nil
	}
	if ask.AckedAt != nil {
		res.Status, res.WithdrawID = "already_closed", ""
		return res, nil
	}
	text, merr := json.Marshal(withdrawBody{Ask: in.AskID, Reason: in.Reason})
	if merr != nil {
		return WithdrawResult{}, &Error{Category: "internal", Message: "Failed to encode the withdrawal", Recovery: "Retry the command"}
	}
	if _, _, cerr := s.Store.CreateMessageIfUnchanged(store.Message{ID: res.WithdrawID, To: s.Address, From: in.From, Text: WithdrawTag + string(text), ReplyTo: in.AskID, CreatedAt: s.now()}, ask); cerr != nil {
		var storeErr *store.Error
		if errors.As(cerr, &storeErr) && storeErr.Kind == store.KindConflict {
			wd, rerr := s.Store.ReadMessage(s.Address, res.WithdrawID)
			if rerr == nil && wd.From == in.From {
				res.Status = "already_withdrawn"
				return res, nil
			}
		}
		return WithdrawResult{}, cerr
	}
	res.Status = "withdrawn"
	s.askChanged(in.AskID, toItem(ask).Blocking)
	return res, nil
}

// pendingWithdrawals maps ask id to the pending, valid withdraw message for it:
// the message is addressed to the operator, replies to the ask, carries a
// matching body, and comes from the ask's own sender (checked by the caller
// where the ask is at hand).
func pendingWithdrawals(pending []store.Message) map[string]store.Message {
	out := map[string]store.Message{}
	for _, m := range pending {
		if b, ok := decodeWithdraw(m.Text); ok && m.ReplyTo == b.Ask && m.ID == withdrawPrefix+b.Ask {
			out[b.Ask] = m
		}
	}
	return out
}

func (s *Service) closedWithdrawn() *Error {
	return &Error{Category: "already_closed", Message: "That ask was withdrawn by sender; nothing was sent to the agent", Recovery: "Run `akagent operator list` for open asks"}
}

// alreadyClosed explains a closed ask: withdrawn by the sender, or answered or
// expired.
func (s *Service) alreadyClosed(ask store.Message) *Error {
	if wd, err := s.Store.ReadMessage(s.Address, withdrawPrefix+ask.ID); err == nil && wd.From == ask.From {
		return s.closedWithdrawn()
	}
	return &Error{Category: "already_closed", Message: "That ask is already answered or expired", Recovery: "Run `akagent operator list` for open asks"}
}

// closeIfWithdrawn handles the window between an agent's withdraw and the next
// refresh: when the still-open ask has a pending withdraw from its sender, the
// ask is closed as withdrawn and the caller must send nothing to the agent.
func (s *Service) closeIfWithdrawn(ask store.Message) (bool, error) {
	wd, err := s.Store.ReadMessage(s.Address, withdrawPrefix+ask.ID)
	if err != nil || wd.AckedAt != nil || wd.From != ask.From {
		return false, nil
	}
	if b, ok := decodeWithdraw(wd.Text); !ok || b.Ask != ask.ID || wd.ReplyTo != ask.ID {
		return false, nil
	}
	if s.ReadOnly {
		return true, nil
	}
	if _, werr := s.applyWithdrawal(ask, wd); werr != nil {
		return false, werr
	}
	return true, nil
}

// applyWithdrawal records the withdrawal in the thread history, closes the ask,
// and acknowledges the withdraw message. Every step is idempotent, so a second
// operator view or a retry after a crash is harmless. A history failure is
// reported as a warning and never keeps a withdrawn ask open.
func (s *Service) applyWithdrawal(ask, wd store.Message) (warning string, err error) {
	b, _ := decodeWithdraw(wd.Text)
	it := toItem(ask)
	name := NewNamer(s.Store).Resolve(ask.From, "", it.Task).Display
	reason := strings.TrimSpace(Neutralize(oneLine(b.Reason), MaxReasonBytes))
	if reason == "" {
		reason = "(no reason given)"
	}
	text := "withdrawn by " + name + ": " + reason
	rec := Record{Kind: "msg", ID: wd.ID, Thread: ask.From, Peer: ask.From, Dir: "in", Sys: SysWithdrawn, At: wd.CreatedAt, Text: text, Task: it.Task, ReplyTo: ask.ID}
	if _, aerr := s.index().Append(rec); aerr != nil {
		warning = "withdrawal of " + Neutralize(ask.ID, 60) + " not recorded in the thread history: " + errText(aerr)
	}
	if _, _, aerr := s.Store.AcknowledgeMessageIfUnchanged(s.Address, ask.ID, s.Address, s.now(), ask.Revision); aerr != nil {
		return warning, aerr
	}
	if _, _, aerr := s.Store.AcknowledgeMessage(s.Address, wd.ID, s.Address, s.now()); aerr != nil {
		return warning, aerr
	}
	s.askChanged(ask.ID, it.Blocking)
	return warning, nil
}

// processWithdrawals closes every open ask that its own sender withdrew. A
// withdraw from a different sender, a malformed one, or one for an ask that is
// already closed is acknowledged and changes nothing. It never sends anything to
// an agent. Ingest calls it only for writable services.
func (s *Service) processWithdrawals(pending []store.Message) (closed int, warnings []string, attempted bool) {
	ack := func(m store.Message) {
		if _, _, aerr := s.Store.AcknowledgeMessage(s.Address, m.ID, s.Address, s.now()); aerr != nil {
			warnings = append(warnings, Neutralize(m.ID, 60)+": "+errText(aerr))
		}
	}
	for _, wd := range pending {
		if !isWithdrawText(wd.Text) {
			continue
		}
		attempted = true
		b, ok := decodeWithdraw(wd.Text)
		if !ok || wd.ReplyTo != b.Ask || wd.ID != withdrawPrefix+b.Ask {
			warnings = append(warnings, "ignored a malformed withdraw message "+Neutralize(wd.ID, 60))
			ack(wd)
			continue
		}
		ask, rerr := s.Store.ReadMessage(s.Address, b.Ask)
		if rerr != nil || !isAskText(ask.Text) || ask.AckedAt != nil {
			ack(wd)
			continue
		}
		if ask.From != wd.From {
			warnings = append(warnings, "ignored a withdraw of "+Neutralize(b.Ask, 60)+" from "+Neutralize(wd.From, 60)+": not the ask sender")
			ack(wd)
			continue
		}
		warn, aerr := s.applyWithdrawal(ask, wd)
		if warn != "" {
			warnings = append(warnings, warn)
		}
		if aerr != nil {
			warnings = append(warnings, Neutralize(b.Ask, 60)+": "+errText(aerr))
			continue
		}
		closed++
	}
	return closed, warnings, attempted
}
