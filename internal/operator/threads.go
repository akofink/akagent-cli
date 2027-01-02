package operator

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

// MaxThreadsListed bounds how many threads a listing returns.
const MaxThreadsListed = 200

// ThreadMessage is one message of a conversation. Text is untrusted data.
type ThreadMessage struct {
	ID      string
	Dir     string // "in" (to the operator) or "out" (from the operator)
	From    string
	To      string
	At      time.Time
	Text    string
	Task    string
	ReplyTo string
	// State is set for a message written for another machine.
	State string
	// Sys is set for a note the operator side wrote, such as "withdrawn".
	Sys string
}

// ThreadSummary is one conversation as listed.
type ThreadSummary struct {
	ID     string
	Peer   string
	Name   Name
	Task   string
	Count  int
	Unread int
	// Withdrawn counts withdrawal notes not yet viewed.
	Withdrawn int
	LastAt    time.Time
	LastDir   string
	LastText  string
}

// ThreadList is the conversation list.
type ThreadList struct {
	Threads []ThreadSummary
	Unread  int // total unread messages
	// Withdrawn is the total of withdrawal notes not yet viewed.
	Withdrawn int
	// UnreadThreads is the number of threads with unread messages.
	UnreadThreads int
	// Pending counts incoming messages not yet indexed (read-only views cannot
	// index them).
	Pending  int
	Corrupt  int
	Warnings []string
}

// ThreadView is one conversation with its messages, oldest first.
type ThreadView struct {
	Summary   ThreadSummary
	Messages  []ThreadMessage
	Truncated int // older messages omitted by a limit
}

func (s *Service) index() *Index { return &Index{Store: s.Store, Now: s.Now} }

func (s *Service) guard() error {
	if s.Switch != nil {
		if sw := s.Switch(); !sw.Enabled {
			return &Error{Category: "disabled", Message: "The operator inbox is disabled: " + sw.Reason, Recovery: "Run `akagent operator status` to see why the feature is off"}
		}
	}
	return nil
}

func isAskText(text string) bool { return strings.HasPrefix(text, AskTag) }

// threadFor chooses the thread of an incoming message: the envelope thread id,
// else the thread of the message it replies to, else the sender address.
func threadFor(st *State, m store.Message, env MsgEnvelope) string {
	if env.Thread != "" {
		return env.Thread
	}
	if m.ReplyTo != "" {
		if t, ok := st.ThreadOf(m.ReplyTo); ok {
			return t
		}
	}
	return m.From
}

// IngestResult reports an ingest pass.
type IngestResult struct {
	Indexed int
	// Withdrawn counts asks closed because their sender withdrew them.
	Withdrawn int
	Warnings  []string
}

// Ingest moves incoming non-ask messages from the operator inbox into the
// thread index and then acknowledges them. A message is acknowledged only after
// it is indexed; if the index cannot be written the message stays pending and a
// warning is returned. Ask messages are never touched. Read-only services do
// nothing.
func (s *Service) Ingest() (IngestResult, error) {
	var res IngestResult
	if s.ReadOnly {
		return res, nil
	}
	if err := s.guard(); err != nil {
		return res, err
	}
	ix := s.index()
	pending, total, err := s.pendingMessages()
	if err != nil {
		return res, err
	}
	var attemptedWithdrawal bool
	res.Withdrawn, res.Warnings, attemptedWithdrawal = s.processWithdrawals(pending)
	if attemptedWithdrawal {
		s.Pending.Reset()
	}
	for pass := 0; pass < 5; pass++ {
		// With no withdrawal the first batch is still usable. If a withdrawal
		// was attempted, reload even on failure: it may have partially changed
		// acknowledgement state or made room for more pending messages.
		if pass > 0 || attemptedWithdrawal {
			pending, total, err = s.pendingMessages()
			if err != nil {
				return res, err
			}
		}
		var batch []store.Message
		for _, m := range pending {
			if !isAskText(m.Text) && !isWithdrawText(m.Text) {
				batch = append(batch, m)
			}
		}
		if len(batch) == 0 {
			return res, nil
		}
		st, err := ix.Load()
		if err != nil {
			res.Warnings = append(res.Warnings, errText(err))
			return res, nil
		}
		for _, m := range batch {
			env, _ := DecodeMsg(m.Text)
			thread := threadFor(st, m, env)
			rec := Record{Kind: "msg", ID: m.ID, Thread: thread, Peer: m.From, Dir: "in", At: m.CreatedAt, Text: env.Text, Task: env.Task, Name: env.Name, ReplyTo: m.ReplyTo}
			if !ValidAddress(m.ID) || !ValidAddress(m.From) {
				// The store validated these, but never ack what cannot be indexed.
				res.Warnings = append(res.Warnings, "message "+Neutralize(m.ID, 40)+" has an id or sender the thread index cannot hold")
				continue
			}
			if len(rec.Text) > MaxSendTextBytes {
				rec.Text = rec.Text[:MaxSendTextBytes]
			}
			added, aerr := ix.Append(rec)
			if aerr != nil {
				res.Warnings = append(res.Warnings, errText(aerr))
				return res, nil
			}
			res.Indexed += added
			st.add(rec)
			s.Pending.Reset()
			if _, _, aerr := s.Store.AcknowledgeMessage(s.Address, m.ID, s.Address, s.now()); aerr != nil {
				res.Warnings = append(res.Warnings, Neutralize(m.ID, 40)+": "+errText(aerr))
			}
		}
		if total <= len(pending) {
			return res, nil
		}
	}
	return res, nil
}

func errText(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return Neutralize(e.Message, 200)
	}
	return Neutralize(err.Error(), 200)
}

func visible(r Record, now time.Time) bool { return now.Sub(r.At) <= MaxIndexAge }

func (s *Service) summaries(st *State) []ThreadSummary {
	now := s.now()
	namer := NewNamer(s.Store)
	finder := s.Finder
	if finder == nil {
		finder = &ListenerFinder{}
	}
	namer.Mailboxes = s.mailboxNames(finder)
	type acc struct {
		sum    ThreadSummary
		hint   string
		lastIn string
		any    string
	}
	byID := map[string]*acc{}
	for _, r := range st.Messages {
		if !visible(r, now) {
			continue
		}
		a := byID[r.Thread]
		if a == nil {
			a = &acc{sum: ThreadSummary{ID: r.Thread}}
			byID[r.Thread] = a
		}
		a.sum.Count++
		a.sum.LastAt, a.sum.LastDir, a.sum.LastText = r.At, r.Dir, r.Text
		if r.Dir == "in" {
			a.lastIn = r.Peer
			if r.Name != "" {
				a.hint = r.Name
			}
		}
		a.any = r.Peer
		if r.Task != "" {
			a.sum.Task = r.Task
		}
	}
	var live map[string]Listener
	if s.Finder != nil {
		live = s.RecipientIndex(s.Finder)
	}
	out := make([]ThreadSummary, 0, len(byID))
	for _, id := range st.threadIDs() {
		a := byID[id]
		if a == nil {
			continue
		}
		a.sum.Peer = a.lastIn
		if a.sum.Peer == "" {
			a.sum.Peer = a.any
		}
		a.sum.Unread = st.unread(id)
		a.sum.Withdrawn = st.withdrawn(id)
		a.sum.Name = namer.Resolve(a.sum.Peer, a.hint, a.sum.Task)
		if l, ok := live[a.sum.Peer]; ok {
			a.sum.Name = a.sum.Name.WithLive(l)
		}
		out = append(out, a.sum)
		if len(out) >= MaxThreadsListed {
			break
		}
	}
	return out
}

// Threads lists conversations, newest activity first. It ingests incoming
// messages first (unless read-only) so a plain reply appears at once.
func (s *Service) Threads() (ThreadList, error) {
	var res ThreadList
	if err := s.guard(); err != nil {
		return res, err
	}
	ing, err := s.Ingest()
	if err != nil {
		return res, err
	}
	res.Warnings = append(res.Warnings, ing.Warnings...)
	st, err := s.index().Load()
	if err != nil {
		return res, err
	}
	res.Corrupt = st.Corrupt
	if st.Corrupt > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("%d corrupt thread index lines were skipped", st.Corrupt))
	}
	res.Threads = s.summaries(st)
	for _, t := range res.Threads {
		res.Unread += t.Unread
		res.Withdrawn += t.Withdrawn
		if t.Unread > 0 {
			res.UnreadThreads++
		}
	}
	if s.ReadOnly {
		if pending, _, perr := s.pendingMessages(); perr == nil {
			for _, m := range pending {
				if !isAskText(m.Text) && !isWithdrawText(m.Text) {
					res.Pending++
				}
			}
		}
	}
	return res, nil
}

// FindThread resolves an id or a readable name to one thread: an exact id, an
// exact name (case-insensitive), then a unique substring of the id, name, or
// address.
func FindThread(list []ThreadSummary, ref string) (ThreadSummary, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ThreadSummary{}, usageErr("A thread id or name is required", "Run `akagent operator threads` for the list")
	}
	for _, t := range list {
		if t.ID == ref {
			return t, nil
		}
	}
	low := strings.ToLower(ref)
	var exact, partial []ThreadSummary
	for _, t := range list {
		switch {
		case strings.ToLower(t.Name.Display) == low || strings.ToLower(t.Peer) == low:
			exact = append(exact, t)
		case strings.Contains(strings.ToLower(t.Name.Display), low) || strings.Contains(strings.ToLower(t.ID), low) || strings.Contains(strings.ToLower(t.Peer), low):
			partial = append(partial, t)
		}
	}
	for _, set := range [][]ThreadSummary{exact, partial} {
		switch len(set) {
		case 0:
			continue
		case 1:
			return set[0], nil
		}
		ids := make([]string, 0, len(set))
		for _, t := range set {
			ids = append(ids, t.ID)
		}
		sort.Strings(ids)
		if len(ids) > 5 {
			ids = append(ids[:5], "...")
		}
		return ThreadSummary{}, &Error{Category: "ambiguous", Message: "That name matches several threads: " + Neutralize(strings.Join(ids, ", "), 300), Recovery: "Use the exact thread id from `akagent operator threads`"}
	}
	return ThreadSummary{}, &Error{Category: "not_found", Message: "No thread matches " + Neutralize(ref, 80), Recovery: "Run `akagent operator threads` for the list"}
}

// Thread returns one conversation. limit > 0 keeps only the newest limit
// messages. With markRead (and not read-only) the thread's unread marker is
// cleared; the returned summary still shows the unread count from before.
func (s *Service) Thread(ref string, limit int, markRead bool) (ThreadView, error) {
	var view ThreadView
	if err := s.guard(); err != nil {
		return view, err
	}
	if _, err := s.Ingest(); err != nil {
		return view, err
	}
	st, err := s.index().Load()
	if err != nil {
		return view, err
	}
	sum, err := FindThread(s.summaries(st), ref)
	if err != nil {
		return view, err
	}
	view.Summary = sum
	now := s.now()
	for _, r := range st.Messages {
		if r.Thread != sum.ID || !visible(r, now) {
			continue
		}
		msg := ThreadMessage{ID: r.ID, Dir: r.Dir, At: r.At, Text: r.Text, Task: r.Task, ReplyTo: r.ReplyTo, Sys: r.Sys}
		if r.Dir == "in" {
			msg.From, msg.To = r.Peer, s.Address
		} else {
			msg.From, msg.To = s.Address, r.Peer
			if IsRemoteAddress(r.Peer) {
				if o, ok, _ := s.readOutgoing(r.ID); ok {
					msg.State = o.State
				}
			}
		}
		view.Messages = append(view.Messages, msg)
	}
	if limit > 0 && len(view.Messages) > limit {
		view.Truncated = len(view.Messages) - limit
		view.Messages = view.Messages[len(view.Messages)-limit:]
	}
	if markRead && !s.ReadOnly && (sum.Unread > 0 || sum.Withdrawn > 0) {
		if _, err := s.index().Append(Record{Kind: "read", Thread: sum.ID}); err != nil {
			return view, err
		}
	}
	return view, nil
}
