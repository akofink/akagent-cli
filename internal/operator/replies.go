package operator

// A message sent to another machine is stored there as from that machine's
// operator, so its answer stays there. The sending machine asks for the answers
// and keeps a copy in its own operator inbox, under the address it wrote to: the
// conversation goes on with that address, so a follow-up wakes a mailbox again.

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

const (
	repliesDir = "operator-replies"
	// replyWindow is how long after sending an answer is still asked for.
	replyWindow = 7 * 24 * time.Hour
	replyEvery  = 30 * time.Second
	maxReplyIDs = 40
	maxReplies  = 100
)

// Reply is one answer held on this machine to a message it was sent.
type Reply struct {
	ID        string    `json:"id"`
	From      string    `json:"from"`
	ReplyTo   string    `json:"reply_to"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

// Replies lists the messages in this operator inbox that answer one of ids,
// oldest first. It changes nothing.
func (s *Service) Replies(ids []string) ([]Reply, error) {
	if err := s.guard(); err != nil {
		return nil, err
	}
	asked := map[string]bool{}
	for _, id := range ids {
		asked[id] = true
	}
	out := []Reply{}
	err := s.Store.ScanMessages(func(m store.Message) bool {
		if m.To == s.Address && asked[m.ReplyTo] && !isAskText(m.Text) && !isWithdrawText(m.Text) {
			out = append(out, Reply{m.ID, m.From, m.ReplyTo, m.Text, m.CreatedAt})
		}
		return len(out) < maxReplies
	})
	return out, err
}

// fetchReplies copies the answers to the messages recently sent to each
// connected machine, and returns how many were new. It is best effort: a
// machine that cannot be asked is asked again later.
func (s *Service) fetchReplies(all []Outgoing, list []Machine) int {
	sent := map[string]map[string]Outgoing{}
	now := s.now()
	for i := len(all) - 1; i >= 0; i-- { // newest first
		o := all[i]
		if o.State != SendSent || now.Sub(o.ClosedAt) > replyWindow {
			continue
		}
		if sent[o.Machine] == nil {
			sent[o.Machine] = map[string]Outgoing{}
		}
		if len(sent[o.Machine]) < maxReplyIDs {
			sent[o.Machine][o.ID] = o
		}
	}
	added := 0
	for machine, byID := range sent {
		m, found := findMachine(list, machine)
		if !found || m.State != "connected" || strings.HasPrefix(m.Name, "-") {
			continue
		}
		name := outboxName(machine)
		var last time.Time
		if data, err := s.Store.ReadOperatorFile(repliesDir, name); err == nil {
			_ = json.Unmarshal(data, &last)
		}
		if now.Sub(last) < replyEvery {
			continue
		}
		if data, err := json.Marshal(now); err == nil {
			_ = s.Store.WriteOperatorFile(repliesDir, name, data)
		}
		ids := make([]string, 0, len(byID))
		for id, o := range byID {
			// Only the machine each was written for may answer it.
			if (o.MachineID == "" || o.MachineID == m.ID) && (o.Host == "" || strings.EqualFold(o.Host, m.Host)) {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), remoteSendTimeout)
		data, err := s.runHC(ctx, "exec", "--on", m.Name, "--timeout", remoteSendSeconds, "--", "akagent", "operator", "replies", "--ids", strings.Join(ids, ","), "--format", "json")
		cancel()
		var got struct {
			Replies []Reply `json:"replies"`
		}
		if err != nil || json.Unmarshal(data, &got) != nil {
			continue
		}
		for _, r := range got.Replies {
			o, ours := byID[r.ReplyTo]
			// What comes back is a plain message: never an ask or an answer.
			if !ours || !ValidAddress(r.ID) || reservedReplyID(r.ID) || isAskText(r.Text) || isWithdrawText(r.Text) || r.Text == "" || len(r.Text) > store.MaxMessageTextBytes {
				continue
			}
			created, _, err := s.Store.CreateMessage(store.Message{ID: r.ID, To: s.Address, From: o.To, Text: r.Text, ReplyTo: r.ReplyTo, CreatedAt: r.CreatedAt})
			if err == nil && created {
				added++
			}
		}
	}
	if added > 0 {
		s.Pending.Reset()
	}
	return added
}

// reservedReplyID reports an id only this machine's operator commands write.
func reservedReplyID(id string) bool {
	for _, p := range []string{"ans-", "dis-", "exp-", "op-", "ask-"} {
		if strings.HasPrefix(id, p) {
			return true
		}
	}
	return false
}
