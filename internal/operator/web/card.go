package web

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"encoding/base64"

	"github.com/akofink/akagent-cli/internal/operator"
)

// Size caps for what the page reads and draws. They match what the
// operator-cards snapshot tool accepts.
const (
	maxCardFileBytes   = 128 << 10
	maxFigureBytes     = 512 << 10
	maxFigures         = 16
	maxCardTotalBytes  = 2 << 20
	snapshotDirName    = "card-snapshots"
	snapshotCardSuffix = ".md"
)

// neutralize replaces control, escape, and invisible formatting characters
// (bidirectional overrides among them) with '?', keeping line breaks and tabs.
func neutralize(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r):
			return '?'
		}
		return r
	}, s)
}

// drawnCard is the card body as the page shows it, and a digest of everything
// that went into it. An answer is sent only while the digest still matches.
type drawnCard struct {
	HTML string
	// Note says why there is no body, when an ask names a file that is not shown.
	Note   string
	Digest string
}

// siblingName matches a file name with no path in it.
var siblingName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

var figureTypes = map[string]string{
	".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
}

// drawCard reads and renders the card an ask's artifact names. Files are read
// only from that card's own folder, and only when the folder is a snapshot
// under snapshotRoot. Each file is read once, so the digest covers exactly the
// bytes that were rendered.
func drawCard(snapshotRoot string, it operator.Item) drawnCard {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%q\n", it.Artifact)
	done := func(c drawnCard) drawnCard {
		c.Digest = hex.EncodeToString(h.Sum(nil))
		return c
	}
	if it.Artifact == "" || it.Malformed {
		return done(drawnCard{})
	}
	dir, name, ok := snapshotLocation(snapshotRoot, it.Artifact)
	if !ok {
		return done(drawnCard{Note: "This ask points to something that is not a card snapshot, so it is not opened here: " + operator.Neutralize(it.Artifact, 400)})
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		h.Write([]byte("unreadable"))
		return done(drawnCard{Note: "The card file could not be read: " + operator.Neutralize(it.Artifact, 400)})
	}
	defer func() { _ = root.Close() }()
	source, err := readBounded(root, name, maxCardFileBytes)
	if err != nil {
		h.Write([]byte("unreadable"))
		return done(drawnCard{Note: "The card file could not be read (" + operator.Neutralize(err.Error(), 200) + "): " + operator.Neutralize(it.Artifact, 400)})
	}
	sum := sha256.Sum256(source)
	h.Write(sum[:])
	type figure struct {
		uri string
		ok  bool
	}
	figures := map[string]figure{}
	total := len(source)
	body := renderMarkdown(string(source), func(dest string) (string, bool) {
		if f, seen := figures[dest]; seen {
			return f.uri, f.ok
		}
		var f figure
		mime, known := figureTypes[strings.ToLower(filepath.Ext(dest))]
		if known && siblingName.MatchString(dest) && len(figures) < maxFigures {
			if data, ferr := readBounded(root, dest, maxFigureBytes); ferr == nil && total+len(data) <= maxCardTotalBytes && looksLike(mime, data) {
				total += len(data)
				fsum := sha256.Sum256(data)
				_, _ = fmt.Fprintf(h, "%q %x\n", dest, fsum)
				f = figure{uri: "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data), ok: true}
			}
		}
		if !f.ok {
			_, _ = fmt.Fprintf(h, "%q unavailable\n", dest)
		}
		figures[dest] = f
		return f.uri, f.ok
	})
	return done(drawnCard{HTML: body})
}

// snapshotLocation splits an artifact path into its snapshot folder and file
// name. It accepts only <snapshotRoot>/<folder>/<name>.md, written cleanly.
func snapshotLocation(snapshotRoot, artifact string) (dir, name string, ok bool) {
	if snapshotRoot == "" || !filepath.IsAbs(artifact) || filepath.Clean(artifact) != artifact {
		return "", "", false
	}
	dir, name = filepath.Dir(artifact), filepath.Base(artifact)
	if filepath.Dir(dir) != filepath.Clean(snapshotRoot) || !siblingName.MatchString(filepath.Base(dir)) {
		return "", "", false
	}
	if !siblingName.MatchString(name) || !strings.HasSuffix(strings.ToLower(name), snapshotCardSuffix) {
		return "", "", false
	}
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		return "", "", false
	}
	return dir, name, true
}

// readBounded reads a regular file directly inside root. A symlink, a special
// file, and a file over limit are refused.
func readBounded(root *os.Root, name string, limit int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("it is missing")
	}
	if err != nil {
		return nil, errors.New("it cannot be opened")
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("it is not a regular file")
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("it is over %d KiB", limit>>10)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, errors.New("it cannot be opened")
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, errors.New("it cannot be read")
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("it is over %d KiB", limit>>10)
	}
	return data, nil
}

// cardReader is how akagent's card check reads files for this page. It holds
// the check to the same place and caps as drawCard: regular files inside the
// card's own snapshot folder, reached without a symlink. Anything else is
// refused unread, which refuses the answer.
func cardReader(snapshotRoot, artifact string) operator.CardReader {
	dir, _, snapshot := snapshotLocation(snapshotRoot, artifact)
	return func(path string) ([]byte, error) {
		if !snapshot {
			return nil, operator.ErrCardFileRefused
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil || !filepath.IsLocal(rel) {
			return nil, operator.ErrCardFileRefused
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
		var info os.FileInfo
		for i, c := range rel + string(filepath.Separator) {
			if c != filepath.Separator {
				continue
			}
			if info, err = root.Lstat(rel[:i]); err != nil {
				return nil, err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return nil, operator.ErrCardFileRefused
			}
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("it is not a regular file")
		}
		limit := int64(maxFigureBytes)
		if path == artifact {
			limit = maxCardFileBytes
		}
		if info.Size() > limit {
			return nil, operator.ErrCardFileRefused
		}
		f, err := root.Open(rel)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		data, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err == nil && int64(len(data)) > limit {
			return nil, operator.ErrCardFileRefused
		}
		return data, err
	}
}

// looksLike checks that a raster figure's bytes are the type its name says.
// SVG has no signature; it is only ever loaded as an image.
func looksLike(mime string, data []byte) bool {
	if mime == "image/svg+xml" {
		return true
	}
	return http.DetectContentType(data) == mime
}
