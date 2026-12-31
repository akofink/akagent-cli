package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

const collectSchemaVersion = 1

// CollectLink is what one inbox address records about one other machine, so a
// reply that cannot be delivered there directly can be collected. See
// ReadCollect.
type CollectLink struct {
	// Direct records that the other machine said it could deliver a reply here
	// itself, so checking for a held one can wait longer.
	Direct  bool      `json:"direct,omitempty"`
	Until   time.Time `json:"until"`
	Checked time.Time `json:"checked,omitzero"`
}

type collectRecord struct {
	SchemaVersion int                    `json:"schema_version"`
	Machines      map[string]CollectLink `json:"machines"`
}

func (s *Store) collectPath(kind, address string) string {
	digest := sha256.Sum256([]byte(kind + "\x00" + address))
	return filepath.Join(s.root, "collect", hex.EncodeToString(digest[:])+".json")
}

// HasCollect reports whether anything was ever recorded for collection, without
// creating or opening the store.
func HasCollect() bool {
	root, err := stateRoot()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(root, "collect"))
	return err == nil
}

// ReadCollect returns the machines recorded for address under kind, keyed by
// machine name. A missing record returns none.
func (s *Store) ReadCollect(kind, address string) (map[string]CollectLink, error) {
	path := s.collectPath(kind, address)
	data, err := s.readOwnedFile(path)
	if IsKind(err, KindNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var record collectRecord
	if json.Unmarshal(data, &record) != nil || record.SchemaVersion != collectSchemaVersion {
		return nil, malformedError("Malformed reply collection record", "Remove the file under the state root's collect directory")
	}
	return record.Machines, nil
}

// UpdateCollect changes the record for address under kind while holding the
// message lock.
func (s *Store) UpdateCollect(kind, address string, update func(map[string]CollectLink)) error {
	return s.WithLock(messageLockID, func() error {
		machines, err := s.ReadCollect(kind, address)
		if err != nil {
			return err
		}
		if machines == nil {
			machines = map[string]CollectLink{}
		}
		update(machines)
		data, err := json.Marshal(collectRecord{SchemaVersion: collectSchemaVersion, Machines: machines})
		if err != nil {
			return internalError("encode a reply collection record", "Retry the operation")
		}
		path := s.collectPath(kind, address)
		if err := s.ensureDir(filepath.Dir(path), "reply collection directory"); err != nil {
			return err
		}
		return s.atomicallyWrite(path, append(data, '\n'))
	})
}
