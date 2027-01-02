package tui

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
)

// Backend is everything the TUI needs from the outside world. The kill
// switch is consulted before any store access.
type Backend interface {
	Switch() operator.SwitchState
	List() (operator.ListResult, error)
	// Outcome says why an ask that left the list can no longer be answered.
	Outcome(id string) (operator.Outcome, error)
	Answer(operator.AnswerInput) error
	// AckFYI acknowledges the displayed notices from sender and reports how many
	// were closed and how many were left open because they changed.
	AckFYI(sender string, displayed map[string]uint64) (acked, changed int, err error)
	Dismiss(id, note string, revision uint64) error
	Send(operator.SendInput) (operator.SendResult, error)
	// Threads lists conversations (ingesting new incoming messages first).
	Threads() (operator.ThreadList, error)
	// Thread loads one conversation; markRead clears its unread marker.
	Thread(id string, markRead bool) (operator.ThreadView, error)
	// Recipients returns best-effort discovered addresses, listening agents
	// first; it never fails the UI.
	Recipients() []Recipient
	// Listening returns the live receivers. It is cheap enough for every poll.
	Listening() []Recipient
	// Delivery reads where a sent message stands in the store.
	Delivery(id, to string) (operator.DeliveryState, error)
	Now() time.Time
}

// ServiceBackend is the real backend. It opens the message store on every
// call so a store that comes back is picked up, and so a disabled feature
// never touches it.
type ServiceBackend struct {
	Open func() (*operator.Service, error)
	// Finder discovers receivers and keeps a short cache. Nil discovers afresh
	// each call.
	Finder *operator.ListenerFinder
	// Pending shares bounded message reads between refreshes.
	Pending *operator.PendingInbox
}

func (b ServiceBackend) openView() (*operator.Service, error) {
	svc, err := b.Open()
	if err == nil {
		svc.Pending = b.Pending
	}
	return svc, err
}

func (b ServiceBackend) ResetPending() { b.Pending.Reset() }

func (b ServiceBackend) Switch() operator.SwitchState { return operator.CheckSwitch() }

func (b ServiceBackend) Now() time.Time { return time.Now() }

func (b ServiceBackend) List() (operator.ListResult, error) {
	svc, err := b.openView()
	if err != nil {
		return operator.ListResult{}, err
	}
	return svc.List()
}

func (b ServiceBackend) Outcome(id string) (operator.Outcome, error) {
	svc, err := b.Open()
	if err != nil {
		return "", err
	}
	return svc.Outcome(id)
}

func (b ServiceBackend) Answer(in operator.AnswerInput) error {
	svc, err := b.Open()
	if err != nil {
		return err
	}
	_, err = svc.Answer(in)
	return err
}

func (b ServiceBackend) AckFYI(sender string, displayed map[string]uint64) (int, int, error) {
	svc, err := b.Open()
	if err != nil {
		return 0, 0, err
	}
	res, err := svc.AckFYIRevisions(sender, displayed)
	return res.Acked, len(res.Changed), err
}

func (b ServiceBackend) Dismiss(id, note string, revision uint64) error {
	svc, err := b.Open()
	if err != nil {
		return err
	}
	_, err = svc.DismissRevision(id, note, &revision)
	return err
}

func (b ServiceBackend) Send(in operator.SendInput) (operator.SendResult, error) {
	svc, err := b.Open()
	if err != nil {
		return operator.SendResult{}, err
	}
	return svc.Send(in)
}

func (b ServiceBackend) Threads() (operator.ThreadList, error) {
	svc, err := b.openView()
	if err != nil {
		return operator.ThreadList{}, err
	}
	svc.Finder = b.Finder
	return svc.Threads()
}

func (b ServiceBackend) Thread(id string, markRead bool) (operator.ThreadView, error) {
	svc, err := b.openView()
	if err != nil {
		return operator.ThreadView{}, err
	}
	svc.Finder = b.Finder
	return svc.Thread(id, 0, markRead)
}

func toRecipient(r operator.Recipient) Recipient {
	out := Recipient{Mailbox: r.Source == operator.SourceMailbox, Machine: r.Machine, Hidden: r.Hidden, Addr: r.Addr, Name: r.Name, NameSource: r.NameSource, Tag: r.Tag, CLI: r.CLI, Where: r.Where, At: r.At, Wake: r.Wake, WakeHeld: r.WakeHeld, Why: r.Why, Session: r.Session, AlsoRegistered: r.AlsoRegistered, Asked: r.Asked, Stale: r.Stale, StaleBy: r.StaleBy}
	if r.Source == operator.SourceTaskConvention {
		out.Badge = r.Status
		out.Finished = r.Tier == operator.TierFinished
		out.Label = r.Addr
	}
	return out
}

// Recipients lists who a message can go to: agents with a live registered
// receiver first, tagged listening, then the task:<id> convention entries
// ranked by task status, tagged no listener (task records carry no inbox
// address, so task:<id> is a convention nobody necessarily reads). The picker
// always offers typing an address too.
func (b ServiceBackend) Recipients() []Recipient {
	svc, err := b.Open()
	if err != nil {
		return nil
	}
	list, _ := svc.Recipients(b.Finder)
	var out []Recipient
	for _, r := range list {
		out = append(out, toRecipient(r))
	}
	return out
}

// Listening lists the agents with a live registered receiver.
func (b ServiceBackend) Listening() []Recipient {
	svc, err := b.Open()
	if err != nil {
		return nil
	}
	f := b.Finder
	if f == nil {
		f = &operator.ListenerFinder{}
	}
	idx := svc.RecipientIndex(f)
	var out []Recipient
	for _, l := range idx {
		if !l.Listening {
			continue
		}
		out = append(out, Recipient{Addr: l.Addr, Name: l.Name, NameSource: l.NameSource, Tag: TagListening, CLI: l.CLI, Where: l.Where, At: l.UpdatedAt, Wake: l.Wake, WakeHeld: l.WakeHeld(), Session: l.Session})
	}
	return out
}

var background atomic.Bool

// Background sends the messages that waited for a machine and refreshes the
// other machines' mailboxes, without holding up the view. A view that only
// reads, as in an agent's environment, does neither.
func (b ServiceBackend) Background() {
	if !background.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer background.Store(false)
		svc, err := b.Open()
		if err != nil || svc.ReadOnly {
			return
		}
		_, _ = svc.Flush()
		f := b.Finder
		if f == nil {
			f = operator.NewListenerFinder()
		}
		svc.RefreshMailboxes(f, false)
	}()
}

// Cancel withdraws a message that still waits for its machine.
func (b ServiceBackend) Cancel(id string) (operator.Outgoing, error) {
	svc, err := b.Open()
	if err != nil {
		return operator.Outgoing{}, err
	}
	return svc.CancelWaiting(id)
}

// Drafts reads the unsent text kept from before.
func (b ServiceBackend) Drafts() map[string]string {
	svc, err := b.Open()
	if err != nil {
		return nil
	}
	return svc.Drafts()
}

// SaveDrafts keeps the changed drafts, except from a view that only reads.
func (b ServiceBackend) SaveDrafts(changed map[string]string) error {
	svc, err := b.Open()
	if err != nil || svc.ReadOnly {
		return err
	}
	return svc.SaveDrafts(changed)
}

// drafts is the backend that keeps unsent text, when it does.
type drafts interface {
	Drafts() map[string]string
	SaveDrafts(map[string]string) error
}

// SaveDrafts writes the drafts that changed. A failure keeps the view usable:
// the text stays in it.
func (s *Session) SaveDrafts() {
	b, ok := s.B.(drafts)
	if !ok || !s.draftsLoaded || !s.B.Switch().Enabled {
		return
	}
	if changed := s.M.TakeDrafts(); changed != nil {
		_ = b.SaveDrafts(changed)
	}
}

// Delivery reads the state of a sent message from the store.
func (b ServiceBackend) Delivery(id, to string) (operator.DeliveryState, error) {
	svc, err := b.Open()
	if err != nil {
		return operator.DeliveryState{}, err
	}
	f := b.Finder
	if f == nil {
		f = &operator.ListenerFinder{}
	}
	return svc.Delivery(f, id, to)
}

// Session joins a model to a backend.
type Session struct {
	M *Model
	B Backend
	// Watch notices when the installed binary changes. Nil (scripted runs and
	// tests) turns update detection off, so --keys output stays deterministic.
	Watch Watcher
	// Coordinator is an optional read-only route lookup on entry to help.
	Coordinator  func() CoordinatorRoute
	draftsLoaded bool
}

// Watcher reports whether the installed akagent changed, and can say whether
// it can be started now.
type Watcher interface {
	Changed() bool
	Runnable() error
}

// ErrRestart is returned by Run after the terminal is restored when the
// operator asked to restart into the updated binary.
var ErrRestart = errors.New("restart requested")

// NewSession builds a session for the local machine.
func NewSession(b Backend, refresh time.Duration) *Session {
	m := New(strings.TrimPrefix(operator.Address(), "operator:"), refresh)
	if agent, marker := operator.AgentEnvironment(); agent {
		m.ReadOnly = marker
	}
	m.Now = b.Now()
	return &Session{M: m, B: b}
}

func errText(err error) string {
	var opErr *operator.Error
	if errors.As(err, &opErr) {
		return opErr.Message
	}
	return err.Error()
}

// Refresh re-evaluates the kill switch, then reloads the queue.
func (s *Session) Refresh() {
	now := s.B.Now()
	if sw := s.B.Switch(); !sw.Enabled {
		s.M.SetDisabled(sw.Reason, now)
		s.draftsLoaded = false
		return
	}
	if b, ok := s.B.(drafts); ok {
		if !s.draftsLoaded {
			s.M.SetDrafts(b.Drafts())
			s.draftsLoaded = true
		}
		s.SaveDrafts()
	}
	res, err := s.B.List()
	if err != nil {
		s.M.SetOffline(errText(err), now)
		return
	}
	if id := s.M.watchedAsk(); id != "" && !listed(res.Items, id) {
		if out, oerr := s.B.Outcome(id); oerr == nil && out == operator.OutcomeWithdrawn {
			s.M.withdrawWatched(&res, id)
		}
	}
	s.M.SetData(res, now)
	if b, ok := s.B.(interface{ Background() }); ok {
		b.Background()
	}
	s.M.SetListening(s.B.Listening())
	for _, e := range s.M.PendingDeliveries() {
		if st, derr := s.B.Delivery(e.ID, e.To); derr == nil {
			s.M.SetDelivery(e.ID, st)
		}
	}
	if s.Watch != nil {
		s.M.SetUpdated(s.Watch.Changed())
	}
	if tl, terr := s.B.Threads(); terr != nil {
		s.M.SetThreadError(errText(terr))
	} else {
		s.M.SetThreads(tl)
	}
	if id := s.M.OpenThreadID(); id != "" {
		if v, terr := s.B.Thread(id, true); terr != nil {
			s.M.SetThreadError(errText(terr))
		} else {
			s.M.SetThread(v)
		}
	}
}

// Key applies a key and performs the effects it queued.
func (s *Session) Key(k Key) {
	wasHelp := s.M.Mode == ModeHelp
	editing := s.M.Editing()
	s.M.HandleKey(k)
	if s.Coordinator != nil && !wasHelp && s.M.Mode == ModeHelp {
		s.M.coordinatorRoute = s.Coordinator()
	}
	s.RunEffects()
	if editing && !s.M.Editing() || s.M.Quit {
		s.SaveDrafts()
	}
}

// RunEffects performs queued effects, refreshing after any store change.
func (s *Session) RunEffects() {
	for _, e := range s.M.TakeEffects() {
		switch e.Kind {
		case EffQuit:
			s.M.Quit = true
		case EffRefresh:
			if b, ok := s.B.(interface{ ResetPending() }); ok {
				b.ResetPending()
			}
			s.Refresh()
		case EffRestart:
			if s.Watch == nil {
				s.M.Message = "restart is not available here; quit and rerun akagent operator"
			} else if err := s.Watch.Runnable(); err != nil {
				s.M.Message = "cannot restart (" + errText(err) + "); quit and rerun akagent operator"
			} else {
				s.M.Restart, s.M.Quit = true, true
			}
		case EffDiscover:
			if sw := s.B.Switch(); sw.Enabled {
				s.mutate(e)
			}
		default:
			if sw := s.B.Switch(); !sw.Enabled {
				s.M.SetDisabled(sw.Reason, s.B.Now())
				continue
			}
			s.mutate(e)
			s.Refresh()
		}
	}
}

func (s *Session) mutate(e Effect) {
	switch e.Kind {
	case EffAnswer:
		if err := s.B.Answer(e.Answer); err != nil {
			// A card refusal leaves the ask open and on screen, and the line
			// fits an 80 column footer.
			switch {
			case operator.IsCardChanged(err):
				s.M.Message = "not answered: card changed; sender must revise it, or x dismisses"
				return
			case operator.IsCardUnreadable(err):
				s.M.Message = "not answered: card unreadable; sender must revise it, or x dismisses"
				return
			}
			s.refused(e, err)
			return
		}
		s.M.Done(fmt.Sprintf("answered %s", e.Summary), e.ID)
	case EffAckFYI:
		n, changed, err := s.B.AckFYI(e.Sender, e.Displayed)
		if err != nil {
			s.M.Done("error: " + errText(err))
			return
		}
		message := fmt.Sprintf("acknowledged %d notices", n)
		if changed > 0 {
			message += fmt.Sprintf("; %d changed and left open, review them", changed)
		}
		if e.Noted > 0 {
			message += fmt.Sprintf("; %d with a note left open", e.Noted)
		}
		s.M.Done(message)
	case EffDismiss:
		if err := s.B.Dismiss(e.ID, e.Note, e.Revision); err != nil {
			s.refused(e, err)
			return
		}
		s.M.Done("dismissed (the asker was told)", e.ID)
	case EffCancel:
		b, ok := s.B.(interface {
			Cancel(string) (operator.Outgoing, error)
		})
		if !ok {
			return
		}
		o, err := b.Cancel(e.ID)
		if err != nil {
			s.M.Done("error: " + errText(err))
			return
		}
		s.M.SetDelivery(e.ID, operator.DeliveryState{State: o.State, At: o.ClosedAt})
		message := "cancelled; it is not sent"
		if o.Attempts > 0 {
			message = "cancelled; an earlier attempt may have reached " + o.Machine
		}
		s.M.Done(message)
	case EffDiscover:
		s.M.AddRecipients(s.B.Recipients())
	case EffSend:
		res, err := s.B.Send(e.Send)
		if err != nil {
			s.M.SendFailed(errText(err))
			return
		}
		s.M.SentResult(res, e.Send.Thread, s.B.Now())
	case EffThreadOpen:
		v, err := s.B.Thread(e.ID, true)
		if err != nil {
			s.M.SetThreadError(errText(err))
			s.M.Done("error: " + errText(err))
			return
		}
		s.M.SetThread(v)
	}
}

// refused reports a failed answer or dismiss. When the ask turns out to be
// withdrawn, the view and any typed answer stay, for the next refresh to mark.
func (s *Session) refused(e Effect, err error) {
	message := "error: " + errText(err)
	if out, oerr := s.B.Outcome(e.ID); oerr != nil || out != operator.OutcomeWithdrawn {
		s.M.Done(message)
		return
	}
	s.M.Message = message
	if e.Answer.Text != "" {
		s.M.Mode, s.M.inputKind, s.M.inputID, s.M.input = ModeInput, "text", e.ID, e.Answer.Text
	}
}

// RunScript applies a key script and returns the final screen.
func (s *Session) RunScript(keys []Key, w, h int) string {
	s.M.SetSize(w, h)
	s.Refresh()
	for _, k := range keys {
		if s.M.Quit {
			break
		}
		s.Key(k)
	}
	s.SaveDrafts()
	return strings.Join(Render(s.M, w, h), "\n") + "\n"
}
