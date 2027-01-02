package operator

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
	"github.com/google/uuid"
)

// Service reads and writes operator asks through the message store.
type Service struct {
	Store   *store.Store
	Now     func() time.Time
	Address string
	// ReadOnly is set for dispatched-agent environments: operator views never
	// index, acknowledge, or mark anything there.
	ReadOnly bool
	// Switch reports the kill switch. Thread reads and writes consult it before
	// touching the store or the index. Nil means enabled (callers gate).
	Switch func() SwitchState
	// Finder, when set, lets thread names use a live agent's hc terminal name.
	Finder *ListenerFinder
	// HC runs hc for the messages and mailboxes of other machines; nil runs the
	// real one.
	HC Runner
	// AskChanged, when set, is called after an ask was stored, revised, closed or
	// asked to be withdrawn, and after a retry of one that is still open.
	// blocking reports whether the ask is or was blocking. It only says that the
	// ask is worth another look; it must return at once and cannot fail the
	// operation.
	AskChanged func(id string, blocking bool)
	// Pending optionally shares pending reads across one dashboard session.
	Pending *PendingInbox
}

func (s *Service) askChanged(id string, blocking bool) {
	if s.AskChanged != nil {
		s.AskChanged(id, blocking)
	}
}

// NewService returns a service for the local operator address.
func NewService(s *store.Store) *Service {
	agent, _ := AgentEnvironment()
	return &Service{Store: s, Now: func() time.Time { return time.Now().UTC() }, Address: Address(), ReadOnly: agent, Switch: CheckSwitch}
}

func (s *Service) now() time.Time { return s.Now().UTC() }

// AskInput is a validated request to open an ask.
type AskInput struct {
	From     string
	ID       string
	Revise   string
	Artifact string
	Envelope Envelope
}

// AskResult reports the outcome of Ask. Status is created, already_open, or
// already_closed.
type AskResult struct {
	Status   string `json:"status"`
	ID       string `json:"id"`
	Operator string `json:"operator"`
	Open     int    `json:"open"`
	Cap      int    `json:"cap"`
}

var idUnsafe = nonIDChars()

func slug(s string) string { return idUnsafe.ReplaceAllString(s, "-") }

// Ask opens an ask, or reports the existing one for the same id.
func (s *Service) Ask(in AskInput) (AskResult, error) {
	env := in.Envelope
	text, err := env.Validate()
	if err != nil {
		return AskResult{}, err
	}
	if in.Revise != "" {
		return s.revise(in, text)
	}
	id := in.ID
	if id == "" {
		suffix := env.Dedupe
		if suffix == "" {
			u, uerr := uuid.NewV7()
			if uerr != nil {
				return AskResult{}, &Error{Category: "internal", Message: "Failed to generate an ask id", Recovery: "Retry the ask"}
			}
			suffix = strings.ReplaceAll(u.String(), "-", "")
		}
		id = "ask-" + slug(in.From) + "-" + suffix
	}
	if !strings.HasPrefix(id, "ask-") || len(id) > maxIDLen {
		return AskResult{}, usageErr("The ask id must start with ask- and stay within 120 characters", "Omit --id or use a shorter one, or use a shorter --from or --dedupe")
	}
	result := AskResult{ID: id, Operator: s.Address, Cap: MaxOpenPerSender}
	existing, readErr := s.Store.ReadMessage(s.Address, id)
	if readErr == nil {
		return s.existingAsk(existing, in, text, result)
	}
	var storeErr *store.Error
	if !errors.As(readErr, &storeErr) || storeErr.Kind != store.KindNotFound {
		return AskResult{}, readErr
	}
	if env.Expires != "" {
		if at, perr := time.Parse(time.RFC3339, env.Expires); perr == nil && !at.After(s.now()) {
			return AskResult{}, usageErr("--expires is already in the past", "Choose a future absolute time")
		}
	}
	pending, _, err := s.Store.PendingMessageBatch(s.Address, MaxVisible)
	if err != nil {
		return AskResult{}, err
	}
	var open []string
	withdrawn := pendingWithdrawals(pending)
	for _, m := range pending {
		if m.From != in.From || isWithdrawText(m.Text) {
			continue
		}
		if _, gone := withdrawn[m.ID]; gone {
			continue
		}
		if e, ok := DecodeEnvelope(m.Text); ok && expired(e, s.now()) {
			continue
		}
		open = append(open, m.ID)
	}
	result.Open = len(open)
	if len(open) >= MaxOpenPerSender {
		return AskResult{}, &Error{Category: "ask_cap_reached", Message: fmt.Sprintf("%s already has %d open asks, the per-sender cap of %d: %s", in.From, len(open), MaxOpenPerSender, strings.Join(open, ", ")), Recovery: "Do not retry. Wait for the operator to answer an open ask, fold this question into one, or fall back to your normal escalation path such as report_up"}
	}
	cardCopy, digest, err := s.recordCard(in.Artifact)
	if err != nil {
		return AskResult{}, err
	}
	created, _, err := s.Store.CreateMessage(store.Message{ID: id, To: s.Address, From: in.From, Text: text, Artifact: in.Artifact, CardCopy: cardCopy, CardDigest: digest, CreatedAt: s.now()})
	if err != nil {
		if errors.As(err, &storeErr) && storeErr.Kind == store.KindConflict {
			result.Status = "already_open"
			return result, nil
		}
		return AskResult{}, err
	}
	if created {
		result.Status = "created"
		result.Open++
	} else {
		result.Status = "already_open"
	}
	s.askChanged(id, env.Blocking)
	return result, nil
}

func (s *Service) revise(in AskInput, text string) (AskResult, error) {
	if in.ID != "" {
		return AskResult{}, usageErr("--id and --revise cannot be combined", "Use --revise with an existing ask ID")
	}
	if in.Envelope.Expires != "" {
		at, _ := time.Parse(time.RFC3339, in.Envelope.Expires)
		if !at.After(s.now()) {
			return AskResult{}, usageErr("--expires is already in the past", "Choose a future absolute time")
		}
	}
	old, err := s.Store.ReadMessage(s.Address, in.Revise)
	if err != nil {
		return AskResult{}, err
	}
	prior, ok := DecodeEnvelope(old.Text)
	if !ok {
		return AskResult{}, usageErr("The target is not a valid ask", "Use an open ask ID")
	}
	if expired(prior, s.now()) {
		return AskResult{}, &Error{Category: "expired", Message: "The ask has expired", Recovery: "Create a new ask"}
	}
	var before, after map[string]json.RawMessage
	_ = json.Unmarshal([]byte(strings.TrimPrefix(old.Text, AskTag)), &before)
	_ = json.Unmarshal([]byte(strings.TrimPrefix(text, AskTag)), &after)
	keys := map[string]bool{}
	for key := range before {
		keys[key] = true
	}
	for key := range after {
		keys[key] = true
	}
	var changed []string
	for key := range keys {
		if string(before[key]) != string(after[key]) {
			changed = append(changed, key)
		}
	}
	cardCopy, digest, err := s.recordCard(in.Artifact)
	if err != nil {
		return AskResult{}, err
	}
	if old.Artifact != in.Artifact {
		changed = append(changed, "artifact")
	} else if old.CardDigest != digest {
		changed = append(changed, "card")
	}
	sort.Strings(changed)
	revised, err := s.Store.ReviseAskMessage(s.Address, in.Revise, in.From, text, in.Artifact, cardCopy, digest, strings.Join(changed, ","), old.Revision)
	if err != nil {
		return AskResult{}, err
	}
	status := "revised"
	if revised.Revision == old.Revision {
		status = "already_open"
	}
	s.askChanged(in.Revise, prior.Blocking || in.Envelope.Blocking)
	return AskResult{ID: in.Revise, Status: status, Operator: s.Address, Cap: MaxOpenPerSender}, nil
}

func (s *Service) existingAsk(existing store.Message, in AskInput, text string, result AskResult) (AskResult, error) {
	same := existing.From == in.From && existing.Text == text && existing.Artifact == in.Artifact
	switch {
	case existing.AckedAt == nil:
		result.Status = "already_open"
		s.askChanged(existing.ID, toItem(existing).Blocking)
	case same:
		result.Status = "already_closed"
	default:
		return AskResult{}, &Error{Category: "conflict", Message: "That ask id was already answered or expired and the new content differs", Recovery: "Use a new --dedupe key or --id for a new ask"}
	}
	return result, nil
}

func expired(e Envelope, now time.Time) bool {
	if e.Expires == "" {
		return false
	}
	at, err := time.Parse(time.RFC3339, e.Expires)
	return err == nil && !at.After(now)
}

// Item is one pending ask as presented to the operator.
type Item struct {
	Revision  uint64
	Changed   string
	ID        string
	From      string
	FromName  string // readable name for From; From stays the raw address
	Type      string
	Kind      string
	Urgency   string
	Blocking  bool
	Malformed bool
	Title     string
	Detail    string
	Task      string
	Expires   string
	Default   string
	// Artifact is what a view opens: the private copy of the card when one is
	// kept, otherwise the reference the sender gave. CardSource is that
	// reference when Artifact is a copy.
	Artifact    string
	CardSource  string
	Options     []Option
	Recommended []string
	CreatedAt   time.Time
	Secret      bool
	Envelope    Envelope
	// CardDigest is the digest recorded for the ask's card file, if any.
	CardDigest string
}

func (it Item) message() store.Message {
	m := store.Message{ID: it.ID, Artifact: it.Artifact, CardDigest: it.CardDigest}
	if it.CardSource != "" {
		m.Artifact, m.CardCopy = it.CardSource, it.Artifact
	}
	return m
}

// ListResult is the ranked operator queue.
type ListResult struct {
	Operator     string
	Open         int
	Blocking     int
	FYI          int
	Malformed    int
	Expired      int
	TotalPending int
	Notice       string
	Banner       string
	Items        []Item
	Warnings     []string
	// Indexed counts thread messages moved into the thread index by this list.
	Indexed int
}

func urgencyRank(u string) int {
	for i, v := range Urgencies {
		if v == u {
			return i
		}
	}
	return 2
}

// Rank sorts items: blocking first, then urgency, oldest, and id.
func Rank(items []Item) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Blocking != b.Blocking {
			return a.Blocking
		}
		if ra, rb := urgencyRank(a.Urgency), urgencyRank(b.Urgency); ra != rb {
			return ra < rb
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.ID < b.ID
	})
}

func toItem(m store.Message) Item {
	env, ok := DecodeEnvelope(m.Text)
	it := Item{Revision: m.Revision, Changed: m.Changed, ID: m.ID, From: m.From, Artifact: m.Artifact, CardDigest: m.CardDigest, CreatedAt: m.CreatedAt.UTC(), Envelope: env, Malformed: !ok}
	if m.CardCopy != "" {
		it.Artifact, it.CardSource = m.CardCopy, m.Artifact
	}
	if !ok {
		it.Type, it.Kind, it.Urgency = "text", "unknown", "normal"
		it.Title = m.Text
		return it
	}
	it.Type, it.Kind, it.Urgency, it.Blocking = env.Type, env.Kind, env.Urgency, env.Blocking
	it.Title, it.Detail, it.Task, it.Expires, it.Default = env.Title, env.Detail, env.Task, env.Expires, env.Default
	it.Options, it.Recommended, it.Secret = env.Options, env.Recommended, env.Secret
	return it
}

// List returns the ranked open asks. As a deliberate side effect it records an
// expired reply for each expired ask and acknowledges it, so an expired
// blocking ask is never silently dropped. The message store lists only the
// oldest 100 pending messages; Banner says so when more exist.
func (s *Service) List() (ListResult, error) {
	res := ListResult{Operator: s.Address}
	now := s.now()
	if ing, ierr := s.Ingest(); ierr == nil {
		res.Indexed = ing.Indexed
		res.Warnings = append(res.Warnings, ing.Warnings...)
	}
	var pending []store.Message
	total := 0
	for pass := 0; pass < 5; pass++ {
		var err error
		pending, total, err = s.pendingMessages()
		if err != nil {
			return ListResult{}, err
		}
		reaped := 0
		var live []store.Message
		withdrawn := pendingWithdrawals(pending)
		for _, m := range pending {
			if wd, gone := withdrawn[m.ID]; gone && wd.From == m.From {
				// Withdrawn by its sender and not yet closed by a refresh that
				// may write (a read-only view never does): hide it.
				total--
				continue
			}
			if isWithdrawText(m.Text) {
				total--
				continue
			}
			if !isAskText(m.Text) {
				// A thread message the index could not take (read-only view
				// or an unwritable index): not an ask, never malformed.
				total--
				continue
			}
			env, ok := DecodeEnvelope(m.Text)
			if ok && expired(env, now) {
				if rerr := s.reap(m, env); rerr != nil {
					res.Warnings = append(res.Warnings, Neutralize(m.ID, 128)+": "+Neutralize(rerr.Error(), 160))
					live = append(live, m)
					continue
				}
				reaped++
				res.Expired++
				continue
			}
			live = append(live, m)
		}
		pending = live
		total -= reaped
		if reaped == 0 || total <= len(pending) {
			break
		}
	}
	namer := NewNamer(s.Store)
	for _, m := range pending {
		it := toItem(m)
		it.FromName = namer.Resolve(it.From, "", it.Task).Display
		res.Items = append(res.Items, it)
		res.Open++
		switch {
		case it.Malformed:
			res.Malformed++
		case it.Type == "ack":
			res.FYI++
		}
		if it.Blocking {
			res.Blocking++
		}
	}
	Rank(res.Items)
	res.TotalPending = total
	if total > WarnPending {
		res.Notice = fmt.Sprintf("%d asks are pending; answer or expire stale asks before the queue passes %d", total, MaxVisible)
	}
	if total > MaxVisible {
		res.Banner = fmt.Sprintf("showing oldest %d of %d pending asks; newer asks are hidden until older ones are handled", MaxVisible, total)
	}
	return res, nil
}

type answerBody struct {
	Ask     string   `json:"ask"`
	Choice  string   `json:"choice,omitempty"`
	Choices []string `json:"choices,omitempty"`
	Text    string   `json:"text,omitempty"`
	Note    string   `json:"note,omitempty"`
	// Comments are on passages of the card. Note renders them too.
	Comments []Comment `json:"comments,omitempty"`
	// NoChoice marks an answer that is a note or comments alone, with no choice
	// and no text. It is free text: it picks no option.
	NoChoice  bool   `json:"no_choice,omitempty"`
	Expired   bool   `json:"expired,omitempty"`
	Dismissed bool   `json:"dismissed,omitempty"`
	Default   string `json:"default,omitempty"`
}

func answerText(b answerBody) (string, error) {
	data, err := json.Marshal(b)
	if err != nil {
		return "", &Error{Category: "internal", Message: "Failed to encode the answer", Recovery: "Retry the command"}
	}
	text := AnswerTag + string(data)
	// Without comments the store's own limit reports an oversize reply.
	if len(b.Comments) > 0 && len(text) > MaxSendTextBytes {
		return "", usageErr(fmt.Sprintf("The reply with its comments is %d bytes encoded; the limit is %d", len(text), MaxSendTextBytes), "Shorten or remove a comment")
	}
	return text, nil
}

// reap sends the expired reply when anyone could be waiting, then acks the ask.
func (s *Service) reap(m store.Message, env Envelope) error {
	defer s.Pending.Reset()
	if env.Blocking || env.Default != "" {
		text, err := answerText(answerBody{Ask: m.ID, Expired: true, Default: env.Default})
		if err != nil {
			return err
		}
		if _, _, err := s.Store.CreateMessageIfUnchanged(store.Message{ID: "exp-" + m.ID, To: m.From, From: s.Address, Text: text, ReplyTo: m.ID, CreatedAt: s.now()}, m); err != nil {
			return err
		}
	}
	if _, _, err := s.Store.AcknowledgeMessageIfUnchanged(s.Address, m.ID, s.Address, s.now(), m.Revision); err != nil {
		return err
	}
	s.askChanged(m.ID, env.Blocking)
	return nil
}

func changedSinceDisplayed() *Error {
	return &Error{Category: "conflict", Message: "The ask changed since it was displayed", Recovery: "Refresh and review the latest revision"}
}

// AnswerInput is the operator's reply to one ask.
type AnswerInput struct {
	ExpectedRevision *uint64
	ID               string
	Choice           string
	Choices          []string
	Text             string
	Note             string
	Comments         []Comment
	// ReadCard, when set, is how the card check reads the card and its figures,
	// for a view that may not read every path. The check itself always runs.
	ReadCard CardReader
	// Precheck, when set, runs after the ask and its recorded card passed every
	// check and before anything is sent. An error refuses the answer and is
	// returned as is. A view uses it to compare what it drew with what is there
	// now.
	Precheck func() error
}

// AnswerResult reports a sent answer.
type AnswerResult struct {
	ID       string `json:"id"`
	AnswerID string `json:"answer_id"`
	To       string `json:"to"`
	Created  bool   `json:"created"`
}

// Answer validates the reply against the ask, sends it to the asker with
// reply-to, and acknowledges the ask. Callers enforce the operator-only guard.
func (s *Service) Answer(in AnswerInput) (AnswerResult, error) {
	m, err := s.Store.ReadMessage(s.Address, in.ID)
	if err != nil {
		return AnswerResult{}, err
	}
	if m.AckedAt != nil {
		return AnswerResult{}, s.alreadyClosed(m)
	}
	if in.ExpectedRevision != nil && *in.ExpectedRevision != m.Revision {
		return AnswerResult{}, changedSinceDisplayed()
	}
	if gone, werr := s.closeIfWithdrawn(m); werr != nil {
		return AnswerResult{}, werr
	} else if gone {
		return AnswerResult{}, s.closedWithdrawn()
	}
	it := toItem(m)
	if !it.Malformed && expired(it.Envelope, s.now()) {
		if rerr := s.reap(m, it.Envelope); rerr != nil {
			return AnswerResult{}, rerr
		}
		return AnswerResult{}, &Error{Category: "expired", Message: "That ask expired and was closed with an expired reply to the asker", Recovery: "Run `akagent operator list` for open asks"}
	}
	if it.Secret {
		return AnswerResult{}, secretErr()
	}
	body := answerBody{Ask: m.ID}
	body.Note, body.Comments, err = replyNote(in.Note, in.Comments)
	if err != nil {
		return AnswerResult{}, err
	}
	if err := validateAnswer(it, in, &body); err != nil {
		return AnswerResult{}, err
	}
	if err := checkCard(m, in.ReadCard); err != nil {
		return AnswerResult{}, err
	}
	if in.Precheck != nil {
		if err := in.Precheck(); err != nil {
			return AnswerResult{}, err
		}
	}
	text, err := answerText(body)
	if err != nil {
		return AnswerResult{}, err
	}
	created, _, err := s.Store.CreateMessageIfUnchanged(store.Message{ID: "ans-" + m.ID, To: m.From, From: s.Address, Text: text, ReplyTo: m.ID, CreatedAt: s.now()}, m)
	if err != nil {
		return AnswerResult{}, err
	}
	if _, _, err := s.Store.AcknowledgeMessageIfUnchanged(s.Address, m.ID, s.Address, s.now(), m.Revision); err != nil {
		return AnswerResult{}, err
	}
	s.askChanged(m.ID, it.Blocking)
	return AnswerResult{ID: m.ID, AnswerID: "ans-" + m.ID, To: m.From, Created: created}, nil
}

func validateAnswer(it Item, in AnswerInput, body *answerBody) error {
	// A note or comments alone answers any ask.
	if in.Choice == "" && len(in.Choices) == 0 && in.Text == "" && strings.TrimSpace(body.Note) != "" {
		body.NoChoice = true
		return nil
	}
	if it.Malformed {
		if in.Choice != "" || len(in.Choices) > 0 || in.Text == "" {
			return usageErr("This ask has a malformed envelope; answer it with --text only", "Use --text <answer>")
		}
		body.Text = in.Text
		return textLimit(in.Text)
	}
	keys := map[string]bool{}
	for _, o := range it.Options {
		keys[o.Key] = true
	}
	switch it.Type {
	case "confirm", "poll":
		if in.Choice == "" || len(in.Choices) > 0 || in.Text != "" {
			return usageErr("This ask needs exactly --choice <key>", "Use --choice with one of: "+keyList(it.Options))
		}
		if !keys[in.Choice] {
			return usageErr("--choice is not an option of this ask", "Use one of: "+keyList(it.Options))
		}
		body.Choice = in.Choice
	case "multi":
		if len(in.Choices) == 0 || in.Choice != "" || in.Text != "" {
			return usageErr("This ask needs --choices <key,key>", "Use --choices with keys from: "+keyList(it.Options))
		}
		seen := map[string]bool{}
		for _, c := range in.Choices {
			if !keys[c] || seen[c] {
				return usageErr("--choices must be distinct option keys of this ask", "Use keys from: "+keyList(it.Options))
			}
			seen[c] = true
		}
		if min := it.Envelope.Min; len(in.Choices) < min || (it.Envelope.Max != 0 && len(in.Choices) > it.Envelope.Max) {
			return usageErr(fmt.Sprintf("This ask accepts %d through %d choices", it.Envelope.Min, effectiveMax(it)), "Adjust --choices")
		}
		body.Choices = in.Choices
	case "text", "provide":
		if in.Text == "" || in.Choice != "" || len(in.Choices) > 0 {
			return usageErr("This ask needs --text <answer>", "Use --text")
		}
		body.Text = in.Text
		return textLimit(in.Text)
	default:
		return usageErr("An ack ask takes no choice or text", "Send a --note or --comment alone, or use `akagent operator ack-fyi`")
	}
	return nil
}

func effectiveMax(it Item) int {
	if it.Envelope.Max != 0 {
		return it.Envelope.Max
	}
	return len(it.Options)
}

func textLimit(text string) error {
	if len(text) > MaxAnswerTextByte {
		return usageErr("--text is limited to 4096 bytes", "Shorten the answer or point to an artifact")
	}
	return nil
}

func keyList(opts []Option) string {
	keys := make([]string, 0, len(opts))
	for _, o := range opts {
		keys = append(keys, o.Key)
	}
	return strings.Join(keys, ", ")
}

// AckResult reports an fyi bulk acknowledgement.
type AckResult struct {
	Acked     int      `json:"acked"`
	IDs       []string `json:"ids"`
	Remaining int      `json:"remaining"`
	// Changed lists displayed notices left open because they are at another
	// revision now.
	Changed []string `json:"changed,omitempty"`
}

// AckFYI acknowledges pending ack-type asks, optionally from one sender.
func (s *Service) AckFYI(sender string) (AckResult, error) {
	return s.AckFYIRevisions(sender, nil)
}

// AckFYIRevisions is AckFYI for a caller that displayed the notices first. When
// displayed is not nil it maps ask id to the revision that was on screen: only
// those notices are acknowledged, and one revised since is left open and
// reported in Changed.
func (s *Service) AckFYIRevisions(sender string, displayed map[string]uint64) (AckResult, error) {
	pending, total, err := s.Store.PendingMessageBatch(s.Address, MaxVisible)
	if err != nil {
		return AckResult{}, err
	}
	res := AckResult{IDs: []string{}}
	for _, m := range pending {
		env, ok := DecodeEnvelope(m.Text)
		if sender != "" && m.From != sender {
			continue
		}
		expected := m.Revision
		if displayed != nil {
			shown, drawn := displayed[m.ID]
			if !drawn {
				continue
			}
			if shown != m.Revision {
				res.Changed = append(res.Changed, m.ID)
				continue
			}
			expected = shown
		}
		if !ok || env.Type != "ack" || env.Blocking {
			continue
		}
		if _, changed, aerr := s.Store.AcknowledgeMessageIfUnchanged(s.Address, m.ID, s.Address, s.now(), expected); aerr != nil {
			if displayed != nil && store.IsKind(aerr, store.KindConflict) {
				res.Changed = append(res.Changed, m.ID)
				continue
			}
			return res, aerr
		} else if changed {
			res.Acked++
			res.IDs = append(res.IDs, m.ID)
		}
	}
	res.Remaining = total - res.Acked
	return res, nil
}

// DismissResult reports a dismissed ask. Replied is false for an ack-type
// notice dismissed with no note or comments, which expects no reply, so only
// the ack is recorded.
type DismissResult struct {
	ID       string `json:"id"`
	ReplyID  string `json:"reply_id,omitempty"`
	To       string `json:"to"`
	Replied  bool   `json:"replied"`
	Blocking bool   `json:"blocking"`
}

// Dismiss closes an ask the operator will not answer. The asker is told: a
// dis-<ask-id> reply with reply-to <ask-id> carries
// akagent.answer/v1 {"ask":...,"dismissed":true}, then the ask is
// acknowledged. A blocking ask may be dismissed too; interactive callers must
// confirm first because an agent is waiting. An ack-type notice gets a reply
// only when there is a note or a comment. Callers enforce the operator-only
// guard.
func (s *Service) Dismiss(id, note string) (DismissResult, error) {
	return s.DismissRevision(id, note, nil)
}

// DismissRevision is Dismiss, refused when expected is set and the ask is at
// another revision. The card file is not checked: closing an ask whose card
// changed or is gone must stay possible.
func (s *Service) DismissRevision(id, note string, expected *uint64, comments ...Comment) (DismissResult, error) {
	m, err := s.Store.ReadMessage(s.Address, id)
	if err != nil {
		return DismissResult{}, err
	}
	if m.AckedAt != nil {
		return DismissResult{}, s.alreadyClosed(m)
	}
	if expected != nil && *expected != m.Revision {
		return DismissResult{}, changedSinceDisplayed()
	}
	if gone, werr := s.closeIfWithdrawn(m); werr != nil {
		return DismissResult{}, werr
	} else if gone {
		return DismissResult{}, s.closedWithdrawn()
	}
	it := toItem(m)
	if !it.Malformed && expired(it.Envelope, s.now()) {
		if rerr := s.reap(m, it.Envelope); rerr != nil {
			return DismissResult{}, rerr
		}
		return DismissResult{}, &Error{Category: "expired", Message: "That ask expired and was closed with an expired reply to the asker", Recovery: "Run `akagent operator list` for open asks"}
	}
	note, comments, err = replyNote(note, comments)
	if err != nil {
		return DismissResult{}, err
	}
	res := DismissResult{ID: id, To: m.From, Blocking: it.Blocking}
	if it.Malformed || it.Type != "ack" || strings.TrimSpace(note) != "" {
		text, terr := answerText(answerBody{Ask: id, Note: note, Comments: comments, Dismissed: true})
		if terr != nil {
			return DismissResult{}, terr
		}
		replyID := "dis-" + id
		if _, _, err := s.Store.CreateMessageIfUnchanged(store.Message{ID: replyID, To: m.From, From: s.Address, Text: text, ReplyTo: id, CreatedAt: s.now()}, m); err != nil {
			return DismissResult{}, err
		}
		res.ReplyID, res.Replied = replyID, true
	}
	if _, _, err := s.Store.AcknowledgeMessageIfUnchanged(s.Address, id, s.Address, s.now(), m.Revision); err != nil {
		return DismissResult{}, err
	}
	s.askChanged(id, it.Blocking)
	return res, nil
}

// MaxSendTextBytes is the message store limit for message text.
const MaxSendTextBytes = 16 * 1024

var addressPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@+-]{0,127}$`)

// ValidAddress reports whether s is an acceptable inbox address or message id.
func ValidAddress(s string) bool { return addressPattern.MatchString(s) }

// SendInput is an operator-initiated message to any inbox.
type SendInput struct {
	To      string
	Text    string
	ReplyTo string
	ID      string
	// Thread, when set, sends the text inside an akagent.msg/v1 envelope that
	// carries this thread id. Empty keeps plain text delivery.
	Thread string
	// Task is an optional akagent task id carried in the thread envelope.
	Task string
}

// SendResult reports a sent message.
type SendResult struct {
	ID      string `json:"id"`
	To      string `json:"to"`
	From    string `json:"from"`
	ReplyTo string `json:"reply_to,omitempty"`
	Created bool   `json:"created"`
	Thread  string `json:"thread,omitempty"`
	// State is set for another machine's inbox: sent there, or waiting here.
	// Notice says why it waits.
	State  string `json:"state,omitempty"`
	Notice string `json:"notice,omitempty"`
	// Warning is set when the message was delivered but could not be recorded in
	// the thread index.
	Warning string `json:"warning,omitempty"`
}

// Send writes a plain message from the operator address to any inbox. The text
// is data and is not wrapped in an envelope. Callers enforce the operator-only
// guard and the kill switch.
func (s *Service) Send(in SendInput) (SendResult, error) {
	if !ValidAddress(in.To) {
		return SendResult{}, usageErr("--to is not a valid address", "Use letters, digits, dots, underscores, colons, at signs, plus signs, or hyphens, for example task:my-task")
	}
	if strings.TrimSpace(in.Text) == "" || len(in.Text) > MaxSendTextBytes {
		return SendResult{}, usageErr("--text must contain 1 through 16384 bytes", "Provide a bounded non-empty message, or point to an artifact")
	}
	if in.ReplyTo != "" && !ValidAddress(in.ReplyTo) {
		return SendResult{}, usageErr("--reply-to is not a valid message id", "Use an existing message id")
	}
	id := in.ID
	if id == "" {
		id = "op-" + s.newULID()
	}
	if !ValidAddress(id) {
		return SendResult{}, usageErr("--id is not a valid message id", "Omit --id or use letters, digits, dots, underscores, colons, at signs, plus signs, or hyphens")
	}
	if err := s.guard(); err != nil {
		return SendResult{}, err
	}
	wire := in.Text
	if in.Thread != "" {
		if !ValidAddress(in.Thread) {
			return SendResult{}, usageErr("--thread is not a valid thread id", "Use letters, digits, dots, underscores, colons, at signs, plus signs, or hyphens, up to 128 characters")
		}
		if in.Task != "" && !ValidAddress(in.Task) {
			return SendResult{}, usageErr("The task id is not valid", "Use an akagent task id")
		}
		enc, err := EncodeMsg(MsgEnvelope{Thread: in.Thread, Task: in.Task, Text: in.Text})
		if err != nil {
			return SendResult{}, err
		}
		if len(enc) > MaxSendTextBytes {
			return SendResult{}, usageErr(fmt.Sprintf("The text is too long for a thread message: %d bytes after wrapping, limit %d", len(enc), MaxSendTextBytes), "Shorten the message or point to an artifact")
		}
		wire = enc
	}
	res := SendResult{ID: id, To: in.To, From: s.Address, ReplyTo: in.ReplyTo, Thread: in.Thread}
	own, _ := hostname()
	if bare, machine, remote := splitRemote(in.To, own); remote {
		// The other machine wraps the thread envelope itself.
		out, created, err := s.sendRemote(in, id, bare, machine)
		if err != nil {
			return SendResult{}, err
		}
		res.Created, res.State, res.Notice = created, out.State, out.Reason
		if out.State == SendRefused {
			return SendResult{}, &Error{Category: "refused", Message: out.Reason, Recovery: "Send it as a new message once that is fixed"}
		}
	} else {
		// This machine's own name is not part of the inbox address.
		to := in.To
		if m := workflowRemote.FindStringSubmatch(to); m != nil {
			to = m[1]
		}
		created, _, err := s.Store.CreateMessage(store.Message{ID: id, To: to, From: s.Address, Text: wire, ReplyTo: in.ReplyTo, CreatedAt: s.now()})
		if err != nil {
			var storeErr *store.Error
			if errors.As(err, &storeErr) && storeErr.Kind == store.KindConflict {
				return SendResult{}, &Error{Category: "conflict", Message: "That message id was already used with different content", Recovery: "Omit --id for a new message, or reuse the exact same content to retry"}
			}
			return SendResult{}, err
		}
		res.Created = created
	}
	// Record the sent message in its thread: the given thread, the thread of
	// the message it replies to, else a thread keyed by the recipient address.
	ix := s.index()
	thread := in.Thread
	if thread == "" {
		thread = in.To
		if in.ReplyTo != "" {
			if st, lerr := ix.Load(); lerr == nil {
				if t, ok := st.ThreadOf(in.ReplyTo); ok {
					thread = t
				}
			}
		}
	}
	res.Thread = thread
	if _, ierr := ix.Append(Record{Kind: "msg", ID: id, Thread: thread, Peer: in.To, Dir: "out", At: s.now(), Text: in.Text, Task: in.Task, ReplyTo: in.ReplyTo}); ierr != nil {
		res.Warning = "delivered, but not recorded in the thread history: " + errText(ierr)
	}
	return res, nil
}

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// newULID returns a 26 character ULID: 48 bits of millisecond time then 80
// random bits, so ids sort by creation time.
func (s *Service) newULID() string {
	var raw [16]byte
	ms := uint64(s.now().UnixMilli())
	for i := 5; i >= 0; i-- {
		raw[i] = byte(ms)
		ms >>= 8
	}
	if _, err := rand.Read(raw[6:]); err != nil {
		u, _ := uuid.NewV7()
		copy(raw[6:], u[6:])
	}
	// 128 bits as 26 base32 characters (the first holds 3 bits).
	out := make([]byte, 26)
	var acc, bits uint
	pos := 25
	for i := 15; i >= 0; i-- {
		acc |= uint(raw[i]) << bits
		bits += 8
		for bits >= 5 && pos >= 0 {
			out[pos] = crockford[acc&31]
			acc >>= 5
			bits -= 5
			pos--
		}
	}
	if pos >= 0 {
		out[pos] = crockford[acc&31]
	}
	return string(out)
}
