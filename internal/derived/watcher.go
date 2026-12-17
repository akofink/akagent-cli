package derived

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
)

// watcherKeyPrefix marks task metadata that records a background watcher and
// the wait it covers. The watcher holds an exclusive flock on the recorded file
// for its whole life and replaces the value with `closed` when the wait ends.
const watcherKeyPrefix = "watch."

type watcherRecord struct {
	Host string `json:"host"`
	Lock string `json:"lock"`
	Wait string `json:"wait"`
}

// deadWatchers returns a detail for each recorded open wait whose watcher is
// gone, in key order. Anything short of positive evidence is left out: a closed
// or malformed record, another host, and a lock file that is missing, is not a
// regular file, or cannot be opened or probed.
func deadWatchers(metadata map[string]string) []string {
	var keys []string
	for key := range metadata {
		if strings.HasPrefix(key, watcherKeyPrefix) {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	sort.Strings(keys)
	host, err := os.Hostname()
	if err != nil || host == "" {
		return nil
	}
	var details []string
	for _, key := range keys {
		var record watcherRecord
		if json.Unmarshal([]byte(metadata[key]), &record) != nil || record.Host != host || !lockReleased(record.Lock) {
			continue
		}
		detail := key
		if record.Wait != "" {
			detail += " waiting for " + record.Wait
		}
		details = append(details, detail)
	}
	return details
}

// lockReleased reports that no process holds an exclusive flock on path. The
// shared probe lock is dropped on close, and nothing is created or written.
func lockReleased(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	// O_NONBLOCK keeps a FIFO at the recorded path from blocking the open.
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return false
	}
	for {
		err = unix.Flock(int(file.Fd()), unix.LOCK_SH|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			return err == nil
		}
	}
}
