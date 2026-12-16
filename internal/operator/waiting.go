package operator

import "github.com/akofink/akagent-cli/internal/store"

// Waiting reports whether id is a blocking ask that still waits for the
// operator: stored, readable, not closed, not withdrawn by its sender and not
// expired. It reads only; unlike List it closes and acknowledges nothing.
func (s *Service) Waiting(id string) (it Item, waiting bool, err error) {
	m, err := s.Store.ReadMessage(s.Address, id)
	if store.IsKind(err, store.KindNotFound) {
		return Item{}, false, nil
	}
	if err != nil {
		return Item{}, false, err
	}
	it = toItem(m)
	if m.To != s.Address || m.AckedAt != nil || it.Malformed || !it.Blocking || it.Secret || expired(it.Envelope, s.now()) {
		return Item{}, false, nil
	}
	wd, werr := s.Store.ReadMessage(s.Address, withdrawPrefix+id)
	switch {
	case werr == nil:
		if b, ok := decodeWithdraw(wd.Text); ok && wd.From == m.From && b.Ask == id && wd.ReplyTo == id {
			return Item{}, false, nil
		}
	case !store.IsKind(werr, store.KindNotFound):
		return Item{}, false, werr
	}
	it.FromName = NewNamer(s.Store).Resolve(it.From, "", it.Task).Display
	return it, true, nil
}
