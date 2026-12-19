package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	messageSchemaVersion = 1
	messageLockID        = "messages"
	maxMessageIDBytes    = 128
	maxMessageAddress    = 128
	maxMessageTextBytes  = 16 * 1024
	maxMessageArtifact   = 2048
)

var messageAddressPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@+-]{0,127}$`)

// Message is a bounded, caller-authored communication record. Sender and
// recipient values are metadata only; they confer no lifecycle authority.
type Message struct {
	ID        string     `json:"id"`
	To        string     `json:"to"`
	From      string     `json:"from"`
	CreatedAt time.Time  `json:"created_at"`
	Text      string     `json:"text"`
	ReplyTo   string     `json:"reply_to,omitempty"`
	Artifact  string     `json:"artifact,omitempty"`
	AckedAt   *time.Time `json:"acked_at,omitempty"`
	AckedBy   string     `json:"acked_by,omitempty"`
	Revision  uint64     `json:"revision,omitempty"`
	Changed   string     `json:"changed,omitempty"`
	// CardDigest fingerprints an ask's local artifact as of its last send or
	// revision. It is not part of a message's identity for idempotent retries.
	CardDigest string `json:"card_digest,omitempty"`
	// CardCopy is the path of the private copy of an ask's card, kept so the
	// card outlives Artifact. Empty when no copy is kept.
	CardCopy string `json:"card_copy,omitempty"`
}

type messageEnvelope struct {
	SchemaVersion int       `json:"schema_version"`
	Kind          string    `json:"kind"`
	ObservedAt    time.Time `json:"observed_at"`
	Message       Message   `json:"message"`
}

// CreateMessage persists a message once by globally unique ID. An equivalent
// retry returns created=false; reusing the ID with different content conflicts.
func (s *Store) CreateMessage(message Message) (created bool, existing Message, err error) {
	return s.createMessageGuarded(message, nil)
}

// CreateMessageIfUnchanged sends a reply only for the ask version read by its caller.
func (s *Store) CreateMessageIfUnchanged(message Message, ask Message) (bool, Message, error) {
	return s.createMessageGuarded(message, &ask)
}

func (s *Store) createMessageGuarded(message Message, ask *Message) (created bool, existing Message, err error) {
	if err := validateMessage(message); err != nil {
		return false, Message{}, err
	}
	if message.CreatedAt.IsZero() {
		message.CreatedAt = time.Now().UTC()
	} else {
		message.CreatedAt = message.CreatedAt.UTC()
	}
	err = s.WithLock(messageLockID, func() error {
		if ask != nil {
			current, err := s.readMessageLocked(ask.ID)
			if err != nil {
				return err
			}
			if current.To != ask.To || current.AckedAt != nil || current.Revision != ask.Revision {
				return newError(KindConflict, "The ask changed or closed", "Refresh the ask before responding")
			}
			for _, prefix := range []string{"ans-", "dis-", "exp-", "wd-"} {
				id := prefix + ask.ID
				if id == message.ID {
					continue
				}
				_, err := s.readMessageLocked(id)
				if err == nil {
					return newError(KindConflict, "The ask is closing", "Inspect the existing reply")
				}
				if !IsKind(err, KindNotFound) {
					return err
				}
			}
		}
		path := s.messagePath(message.ID)
		data, readErr := s.readOwnedFile(path)
		if readErr == nil {
			existing, readErr = decodeMessage(path, data)
			if readErr != nil {
				return readErr
			}
			if sameMessageInput(existing, message) {
				return nil
			}
			return newError(KindConflict, "Message ID is already used with different content", "Send again with a new message ID")
		}
		if !IsKind(readErr, KindNotFound) {
			return readErr
		}
		if err := s.ensureDir(s.messagesDir(), "messages directory"); err != nil {
			return err
		}
		envelope := messageEnvelope{SchemaVersion: messageSchemaVersion, Kind: "message", ObservedAt: message.CreatedAt, Message: message}
		encoded, marshalErr := json.MarshalIndent(envelope, "", "  ")
		if marshalErr != nil {
			return internalError("encode a message", "Retry the send operation")
		}
		if err := s.atomicallyWrite(path, append(encoded, '\n')); err != nil {
			return err
		}
		created = true
		existing = message
		return nil
	})
	return created, existing, err
}

// ReviseAskMessage atomically replaces an open ask after checking its sender and closure receipts.
func (s *Store) ReviseAskMessage(inbox, id, from, text, artifact, cardCopy, cardDigest, changed string, expected uint64) (Message, error) {
	var result Message
	if err := validateMessageID(id); err != nil {
		return result, err
	}
	err := s.WithLock(messageLockID, func() error {
		current, err := s.readMessageLocked(id)
		if err != nil {
			return err
		}
		if current.To != inbox {
			return newError(KindNotFound, "Ask not found", "Check the ask ID")
		}
		if current.From != from {
			return newError(KindConflict, "Ask sender differs", "Use the original sender")
		}
		if current.AckedAt != nil {
			return newError(KindConflict, "Ask is closed", "Create a new ask")
		}
		if current.Revision != expected {
			return newError(KindConflict, "Ask changed", "Inspect the ask before retrying")
		}
		for _, prefix := range []string{"ans-", "dis-", "exp-", "wd-"} {
			_, err := s.readMessageLocked(prefix + id)
			if err == nil {
				return newError(KindConflict, "Ask is closing or closed", "Inspect the ask before retrying")
			}
			if !IsKind(err, KindNotFound) {
				return err
			}
		}
		if current.Text == text && current.Artifact == artifact && current.CardCopy == cardCopy && current.CardDigest == cardDigest {
			result = current
			return nil
		}
		current.Text, current.Artifact, current.CardCopy, current.CardDigest, current.Changed = text, artifact, cardCopy, cardDigest, changed
		current.Revision++
		if err := validateMessage(current); err != nil {
			return err
		}
		data, err := json.MarshalIndent(messageEnvelope{SchemaVersion: messageSchemaVersion, Kind: "message", ObservedAt: current.CreatedAt, Message: current}, "", "  ")
		if err != nil {
			return err
		}
		if err := s.atomicallyWrite(s.messagePath(id), append(data, '\n')); err != nil {
			return err
		}
		result = current
		return nil
	})
	return result, err
}

func (s *Store) readMessageLocked(id string) (Message, error) {
	path := s.messagePath(id)
	data, err := s.readOwnedFile(path)
	if err != nil {
		return Message{}, err
	}
	return decodeMessage(path, data)
}

// ReadMessage returns a message only when it belongs to the addressed inbox.
func (s *Store) ReadMessage(inbox, id string) (Message, error) {
	if err := validateMessageAddress("inbox", inbox); err != nil {
		return Message{}, err
	}
	if err := validateMessageID(id); err != nil {
		return Message{}, err
	}
	var message Message
	err := s.WithLock(messageLockID, func() error {
		data, err := s.readOwnedFile(s.messagePath(id))
		if err != nil {
			return err
		}
		message, err = decodeMessage(s.messagePath(id), data)
		if err != nil {
			return err
		}
		if message.To != inbox {
			return newError(KindNotFound, "Message is not available in this inbox", "Check the recipient address and message ID")
		}
		return nil
	})
	return message, err
}

// PendingMessages returns the oldest unacknowledged messages for inbox, in
// deterministic creation-time and ID order. Reading never acknowledges.
func (s *Store) PendingMessages(inbox string, limit int) ([]Message, error) {
	messages, _, err := s.PendingMessageBatch(inbox, limit)
	return messages, err
}

// PendingMessageBatch returns at most limit pending messages and the total
// number pending for the addressed inbox.
func (s *Store) PendingMessageBatch(inbox string, limit int) ([]Message, int, error) {
	if err := validateMessageAddress("inbox", inbox); err != nil {
		return nil, 0, err
	}
	if limit < 1 || limit > 100 {
		return nil, 0, newError(KindUsage, "Message batch limit must be between 1 and 100", "Use --limit with a value from 1 through 100")
	}
	pending := make([]Message, 0, limit)
	err := s.ScanMessages(func(message Message) bool {
		if message.To == inbox && message.AckedAt == nil {
			pending = append(pending, message)
		}
		return true
	})
	if err != nil {
		return nil, 0, err
	}
	sort.Slice(pending, func(i, j int) bool {
		if pending[i].CreatedAt.Equal(pending[j].CreatedAt) {
			return pending[i].ID < pending[j].ID
		}
		return pending[i].CreatedAt.Before(pending[j].CreatedAt)
	})
	total := len(pending)
	if total > limit {
		pending = pending[:limit]
	}
	return pending, total, nil
}

// AcknowledgeMessage records the first explicit acknowledgement. Equivalent
// retries are idempotent and preserve the original ack identity and time.
func (s *Store) AcknowledgeMessage(inbox, id, by string, at time.Time) (Message, bool, error) {
	return s.acknowledgeMessage(inbox, id, by, at, nil)
}

// AcknowledgeMessageIfUnchanged closes only the ask version inspected by the caller.
func (s *Store) AcknowledgeMessageIfUnchanged(inbox, id, by string, at time.Time, expected uint64) (Message, bool, error) {
	return s.acknowledgeMessage(inbox, id, by, at, &expected)
}

func (s *Store) acknowledgeMessage(inbox, id, by string, at time.Time, expected *uint64) (Message, bool, error) {
	if err := validateMessageAddress("inbox", inbox); err != nil {
		return Message{}, false, err
	}
	if err := validateMessageID(id); err != nil {
		return Message{}, false, err
	}
	if err := validateMessageAddress("acknowledger", by); err != nil {
		return Message{}, false, err
	}
	var message Message
	changed := false
	err := s.WithLock(messageLockID, func() error {
		path := s.messagePath(id)
		data, err := s.readOwnedFile(path)
		if err != nil {
			return err
		}
		message, err = decodeMessage(path, data)
		if err != nil {
			return err
		}
		if message.To != inbox {
			return newError(KindNotFound, "Message is not available in this inbox", "Check the recipient address and message ID")
		}
		if message.AckedAt != nil {
			return nil
		}
		if expected != nil && message.Revision != *expected {
			return newError(KindConflict, "The ask changed", "Refresh the ask before responding")
		}
		if at.IsZero() {
			at = time.Now().UTC()
		} else {
			at = at.UTC()
		}
		message.AckedAt = &at
		message.AckedBy = by
		encoded, marshalErr := json.MarshalIndent(messageEnvelope{SchemaVersion: messageSchemaVersion, Kind: "message", ObservedAt: message.CreatedAt, Message: message}, "", "  ")
		if marshalErr != nil {
			return internalError("encode message acknowledgement", "Retry the acknowledgement")
		}
		if err := s.atomicallyWrite(path, append(encoded, '\n')); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return message, changed, err
}

// MessagesStamp is a cheap change indicator for the messages directory. Sends
// and acknowledgements rename a temporary file into it, which updates its
// modification time. It is advisory: callers should still rescan periodically.
type MessagesStamp struct {
	ModTimeNanos int64
	Size         int64
	Exists       bool
	device       uint64
	inode        uint64
	mode         os.FileMode
}

// MessagesStamp stats the messages directory without taking the message lock.
func (s *Store) MessagesStamp() MessagesStamp {
	info, err := os.Lstat(s.messagesDir())
	if err != nil || !info.IsDir() {
		return MessagesStamp{}
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return MessagesStamp{}
	}
	return MessagesStamp{ModTimeNanos: info.ModTime().UnixNano(), Size: info.Size(), Exists: true,
		device: uint64(stat.Dev), inode: stat.Ino, mode: info.Mode()}
}

// ScanMessages streams every retained message to fn in directory order, one
// decoded record at a time, so a caller can aggregate without holding the
// whole store in memory. fn returns false to stop early. The message lock is
// held for the scan, so fn must not call back into the store.
func (s *Store) ScanMessages(fn func(Message) bool) error {
	return s.WithLock(messageLockID, func() error {
		dir, err := s.openOwned(s.messagesDir(), true)
		if IsKind(err, KindNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		entries, err := dir.ReadDir(-1)
		defer func() { _ = dir.Close() }()
		if err != nil {
			return internalError("list message records", "Check the message store and retry")
		}
		dirFD := int(dir.Fd())
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), tempPrefix) {
				continue
			}
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				return malformedError("Message store contains an unexpected entry", "Inspect and repair the message store")
			}
			path := filepath.Join(s.messagesDir(), entry.Name())
			// ReadDir names are single components. Open relative to the
			// validated directory and refuse symlinks at the final component.
			fd, err := unix.Openat(dirFD, entry.Name(), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
			if err != nil {
				return pathOpenError(path, err)
			}
			data, err := readOwnedRecord(os.NewFile(uintptr(fd), path), path)
			if err != nil {
				return err
			}
			message, err := decodeMessage(path, data)
			if err != nil {
				return err
			}
			if s.messagePath(message.ID) != path {
				return malformedError("Message filename does not match its ID", "Inspect and repair the message store")
			}
			if !fn(message) {
				break
			}
		}
		if err := dir.Close(); err != nil {
			return internalError("close the message directory", "Retry the command")
		}
		return nil
	})
}

func validateMessage(message Message) error {
	if err := validateMessageID(message.ID); err != nil {
		return err
	}
	if err := validateMessageAddress("recipient", message.To); err != nil {
		return err
	}
	if err := validateMessageAddress("sender", message.From); err != nil {
		return err
	}
	if strings.TrimSpace(message.Text) == "" || len(message.Text) > maxMessageTextBytes {
		return newError(KindUsage, "Message text must contain 1 through 16384 bytes", "Provide bounded non-empty text with --text")
	}
	if len(message.Artifact) > maxMessageArtifact {
		return newError(KindUsage, "Artifact reference exceeds 2048 bytes", "Use a shorter artifact reference")
	}
	if message.ReplyTo != "" {
		if err := validateMessageID(message.ReplyTo); err != nil {
			return err
		}
	}
	if message.AckedAt != nil || message.AckedBy != "" {
		return newError(KindUsage, "New messages cannot include acknowledgement state", "Send an unacknowledged message")
	}
	return nil
}

func validateMessageID(id string) error {
	if id == "" || len(id) > maxMessageIDBytes || !messageAddressPattern.MatchString(id) {
		return newError(KindUsage, "Invalid message ID", "Use a stable ID containing letters, digits, dots, underscores, colons, at signs, plus signs, or hyphens")
	}
	return nil
}

func validateMessageAddress(label, value string) error {
	if len(value) > maxMessageAddress || !messageAddressPattern.MatchString(value) {
		return newError(KindUsage, fmt.Sprintf("Invalid %s address", label), "Use a stable address containing letters, digits, dots, underscores, colons, at signs, plus signs, or hyphens")
	}
	return nil
}

func sameMessageInput(existing, requested Message) bool {
	return existing.ID == requested.ID && existing.To == requested.To && existing.From == requested.From && existing.Text == requested.Text && existing.ReplyTo == requested.ReplyTo && existing.Artifact == requested.Artifact
}

func decodeMessage(path string, data []byte) (Message, error) {
	var envelope messageEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.SchemaVersion != messageSchemaVersion || envelope.Kind != "message" || envelope.ObservedAt.IsZero() {
		return Message{}, malformedError("Malformed message record", "Inspect and repair the message store")
	}
	message := envelope.Message
	if err := validateMessage(Message{ID: message.ID, To: message.To, From: message.From, CreatedAt: message.CreatedAt, Text: message.Text, ReplyTo: message.ReplyTo, Artifact: message.Artifact}); err != nil || message.CreatedAt.IsZero() {
		return Message{}, malformedError("Message record has invalid fields", "Inspect and repair the message store")
	}
	if message.AckedAt != nil {
		if message.AckedAt.IsZero() || validateMessageAddress("acknowledger", message.AckedBy) != nil {
			return Message{}, malformedError("Message acknowledgement is malformed", "Inspect and repair the message store")
		}
	} else if message.AckedBy != "" {
		return Message{}, malformedError("Message has an acknowledger without an acknowledgement time", "Inspect and repair the message store")
	}
	return message, nil
}

func (s *Store) messagesDir() string { return filepath.Join(s.root, "messages") }

func (s *Store) messagePath(id string) string {
	digest := sha256.Sum256([]byte(id))
	return filepath.Join(s.messagesDir(), hex.EncodeToString(digest[:])+".json")
}
