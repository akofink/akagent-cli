package store

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// MaxMessageTextBytes is the limit of one message's text.
const MaxMessageTextBytes = maxMessageTextBytes

// Operator files are small records the operator views keep under the state
// root, one level of directory deep.

// WriteOperatorFile atomically writes dir/name under the state root.
func (s *Store) WriteOperatorFile(dir, name string, data []byte) error {
	path := filepath.Join(s.root, dir)
	if err := s.ensureDir(path, dir+" directory"); err != nil {
		return err
	}
	return s.atomicallyWrite(filepath.Join(path, name), data)
}

// ReadOperatorFile reads dir/name; a missing file is KindNotFound.
func (s *Store) ReadOperatorFile(dir, name string) ([]byte, error) {
	return s.readOwnedFile(filepath.Join(s.root, dir, name))
}

// OperatorFiles lists the JSON file names in dir, none when it does not exist.
func (s *Store) OperatorFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.root, dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, internalError("list the "+dir+" directory", "Inspect the akagent state root")
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}
