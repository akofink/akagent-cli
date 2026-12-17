package operator

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// CardCopyDirName is the folder under the state root that holds the private
// copies kept with asks, one folder per card as it was asked.
const CardCopyDirName = "card-copies"

// snapshotDirName is the folder under the state root where the operator-cards
// tool stages cards. A card there already outlives its worktree.
const snapshotDirName = "card-snapshots"

// Limits on what one ask keeps.
const (
	maxCopyCardBytes   = 1 << 20
	maxCopyFigureBytes = 4 << 20
	maxCopyTotalBytes  = 16 << 20
	maxCopyFigures     = 32
)

var copyName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,79}$`)

func isCardPath(artifact string) bool {
	if !filepath.IsAbs(artifact) {
		return false
	}
	ext := strings.ToLower(filepath.Ext(artifact))
	return ext == ".md" || ext == ".markdown"
}

// recordCard returns what a new or revised ask stores about its artifact: the
// path of the private copy, when one is kept, and the digest the answer is
// checked against. A Markdown card named by an absolute path is copied with the
// figures it shows, unless it is already a staged snapshot. Other artifacts are
// stored as references, as before.
func (s *Service) recordCard(artifact string) (cardCopy, digest string, err error) {
	root := s.Store.Root()
	if !isCardPath(artifact) || filepath.Dir(filepath.Dir(filepath.Clean(artifact))) == filepath.Join(root, snapshotDirName) {
		return "", recordableCardDigest(artifact), nil
	}
	files, order, err := collectCard(artifact)
	if err != nil {
		return "", "", err
	}
	// The digest is taken from the bytes that are copied, so the two agree even
	// if the source is being written now.
	digest, err = cardDigest(artifact, func(path string) ([]byte, error) { return files[path], nil })
	if err != nil {
		return "", "", err
	}
	cardCopy, err = keepCard(root, artifact, digest, files, order)
	if err != nil {
		return "", "", &Error{Category: "card_not_kept", Message: "Not sent: the private copy of the card could not be written (" + Neutralize(err.Error(), 300) + ")", Recovery: "Check free space and permissions under the akagent state root, then retry"}
	}
	return cardCopy, digest, nil
}

// collectCard reads the card and every local file its inline images show,
// keyed by path, with the paths in the order read (the card first).
func collectCard(artifact string) (map[string][]byte, []string, error) {
	card, err := readLimited(artifact, maxCopyCardBytes)
	if err != nil {
		return nil, nil, cardFileErr("the card file "+artifact, err)
	}
	files, order := map[string][]byte{artifact: card}, []string{artifact}
	total := len(card)
	for _, match := range figurePattern.FindAllSubmatch(card, -1) {
		dest := strings.TrimSuffix(strings.TrimPrefix(string(match[1]), "<"), ">")
		if strings.Contains(dest, "://") || strings.HasPrefix(dest, "data:") {
			continue
		}
		if !filepath.IsLocal(dest) {
			return nil, nil, usageErr("Not sent: the card shows a figure from outside its own folder: "+Neutralize(dest, 300), "Put the figure beside the card, link it by file name, and ask again")
		}
		path := filepath.Join(filepath.Dir(artifact), dest)
		if _, seen := files[path]; seen {
			continue
		}
		if len(order) > maxCopyFigures {
			return nil, nil, usageErr(fmt.Sprintf("Not sent: the card shows more than %d figures", maxCopyFigures), "Show fewer figures and ask again")
		}
		data, err := readLimited(path, maxCopyFigureBytes)
		if err != nil {
			return nil, nil, cardFileErr("the figure "+dest+" that the card shows", err)
		}
		if total += len(data); total > maxCopyTotalBytes {
			return nil, nil, usageErr(fmt.Sprintf("Not sent: the card and its figures are over %d MiB together", maxCopyTotalBytes>>20), "Make the figures smaller and ask again")
		}
		files[path] = data
		order = append(order, path)
	}
	return files, order, nil
}

type tooLargeError struct{ limit int64 }

func (e tooLargeError) Error() string {
	return fmt.Sprintf("is larger than the %d MiB limit", e.limit>>20)
}

func readLimited(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("is missing")
	}
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("is not a regular file")
	}
	if info.Size() > limit {
		return nil, tooLargeError{limit}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	if int64(len(data)) > limit {
		return nil, tooLargeError{limit}
	}
	return data, nil
}

func cardFileErr(what string, err error) error {
	recovery := "Write the file or fix the path, then ask again"
	var large tooLargeError
	if errors.As(err, &large) {
		recovery = "Make the file smaller, then ask again"
	}
	return usageErr("Not sent: "+Neutralize(what, 400)+" "+err.Error(), recovery)
}

// keepCard writes the collected files to a folder named for their digest and
// returns the path of the card in it. The folder appears complete or not at
// all, and an existing one is reused only while it still matches.
func keepCard(root, artifact, digest string, files map[string][]byte, order []string) (string, error) {
	name := filepath.Base(artifact)
	if !copyName.MatchString(name) {
		name = "card.md"
	}
	parent := filepath.Join(root, CardCopyDirName)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	id := sha256.Sum256([]byte(digest + "\x00" + name))
	dir := filepath.Join(parent, hex.EncodeToString(id[:12]))
	kept := filepath.Join(dir, name)
	if have, err := cardDigest(kept, readCardFile); err == nil && have == digest {
		return kept, nil
	}
	tmp, err := os.MkdirTemp(parent, ".new-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	for _, path := range order {
		rel := name
		if path != artifact {
			if rel, err = filepath.Rel(filepath.Dir(artifact), path); err != nil {
				return "", err
			}
			if rel == name {
				return "", errors.New("a figure has the same name as the kept card file")
			}
		}
		dest := filepath.Join(tmp, rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(dest, files[path], 0o600); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tmp, dir); err != nil {
		// Another ask with the same card may have kept it first.
		if have, herr := cardDigest(kept, readCardFile); herr == nil && have == digest {
			return kept, nil
		}
		return "", err
	}
	return kept, nil
}

// checkSource refuses an answer when the file a kept card was copied from is
// still there and no longer matches: the sender edited it without revising the
// ask. A source that is gone, as after its worktree was pruned, is not a change.
func checkSource(source, digest string) (changed bool, err error) {
	if _, serr := os.Stat(source); errors.Is(serr, os.ErrNotExist) || isNotDir(serr) {
		return false, nil
	}
	now, err := cardDigest(source, readCardFile)
	if err != nil {
		return false, err
	}
	return now != digest, nil
}
