package operator

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

const (
	// IndexFile is the thread history index inside the akagent state root.
	IndexFile = "operator-threads.jsonl"
	// MaxIndexRecords caps message records kept in the index.
	MaxIndexRecords = 2000
	// MaxIndexBytes caps the index file size.
	MaxIndexBytes = 2 << 20
	// MaxIndexAge drops message records older than this.
	MaxIndexAge = 30 * 24 * time.Hour
	// maxIndexReadBytes refuses to parse a file larger than this (a runaway
	// or foreign file) instead of loading it.
	maxIndexReadBytes = 16 << 20
	indexLockID       = "operator-threads"
	indexVersion      = 1
)

// Record is one line of the index: a thread message, or a read marker.
type Record struct {
	V       int       `json:"v"`
	Kind    string    `json:"k"` // "msg" or "read"
	ID      string    `json:"id,omitempty"`
	Thread  string    `json:"thread"`
	Peer    string    `json:"peer,omitempty"` // the counterparty address
	Dir     string    `json:"dir,omitempty"`  // "in" or "out"
	At      time.Time `json:"at"`
	Text    string    `json:"text,omitempty"`
	Task    string    `json:"task,omitempty"`
	Name    string    `json:"name,omitempty"`
	ReplyTo string    `json:"reply_to,omitempty"`
	// Sys marks a record the operator side wrote about the conversation, such
	// as "withdrawn". It is incoming (Dir "in") so an older reader shows it as
	// a message; this reader never counts it as unread text.
	Sys string `json:"sys,omitempty"`
}

// State is the parsed index.
type State struct {
	// Messages are the deduplicated message records in file order.
	Messages []Record
	// Corrupt counts lines that were skipped.
	Corrupt int
	// Size is the file size in bytes.
	Size int64

	byID  map[string]int
	read  map[string]int // thread -> number of that thread's messages that are read
	count map[string]int // thread -> messages seen while parsing
}

// Has reports whether a message id is indexed.
func (st *State) Has(id string) bool { _, ok := st.byID[id]; return ok }

// ThreadOf returns the thread of an indexed message id.
func (st *State) ThreadOf(id string) (string, bool) {
	i, ok := st.byID[id]
	if !ok {
		return "", false
	}
	return st.Messages[i].Thread, true
}

func newState() *State {
	return &State{byID: map[string]int{}, read: map[string]int{}, count: map[string]int{}}
}

func (st *State) add(r Record) {
	switch r.Kind {
	case "read":
		st.read[r.Thread] = st.count[r.Thread]
	default:
		if _, dup := st.byID[r.ID]; dup {
			return
		}
		st.byID[r.ID] = len(st.Messages)
		st.Messages = append(st.Messages, r)
		st.count[r.Thread]++
	}
}

func validRecord(r Record) bool {
	if r.V != indexVersion || !ValidAddress(r.Thread) {
		return false
	}
	switch r.Kind {
	case "read":
		return true
	case "msg":
		return ValidAddress(r.ID) && (r.Dir == "in" || r.Dir == "out") && ValidAddress(r.Peer) && !r.At.IsZero() && (r.Sys == "" || (r.Dir == "in" && r.Sys == SysWithdrawn))
	}
	return false
}

// Index is the local append-only thread history file. It lives in the akagent
// state root with mode 0600. The message store lists only un-acknowledged
// messages, so this index is what keeps a conversation after its messages are
// acknowledged. It is bounded by record count, byte size, and age.
type Index struct {
	Store *store.Store
	Now   func() time.Time
}

// Path returns the index file path.
func (ix *Index) Path() string { return filepath.Join(ix.Store.Root(), IndexFile) }

func (ix *Index) now() time.Time {
	if ix.Now == nil {
		return time.Now().UTC()
	}
	return ix.Now().UTC()
}

func indexErr(msg string, err error) error {
	return &Error{Category: "index_unavailable", Message: msg + ": " + err.Error(), Retryable: true, Recovery: "Check the thread index file in the akagent state root (mode 0600, owned by you); incoming messages stay unacknowledged until it can be written"}
}

// Load parses the index. A missing file is an empty index. Corrupt or
// unrecognized lines are skipped and counted, never fatal; an unreadable file
// is an error.
func (ix *Index) Load() (*State, error) {
	return ix.load()
}

func (ix *Index) load() (*State, error) {
	st := newState()
	path := ix.Path()
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, indexErr("Cannot inspect the thread index", err)
	}
	if !info.Mode().IsRegular() {
		return nil, indexErr("The thread index is not a regular file", errors.New(info.Mode().String()))
	}
	if info.Size() > maxIndexReadBytes {
		return nil, indexErr("The thread index is unreasonably large", fmt.Errorf("%d bytes", info.Size()))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, indexErr("Cannot read the thread index", err)
	}
	st.Size = int64(len(data))
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var r Record
		if json.Unmarshal(line, &r) != nil || !validRecord(r) {
			st.Corrupt++
			continue
		}
		st.add(r)
	}
	return st, nil
}

// Unread returns the number of incoming messages in the thread that were
// indexed after its last read marker.
func (st *State) unread(thread string) int {
	n, seen := 0, 0
	for _, r := range st.Messages {
		if r.Thread != thread {
			continue
		}
		if seen >= st.read[thread] && r.Dir == "in" && r.Sys == "" {
			n++
		}
		seen++
	}
	return n
}

// withdrawn returns the number of withdrawal notes in the thread indexed after
// its last read marker.
func (st *State) withdrawn(thread string) int {
	n, seen := 0, 0
	for _, r := range st.Messages {
		if r.Thread != thread {
			continue
		}
		if seen >= st.read[thread] && r.Sys == SysWithdrawn {
			n++
		}
		seen++
	}
	return n
}

// Append adds records under the index lock and trims to the bounds. Message
// records whose id is already indexed are skipped, so a retry after a crash
// is harmless. It returns the number of message records actually added.
func (ix *Index) Append(recs ...Record) (int, error) {
	added := 0
	err := ix.Store.WithLock(indexLockID, func() error {
		st, err := ix.load()
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		for _, r := range recs {
			r.V = indexVersion
			if r.At.IsZero() {
				r.At = ix.now()
			}
			r.At = r.At.UTC()
			if r.Kind == "msg" && st.Has(r.ID) {
				continue
			}
			if !validRecord(r) {
				return indexErr("Refusing to write an invalid thread record", errors.New(r.Kind+" "+r.ID))
			}
			line, merr := json.Marshal(r)
			if merr != nil {
				return indexErr("Cannot encode a thread record", merr)
			}
			buf.Write(line)
			buf.WriteByte('\n')
			st.add(r)
			if r.Kind == "msg" {
				added++
			}
		}
		if buf.Len() == 0 {
			return nil
		}
		if st.needsTrim(ix.now(), int64(buf.Len())) {
			return ix.rewrite(st)
		}
		f, err := os.OpenFile(ix.Path(), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return indexErr("Cannot open the thread index for writing", err)
		}
		if _, err := f.Write(buf.Bytes()); err != nil {
			_ = f.Close()
			return indexErr("Cannot write the thread index", err)
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return indexErr("Cannot sync the thread index", err)
		}
		return f.Close()
	})
	return added, err
}

func (st *State) needsTrim(now time.Time, extra int64) bool {
	if len(st.Messages) > MaxIndexRecords || st.Size+extra > MaxIndexBytes {
		return true
	}
	return len(st.Messages) > 0 && now.Sub(st.Messages[0].At) > MaxIndexAge
}

// trimmed returns the messages kept under the bounds: nothing older than
// MaxIndexAge, then the newest records within MaxIndexRecords and MaxIndexBytes.
func (st *State) trimmed(now time.Time) []Record {
	var kept []Record
	for _, r := range st.Messages {
		if now.Sub(r.At) <= MaxIndexAge {
			kept = append(kept, r)
		}
	}
	if len(kept) > MaxIndexRecords {
		kept = kept[len(kept)-MaxIndexRecords:]
	}
	// Leave headroom so a full index is not rewritten on every append.
	budget := int64(MaxIndexBytes) * 9 / 10
	var total int64
	start := len(kept)
	for i := len(kept) - 1; i >= 0; i-- {
		line, _ := json.Marshal(kept[i])
		total += int64(len(line)) + 1
		if total > budget {
			break
		}
		start = i
	}
	return kept[start:]
}

// rewrite replaces the index with the trimmed state, keeping read markers
// valid, via a temp file and an atomic rename. The caller holds the lock.
func (ix *Index) rewrite(st *State) error {
	kept := st.trimmed(ix.now())
	// Per thread, how many kept messages are covered by its read marker.
	readKept := map[string]int{}
	seen := map[string]int{} // message position per thread over the full list
	keptSet := map[string]bool{}
	for _, r := range kept {
		keptSet[r.ID] = true
	}
	for _, r := range st.Messages {
		pos := seen[r.Thread]
		seen[r.Thread]++
		if keptSet[r.ID] && pos < st.read[r.Thread] {
			readKept[r.Thread]++
		}
	}
	var buf bytes.Buffer
	emitted := map[string]int{}
	for _, r := range kept {
		line, err := json.Marshal(r)
		if err != nil {
			return indexErr("Cannot encode a thread record", err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
		emitted[r.Thread]++
		if readKept[r.Thread] > 0 && emitted[r.Thread] == readKept[r.Thread] {
			mark, _ := json.Marshal(Record{V: indexVersion, Kind: "read", Thread: r.Thread, At: ix.now()})
			buf.Write(mark)
			buf.WriteByte('\n')
		}
	}
	tmp, err := os.CreateTemp(ix.Store.Root(), IndexFile+".tmp-")
	if err != nil {
		return indexErr("Cannot create the new thread index", err)
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if err := os.Chmod(name, 0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return indexErr("Cannot protect the new thread index", err)
	}
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		cleanup()
		return indexErr("Cannot write the new thread index", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return indexErr("Cannot sync the new thread index", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return indexErr("Cannot close the new thread index", err)
	}
	if err := os.Rename(name, ix.Path()); err != nil {
		cleanup()
		return indexErr("Cannot replace the thread index", err)
	}
	return nil
}

// threadsOf groups messages by thread id preserving file order.
func (st *State) threadIDs() []string {
	last := map[string]time.Time{}
	for _, r := range st.Messages {
		last[r.Thread] = r.At
	}
	ids := make([]string, 0, len(last))
	for id := range last {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if !last[ids[i]].Equal(last[ids[j]]) {
			return last[ids[i]].After(last[ids[j]])
		}
		return ids[i] < ids[j]
	})
	return ids
}
