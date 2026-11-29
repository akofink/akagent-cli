package tui

import (
	"errors"
	"fmt"
	"sort"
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

// maxDiscovered bounds how many active task addresses the picker offers.
const maxDiscovered = 15

// Recipients lists active akagent tasks as task:<id> addresses. Agent inbox
// addresses are caller-chosen, so this is a convention, not a guarantee; the
// picker always offers typing an address.
func (b ServiceBackend) Recipients() []Recipient {
	svc, err := b.Open()
	if err != nil {
		return nil
	}
	ids, err := svc.Store.TaskIDs()
	if err != nil {
		return nil
	}
	type found struct {
		id    string
		title string
		beat  time.Time
	}
	var all []found
	for _, id := range ids {
		env, err := svc.Store.ReadManifest(id)
		if err != nil {
			continue
		}
		man, err := env.DecodeManifest()
		if err != nil || man.Lifecycle == "finished" || man.ArchiveState == "complete" || man.ExternalCompletion != nil {
			continue
		}
		all = append(all, found{id: id, title: man.Title, beat: man.HeartbeatAt})
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].beat.After(all[j].beat) })
	var out []Recipient
	for _, f := range all {
		if len(out) >= maxDiscovered {
			break
		}
		addr := "task:" + f.id
		if !operator.ValidAddress(addr) {
			continue
		}
		out = append(out, Recipient{Addr: addr, Label: "active task " + f.title})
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
		s.M.Sent(res.To)
	}
}

// RunScript applies a key script and returns the final screen.
func (s *Session) RunScript(keys []Key, w, h int) string {
	s.Refresh()
	for _, k := range keys {
		if s.M.Quit {
			break
		}
		s.Key(k)
	}
	return strings.Join(Render(s.M, w, h), "\n") + "\n"
}
