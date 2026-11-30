package operator

import (
	"slices"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

// A periodic full scan detects out-of-band edits that do not change the
// directory (for example an in-place repair). Normal sends and acks rename a
// record, so the very next poll sees them without waiting for this interval.
const pendingRescan = 30 * time.Second

// PendingInbox caches only a successful bounded pending batch, not history.
// A dashboard session owns it and uses it serially; one-shot callers leave it nil.
type PendingInbox struct {
	root, address string
	stamp         store.MessagesStamp
	scannedAt     time.Time
	messages      []store.Message
	total         int
}

// Reset forces the next read to scan, even if directory metadata is unchanged.
func (p *PendingInbox) Reset() {
	if p != nil {
		*p = PendingInbox{}
	}
}

func (s *Service) pendingMessages() ([]store.Message, int, error) {
	p := s.Pending
	if p == nil {
		return s.Store.PendingMessageBatch(s.Address, MaxVisible)
	}
	root, now, stamp := s.Store.Root(), s.Now(), s.Store.MessagesStamp()
	age := now.Sub(p.scannedAt)
	if p.root == root && p.address == s.Address && stamp.Exists && stamp == p.stamp && age >= 0 && age < pendingRescan {
		return p.messages, p.total, nil
	}
	p.Reset()
	messages, total, err := s.Store.PendingMessageBatch(s.Address, MaxVisible)
	// Never publish a snapshot under a newer stamp if a writer raced the scan.
	if err == nil && stamp.Exists && stamp == s.Store.MessagesStamp() {
		*p = PendingInbox{root: root, address: s.Address, stamp: stamp, scannedAt: now, messages: slices.Clone(messages), total: total}
	}
	return messages, total, err
}
