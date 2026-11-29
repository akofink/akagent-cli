package tui

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
)

// Backend is everything the TUI needs from the outside world. The kill
// switch is consulted before any store access.
type Backend interface {
	Switch() operator.SwitchState
	List() (operator.ListResult, error)
	Answer(operator.AnswerInput) error
	AckFYI(sender string) (int, error)
	Dismiss(id string) error
	Send(operator.SendInput) (operator.SendResult, error)
	// Threads lists conversations (ingesting new incoming messages first).
	Threads() (operator.ThreadList, error)
	// Thread loads one conversation; markRead clears its unread marker.
	Thread(id string, markRead bool) (operator.ThreadView, error)
	// Recipients returns best-effort discovered addresses; it never fails the UI.
	Recipients() []Recipient
	Now() time.Time
}

// ServiceBackend is the real backend. It opens the message store on every
// call so a store that comes back is picked up, and so a disabled feature
// never touches it.
type ServiceBackend struct {
	Open func() (*operator.Service, error)
}

func (b ServiceBackend) Switch() operator.SwitchState { return operator.CheckSwitch() }

func (b ServiceBackend) Now() time.Time { return time.Now() }

func (b ServiceBackend) List() (operator.ListResult, error) {
	svc, err := b.Open()
	if err != nil {
		return operator.ListResult{}, err
	}
	return svc.List()
}

func (b ServiceBackend) Answer(in operator.AnswerInput) error {
	svc, err := b.Open()
	if err != nil {
		return err
	}
	_, err = svc.Answer(in)
	return err
}

func (b ServiceBackend) AckFYI(sender string) (int, error) {
	svc, err := b.Open()
	if err != nil {
		return 0, err
	}
	res, err := svc.AckFYI(sender)
	return res.Acked, err
}

func (b ServiceBackend) Dismiss(id string) error {
	svc, err := b.Open()
	if err != nil {
		return err
	}
	_, err = svc.Dismiss(id, "")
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
	svc, err := b.Open()
	if err != nil {
		return operator.ThreadList{}, err
	}
	return svc.Threads()
}

func (b ServiceBackend) Thread(id string, markRead bool) (operator.ThreadView, error) {
	svc, err := b.Open()
	if err != nil {
		return operator.ThreadView{}, err
	}
	return svc.Thread(id, 0, markRead)
}

// Recipients lists akagent tasks ranked by status as task:<id> addresses.
// Task and execution records carry no inbox address, so task:<id> is a
// convention, not a guarantee; the picker always offers typing an address.
func (b ServiceBackend) Recipients() []Recipient {
	svc, err := b.Open()
	if err != nil {
		return nil
	}
	now := svc.Now()
	var out []Recipient
	for _, sg := range svc.Suggest() {
		badge := sg.Status
		if sg.Tier == operator.TierFinished {
			badge += " " + age(now.Sub(sg.At))
		}
		out = append(out, Recipient{Addr: sg.Addr, Name: sg.Title, Badge: badge, Label: sg.Addr})
	}
	return out
}

// Session joins a model to a backend.
type Session struct {
	M *Model
	B Backend
}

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
		return
	}
	res, err := s.B.List()
	if err != nil {
		s.M.SetOffline(errText(err), now)
		return
	}
	s.M.SetData(res, now)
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
	s.M.HandleKey(k)
	s.RunEffects()
}

// RunEffects performs queued effects, refreshing after any store change.
func (s *Session) RunEffects() {
	for _, e := range s.M.TakeEffects() {
		switch e.Kind {
		case EffQuit:
			s.M.Quit = true
		case EffRefresh:
			s.Refresh()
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
			s.M.Done("error: " + errText(err))
			return
		}
		s.M.Done(fmt.Sprintf("answered %s", e.Summary), e.ID)
	case EffBatch:
		sent, failed := 0, 0
		var last string
		for _, in := range e.Batch {
			if err := s.B.Answer(in); err != nil {
				failed++
				last = errText(err)
				continue
			}
			sent++
			s.M.Done("", in.ID)
		}
		msg := fmt.Sprintf("batch: %d answered", sent)
		if failed > 0 {
			msg += fmt.Sprintf(", %d failed (%s)", failed, last)
		}
		s.M.Done(msg)
	case EffAckFYI:
		n, err := s.B.AckFYI(e.Sender)
		if err != nil {
			s.M.Done("error: " + errText(err))
			return
		}
		s.M.Done(fmt.Sprintf("acknowledged %d notices", n))
	case EffDismiss:
		if err := s.B.Dismiss(e.ID); err != nil {
			s.M.Done("error: " + errText(err))
			return
		}
		s.M.Done("dismissed (the asker was told)", e.ID)
	case EffDiscover:
		s.M.AddRecipients(s.B.Recipients())
	case EffSend:
		res, err := s.B.Send(e.Send)
		if err != nil {
			s.M.SendFailed(errText(err))
			return
		}
		s.M.SentIn(res.To, e.Send.Thread)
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
	return strings.Join(Render(s.M, w, h), "\n") + "\n"
}
