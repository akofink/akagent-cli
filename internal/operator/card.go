package operator

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/akofink/akagent-cli/internal/store"
)

// maxCardBytes bounds how much of one card or figure file is read for a digest.
const maxCardBytes = 16 << 20

const (
	categoryCardChanged    = "card_changed"
	categoryCardUnreadable = "card_unreadable"
	categoryCardUnchecked  = "card_unchecked"
)

// CardReader reads one file for the card check: the card itself, or a file one
// of its inline images shows. An error that wraps ErrCardFileRefused says the
// reader will not read that path, and the check then refuses the answer. Any
// other error means the file is missing or cannot be read.
type CardReader func(path string) ([]byte, error)

// ErrCardFileRefused is returned by a CardReader for a path outside what its
// view may read.
var ErrCardFileRefused = errors.New("this view does not read that file")

// figurePattern matches an inline Markdown image and captures its destination.
var figurePattern = regexp.MustCompile(`!\[[^\]\n]*\]\(\s*(<[^>\n]+>|[^)\s]+)`)

// cardDigest hashes the card file named by an ask's artifact, plus the local
// files its inline Markdown images show. It returns "" and no error when the
// artifact is not an absolute path: URLs and relative references cannot be
// re-read reliably from the operator's process. A figure that cannot be read
// is part of the digest, so its appearance or disappearance is a change.
func cardDigest(artifact string, read CardReader) (string, error) {
	if !filepath.IsAbs(artifact) {
		return "", nil
	}
	card, err := read(artifact)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	cardSum := sha256.Sum256(card)
	h.Write(cardSum[:])
	switch strings.ToLower(filepath.Ext(artifact)) {
	case ".md", ".markdown":
		seen := map[string]bool{}
		for _, match := range figurePattern.FindAllSubmatch(card, -1) {
			dest := strings.TrimSuffix(strings.TrimPrefix(string(match[1]), "<"), ">")
			if seen[dest] || strings.Contains(dest, "://") || strings.HasPrefix(dest, "data:") {
				continue
			}
			seen[dest] = true
			path := dest
			if !filepath.IsAbs(path) {
				path = filepath.Join(filepath.Dir(artifact), path)
			}
			state := "unreadable"
			data, ferr := read(path)
			switch {
			case errors.Is(ferr, ErrCardFileRefused):
				return "", ferr
			case ferr == nil:
				sum := sha256.Sum256(data)
				state = hex.EncodeToString(sum[:])
			}
			h.Write([]byte("\x00" + dest + "\x00" + state))
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func readCardFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if info.Size() > maxCardBytes {
		return nil, errors.New("file is larger than 16 MiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxCardBytes+1))
	if err == nil && len(data) > maxCardBytes {
		err = errors.New("file is larger than 16 MiB")
	}
	return data, err
}

// recordableCardDigest is the digest stored with a new or revised ask. A card
// that cannot be read at that moment is stored unguarded, as before.
func recordableCardDigest(artifact string) string {
	digest, err := cardDigest(artifact, readCardFile)
	if err != nil {
		return ""
	}
	return digest
}

// checkCard refuses an answer when the card recorded with the ask is no longer
// what is on disk. Asks without a recorded digest (no local card, or stored by
// an older version) pass. Dismiss does not call it, so an ask whose card is
// gone can always be closed. A nil read is the terminal's: it reads every file
// the digest was taken from. A view that reads less passes its own reader and
// gets a refusal where it cannot compare.
func checkCard(m store.Message, read CardReader) error {
	if m.CardDigest == "" {
		return nil
	}
	if read == nil {
		read = readCardFile
	}
	fix := "The sender fixes this by revising the ask (akagent operator ask --revise " + m.ID + " with its full flags and a readable --artifact); read the new revision, then answer. To close it without answering, run akagent operator dismiss " + m.ID
	path := m.Artifact
	if m.CardCopy != "" {
		path = m.CardCopy
	}
	digest, err := cardDigest(path, read)
	if errors.Is(err, ErrCardFileRefused) {
		return &Error{Category: categoryCardUnchecked, Message: "Not answered: the card file for this ask, or a figure it shows, is a file this view does not read, so it cannot check that the card is unchanged. The ask is still open", Recovery: "Answer it with akagent operator in the terminal. To close it without answering, run akagent operator dismiss " + m.ID}
	}
	if err != nil {
		return &Error{Category: categoryCardUnreadable, Message: "Not answered: the card file for this ask is missing or cannot be read (" + Neutralize(err.Error(), 300) + "). The ask is still open", Recovery: fix}
	}
	changed := &Error{Category: categoryCardChanged, Message: "Not answered: the card or a figure it shows changed after the ask was sent or last revised, without a revision. The ask is still open", Recovery: fix}
	if digest != m.CardDigest {
		return changed
	}
	if m.CardCopy == "" {
		return nil
	}
	edited, err := checkSource(m.Artifact, m.CardDigest)
	if err != nil {
		return &Error{Category: categoryCardUnreadable, Message: "Not answered: the sender's card file for this ask is still there and cannot be read (" + Neutralize(err.Error(), 300) + "). The ask is still open", Recovery: fix}
	}
	if edited {
		return changed
	}
	return nil
}

func isNotDir(err error) bool { return errors.Is(err, syscall.ENOTDIR) }

// IsCardChanged, IsCardUnreadable and IsCardUnchecked classify an answer refused
// by the card check.
func IsCardChanged(err error) bool    { return hasCategory(err, categoryCardChanged) }
func IsCardUnreadable(err error) bool { return hasCategory(err, categoryCardUnreadable) }
func IsCardUnchecked(err error) bool  { return hasCategory(err, categoryCardUnchecked) }

func hasCategory(err error, category string) bool {
	var e *Error
	return errors.As(err, &e) && e.Category == category
}
