package operator

// Unsent text is kept under the state root, so it survives leaving the view
// and quitting it.

import (
	"encoding/json"
	"sort"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

const (
	draftsDir  = "operator-drafts"
	draftsFile = "drafts.json"
	draftLife  = 30 * 24 * time.Hour
	maxDrafts  = 100
)

type draft struct {
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

func (s *Service) readDrafts() map[string]draft {
	out := map[string]draft{}
	if data, err := s.Store.ReadOperatorFile(draftsDir, draftsFile); err == nil {
		_ = json.Unmarshal(data, &out)
	}
	return out
}

// Drafts returns the unsent text kept under each key.
func (s *Service) Drafts() map[string]string {
	out := map[string]string{}
	if s.guard() != nil {
		return out
	}
	for k, d := range s.readDrafts() {
		if s.now().Sub(d.At) < draftLife {
			out[k] = d.Text
		}
	}
	return out
}

// SaveDrafts applies the changed drafts; an empty text removes one. Other
// keys stay as another view left them.
func (s *Service) SaveDrafts(changed map[string]string) error {
	if err := s.guard(); err != nil || len(changed) == 0 {
		return err
	}
	return s.Store.WithLock(draftsDir, func() error {
		all := s.readDrafts()
		for k, text := range changed {
			if text == "" || len(text) > store.MaxMessageTextBytes {
				delete(all, k)
			} else {
				all[k] = draft{text, s.now()}
			}
		}
		keys := make([]string, 0, len(all))
		for k, d := range all {
			if s.now().Sub(d.At) >= draftLife {
				delete(all, k)
			} else {
				keys = append(keys, k)
			}
		}
		sort.Slice(keys, func(i, j int) bool { return all[keys[i]].At.After(all[keys[j]].At) })
		for i := maxDrafts; i < len(keys); i++ {
			delete(all, keys[i])
		}
		data, err := json.Marshal(all)
		if err != nil {
			return err
		}
		return s.Store.WriteOperatorFile(draftsDir, draftsFile, data)
	})
}
