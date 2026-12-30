package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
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
	maxPNGBytes        = 2 << 20 // a screenshot needs more than a drawing
	maxFigures         = 16
	maxCardTotalBytes  = 4 << 20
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
	// TooLarge is a card that was read and is not shown.
	TooLarge bool
}

const tooLargeNote = "This card is too large to show here. Read it in the terminal with akagent operator: "

// siblingName matches a file name with no path in it, and fileName finds such
// names in card text.
var (
	siblingName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	fileName    = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9._-]*`)
)

// maxFigureNames bounds how many names in one card are looked up as figures.
const maxFigureNames = 512

var figureTypes = map[string]string{
	".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
}

// figureLimit is the largest figure of this name the page reads.
func figureLimit(name string) int64 {
	if strings.EqualFold(filepath.Ext(name), ".png") {
		return maxPNGBytes
	}
	return maxFigureBytes
}

// loadedCard is what an ask's card is made of, read and not yet rendered.
type loadedCard struct {
	drawnCard
	ok      bool
	source  []byte
	figures map[string]figure
}

type figure struct {
	mime string
	data []byte
}

// loadCard reads the card an ask's artifact names, and the figures it can
// show. Files are read only from that card's own folder, and only when the
// folder is a snapshot under snapshotRoot. Each file is read once, so the
// digest covers exactly the bytes that will be rendered, and it is known
// without rendering them.
func loadCard(snapshotRoot string, it operator.Item) loadedCard {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%q\n", it.Artifact)
	done := func(c loadedCard) loadedCard {
		c.Digest = hex.EncodeToString(h.Sum(nil))
		return c
	}
	note := func(text string) loadedCard { return done(loadedCard{drawnCard: drawnCard{Note: text}}) }
	if it.Artifact == "" || it.Malformed {
		return done(loadedCard{})
	}
	dir, name, ok := snapshotLocation(snapshotRoot, it.Artifact)
	if !ok {
		return note("This ask points to something that is not a card snapshot, so it is not opened here: " + operator.Neutralize(it.Artifact, 400))
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		h.Write([]byte("unreadable"))
		return note("The card file could not be read: " + operator.Neutralize(it.Artifact, 400))
	}
	defer func() { _ = root.Close() }()
	source, err := readBounded(root, name, maxCardFileBytes)
	if err != nil {
		h.Write([]byte("unreadable"))
		return note("The card file could not be read (" + operator.Neutralize(err.Error(), 200) + "): " + operator.Neutralize(it.Artifact, 400))
	}
	sum := sha256.Sum256(source)
	h.Write(sum[:])
	// Every name in the text that could be a figure's, in the order written.
	figures, seen := map[string]figure{}, map[string]bool{}
	total := len(source)
	for _, match := range fileName.FindAll(source, -1) {
		dest := string(match)
		mime, known := figureTypes[strings.ToLower(filepath.Ext(dest))]
		if !known || seen[dest] || len(seen) >= maxFigureNames {
			continue
		}
		seen[dest] = true
		if len(figures) < maxFigures {
			if data, ferr := readBounded(root, dest, figureLimit(dest)); ferr == nil && total+len(data) <= maxCardTotalBytes && looksLike(mime, data) {
				total += len(data)
				fsum := sha256.Sum256(data)
				_, _ = fmt.Fprintf(h, "%q %x\n", dest, fsum)
				figures[dest] = figure{mime: mime, data: data}
				continue
			}
		}
		_, _ = fmt.Fprintf(h, "%q unavailable\n", dest)
	}
	return done(loadedCard{ok: true, source: source, figures: figures})
}

// render turns card text into HTML. Tests replace it to see when it runs.
var render = renderMarkdown

// drawCard loads and renders the card an ask's artifact names.
func drawCard(snapshotRoot string, it operator.Item) drawnCard {
	c := loadCard(snapshotRoot, it)
	if !c.ok {
		return c.drawnCard
	}
	uris := map[string]string{}
	body, fits := render(string(c.source), func(dest string) (string, bool) {
		f, ok := c.figures[dest]
		if !ok {
			return "", false
		}
		if uris[dest] == "" {
			uris[dest] = "data:" + f.mime + ";base64," + base64.StdEncoding.EncodeToString(f.data)
		}
		return uris[dest], true
	})
	drawn := drawnCard{HTML: body, Digest: c.Digest}
	if !fits {
		drawn.TooLarge = true
		drawn.Note = tooLargeNote + operator.Neutralize(it.Artifact, 400)
	}
	return drawn
}

// snapshotLocation splits an artifact path into its snapshot folder and file
// name. It accepts only <snapshotRoot>/<folder>/<name>.md, written cleanly.
func snapshotLocation(snapshotRoot, artifact string) (dir, name string, ok bool) {
	if snapshotRoot == "" || !filepath.IsAbs(artifact) || filepath.Clean(artifact) != artifact {
		return "", "", false
	}
	dir, name = filepath.Dir(artifact), filepath.Base(artifact)
	copies := filepath.Join(filepath.Dir(filepath.Clean(snapshotRoot)), operator.CardCopyDirName)
	if parent := filepath.Dir(dir); (parent != filepath.Clean(snapshotRoot) && parent != copies) || !siblingName.MatchString(filepath.Base(dir)) {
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

// maxCheckReads bounds how many files one card check may open: the card and a
// file for each image destination it names, however they are spelled.
const maxCheckReads = 128

// cardReader is how akagent's card check reads files for this page. It holds
// the check to the same place and caps as drawCard: regular files inside the
// card's own snapshot folder, reached without a symlink. Anything else is
// refused unread, which refuses the answer. A reader serves one check.
func cardReader(snapshotRoot, artifact string) operator.CardReader {
	dir, _, snapshot := snapshotLocation(snapshotRoot, artifact)
	reads := 0
	return func(path string) ([]byte, error) {
		if reads++; !snapshot || reads > maxCheckReads {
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
		limit := figureLimit(path)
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
// SVG has no signature; it is only ever loaded as an image, and only when it
// cannot multiply itself.
func looksLike(mime string, data []byte) bool {
	if mime == "image/svg+xml" {
		return svgIsBounded(data)
	}
	return http.DetectContentType(data) == mime
}

// maxSVGElements is how many elements one SVG figure may draw once its <use>
// references are followed.
const maxSVGElements = 200_000

// svgIsBounded reports whether an SVG draws a bounded number of elements. A
// <use> draws a copy of another element, so a few nested ones multiply into
// billions and hang the tab. Text that could hold a <use> and cannot be read
// as XML here is refused too: the browser might read it differently.
func svgIsBounded(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 || bytes.Contains(data, []byte("<!ENTITY")) {
		return false
	}
	if !bytes.Contains(data, []byte("use")) {
		return true
	}
	type element struct {
		children []int
		href     string
		size     int // 0 not counted yet, -1 being counted
	}
	all := []element{{}} // 0 is the document
	ids := map[string]int{}
	open := []int{0}
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			e, at := element{}, len(all)
			for _, a := range t.Attr {
				switch {
				case a.Name.Local == "id":
					if _, taken := ids[a.Value]; !taken {
						ids[a.Value] = at
					}
				case a.Name.Local == "href" && t.Name.Local == "use":
					if ref, local := strings.CutPrefix(strings.TrimSpace(a.Value), "#"); local {
						if e.href != "" && e.href != ref {
							return false
						}
						e.href = ref
					}
				}
			}
			all = append(all, e)
			parent := open[len(open)-1]
			all[parent].children = append(all[parent].children, at)
			open = append(open, at)
		case xml.EndElement:
			open = open[:len(open)-1]
		}
	}
	var size func(at, depth int) int
	size = func(at, depth int) int {
		e := &all[at]
		if e.size < 0 || depth > 512 {
			return maxSVGElements + 1 // a reference to itself, or absurdly deep
		}
		if e.size > 0 {
			return e.size
		}
		e.size = -1
		n := 1
		for _, child := range e.children {
			if n += size(child, depth+1); n > maxSVGElements {
				break
			}
		}
		if target, ok := ids[e.href]; ok && e.href != "" && n <= maxSVGElements {
			n += size(target, depth+1)
		}
		e.size = min(n, maxSVGElements+1)
		return e.size
	}
	return size(0, 0) <= maxSVGElements
}
