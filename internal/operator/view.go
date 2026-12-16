package operator

// Outcome says where an ask stands, for a view that drew it and needs to tell
// the operator why it can no longer be answered.
type Outcome string

const (
	OutcomeOpen      Outcome = "open"
	OutcomeWithdrawn Outcome = "withdrawn"
	OutcomeExpired   Outcome = "expired"
	// OutcomeClosed is an ask that was answered, dismissed, or acknowledged.
	OutcomeClosed Outcome = "closed"
)

// Lookup returns one ask as it is stored now, open or closed.
func (s *Service) Lookup(id string) (Item, error) {
	m, err := s.Store.ReadMessage(s.Address, id)
	if err != nil {
		return Item{}, err
	}
	if !isAskText(m.Text) {
		return Item{}, &Error{Category: "not_found", Message: "That id is not an ask", Recovery: "Run `akagent operator list` for open asks"}
	}
	it := toItem(m)
	it.FromName = NewNamer(s.Store).Resolve(it.From, "", it.Task).Display
	return it, nil
}

// Outcome reports whether an ask is open and, when it is not, why. It changes
// nothing: an expired or withdrawn ask that no refresh has closed yet is
// reported as expired or withdrawn and left for the refresh.
func (s *Service) Outcome(id string) (Outcome, error) {
	m, err := s.Store.ReadMessage(s.Address, id)
	if err != nil {
		return "", err
	}
	exists := func(inbox, id string) bool {
		_, rerr := s.Store.ReadMessage(inbox, id)
		return rerr == nil
	}
	if exists(m.From, "ans-"+id) || exists(m.From, "dis-"+id) {
		return OutcomeClosed, nil
	}
	if wd, werr := s.Store.ReadMessage(s.Address, withdrawPrefix+id); werr == nil && wd.From == m.From {
		return OutcomeWithdrawn, nil
	}
	env, ok := DecodeEnvelope(m.Text)
	switch {
	case m.AckedAt == nil:
		if ok && expired(env, s.now()) {
			return OutcomeExpired, nil
		}
		return OutcomeOpen, nil
	case exists(m.From, "exp-"+id), ok && expired(env, *m.AckedAt):
		return OutcomeExpired, nil
	}
	return OutcomeClosed, nil
}

// CardProblem reports why an answer to this ask would be refused for its card
// file, or nil. A view uses it to say so before the operator picks an answer,
// and passes the reader it will give Answer as ReadCard.
func (it Item) CardProblem(read CardReader) error {
	return checkCard(it.message(), read)
}
