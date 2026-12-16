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

	"github.com/akofink/akagent-cli/internal/store"
)

// maxCardBytes bounds how much of one card or figure file is read for a digest.
const maxCardBytes = 16 << 20

const (
	categoryCardChanged    = "card_changed"
	categoryCardUnreadable = "card_unreadable"
)

// figurePattern matches an inline Markdown image and captures its destination.
var figurePattern = regexp.MustCompile(`!\[[^\]\n]*\]\(\s*(<[^>\n]+>|[^)\s]+)`)

// cardDigest hashes the card file named by an ask's artifact, plus the local
// files its inline Markdown images show. It returns "" and no error when the
// artifact is not an absolute path: URLs and relative references cannot be
// re-read reliably from the operator's process. A figure that cannot be read
// is part of the digest, so its appearance or disappearance is a change.
func cardDigest(artifact string) (string, error) {
	if !filepath.IsAbs(artifact) {
		return "", nil
	}
	card, err := readCardFile(artifact)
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
			if data, ferr := readCardFile(path); ferr == nil {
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
	digest, err := cardDigest(artifact)
	if err != nil {
		return ""
	}
	return digest
}

// checkCard refuses an answer when the card recorded with the ask is no longer
// what is on disk. Asks without a recorded digest (no local card, or stored by
// an older version) pass. Dismiss does not call it, so an ask whose card is
// gone can always be closed.
func checkCard(m store.Message) error {
	if m.CardDigest == "" {
		return nil
	}
	fix := "The sender fixes this by revising the ask (akagent operator ask --revise " + m.ID + " with its full flags and a readable --artifact); read the new revision, then answer. To close it without answering, run akagent operator dismiss " + m.ID
	digest, err := cardDigest(m.Artifact)
	if err != nil {
		return &Error{Category: categoryCardUnreadable, Message: "Not answered: the card file for this ask is missing or cannot be read (" + Neutralize(err.Error(), 300) + "). The ask is still open", Recovery: fix}
	}
	if digest != m.CardDigest {
		return &Error{Category: categoryCardChanged, Message: "Not answered: the card or a figure it shows changed after the ask was sent or last revised, without a revision. The ask is still open", Recovery: fix}
	}
	return nil
}

// IsCardChanged and IsCardUnreadable classify an answer refused by the card check.
func IsCardChanged(err error) bool    { return hasCategory(err, categoryCardChanged) }
func IsCardUnreadable(err error) bool { return hasCategory(err, categoryCardUnreadable) }

func hasCategory(err error, category string) bool {
	var e *Error
	return errors.As(err, &e) && e.Category == category
}
