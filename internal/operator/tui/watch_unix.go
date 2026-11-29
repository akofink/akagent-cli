//go:build linux || darwin

package tui

import (
	"errors"
	"os"
	"strings"
	"syscall"
)

// fileSig identifies one installed binary: `akagent update` replaces the file
// with a rename, so its inode, size, or modification time changes.
type fileSig struct {
	mtime int64
	ino   uint64
	size  int64
}

func sigOf(path string) (fileSig, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileSig{}, err
	}
	sig := fileSig{mtime: info.ModTime().UnixNano(), size: info.Size()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		sig.ino = uint64(st.Ino)
	}
	return sig, nil
}

// BinaryWatch notices when the installed akagent binary changes on disk while
// the view runs.
type BinaryWatch struct {
	Path  string
	start fileSig
	ok    bool
}

// NewBinaryWatch records the running binary's identity. It returns nil when
// the path cannot be determined, which disables update detection.
func NewBinaryWatch() *BinaryWatch {
	path, err := os.Executable()
	if err != nil || path == "" {
		return nil
	}
	return WatchPath(strings.TrimSuffix(path, " (deleted)"))
}

// WatchPath watches one binary path.
func WatchPath(path string) *BinaryWatch {
	w := &BinaryWatch{Path: path}
	if sig, err := sigOf(path); err == nil {
		w.start, w.ok = sig, true
	}
	return w
}

// Changed reports whether the file at Path differs from the one seen at start.
// A missing file is not a change: there is nothing to restart into.
func (w *BinaryWatch) Changed() bool {
	if w == nil || !w.ok {
		return false
	}
	sig, err := sigOf(w.Path)
	return err == nil && sig != w.start
}

// Runnable checks that Path can be executed now.
func (w *BinaryWatch) Runnable() error {
	if w == nil || w.Path == "" {
		return errors.New("binary path unknown")
	}
	info, err := os.Stat(w.Path)
	if err != nil {
		return errors.New("binary missing")
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return errors.New("binary not executable")
	}
	return nil
}

// Exec replaces the process with the binary at Path and the same arguments. It
// returns only on failure.
func (w *BinaryWatch) Exec(args, env []string) error {
	return syscall.Exec(w.Path, args, env)
}
