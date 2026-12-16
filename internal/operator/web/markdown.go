package web

import (
	"html"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Card text is written by agents. renderMarkdown is the only place it becomes
// HTML: every character of the source is HTML-escaped on its way out, and the
// only tags produced are the ones this file writes. Raw HTML stays visible as
// text, except <details>, <summary> and <br>, which are recognized and
// re-emitted without their original attributes.

// maxDepth bounds block and inline nesting. Deeper text is shown as is.
const maxDepth = 12

// maxSpan bounds how far a link or emphasis looks for its closing delimiter,
// which keeps unclosed delimiters from making rendering quadratic.
const maxSpan = 4096

// What one card may cost to draw. A card over any of these is not drawn at
// all, and the page says so: a partly drawn card could end before the sentence
// that matters.
const (
	maxHTMLBytes     = 1 << 20 // markup and text, without figures
	maxTags          = 40000   // opening and closing
	maxFigureBytes64 = 4 << 20 // figures as written into the page
	maxRenderTime    = 2 * time.Second
)

type tooLarge struct{}

type renderer struct {
	out strings.Builder
	// figure returns the data: URL of an image destination, or false.
	figure   func(dest string) (string, bool)
	figures  int // bytes of out that are data: URLs
	deadline time.Time
	steps    int
}

// step is called from every loop whose length the card decides. It ends the
// rendering once the card has cost too much.
func (r *renderer) step() {
	if r.out.Len()-r.figures > maxHTMLBytes || r.figures > maxFigureBytes64 {
		panic(tooLarge{})
	}
	if r.steps++; r.steps%128 == 0 && time.Now().After(r.deadline) {
		panic(tooLarge{})
	}
}

// renderMarkdown returns the card as HTML, or false when it is too large to
// show.
func renderMarkdown(src string, figure func(dest string) (string, bool)) (out string, ok bool) {
	defer func() {
		if p := recover(); p != nil {
			if _, over := p.(tooLarge); !over {
				panic(p)
			}
			out, ok = "", false
		}
	}()
	r := &renderer{figure: figure, deadline: time.Now().Add(maxRenderTime)}
	src = strings.ReplaceAll(strings.ReplaceAll(src, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(neutralize(src), "\n")
	r.blocks(stripFrontMatter(lines), 0)
	r.step()
	out = r.out.String()
	if strings.Count(out, "<") > maxTags {
		return "", false
	}
	return out, true
}

// The front matter operator-cards writes: these keys, and the list of options.
var (
	frontMatterKey  = regexp.MustCompile(`^(title:( .*)?|(id|blocking|revision|recommended):( +[^ ]*)? *|(options|recommended):( +\[\])? *)$`)
	frontMatterItem = regexp.MustCompile(`^ *- +["']?[A-Za-z0-9][A-Za-z0-9._+-]*(=.*)?$`)
)

// stripFrontMatter drops a leading block of card front matter. Anything else
// between two rules is kept: hiding it would hide the card.
func stripFrontMatter(lines []string) []string {
	if len(lines) == 0 || strings.TrimRight(lines[0], " \t") != "---" {
		return lines
	}
	list := false
	for i := 1; i < len(lines); i++ {
		switch line := strings.TrimRight(lines[i], " \t"); {
		case line == "---" || line == "...":
			return lines[i+1:]
		case frontMatterKey.MatchString(line):
			list = strings.HasSuffix(line, ":") && (line == "options:" || line == "recommended:")
		case list && frontMatterItem.MatchString(line):
		default:
			return lines
		}
	}
	return lines
}

// tagAttrs is what may follow the name in a recognized tag: "open", or
// name="value" without spaces. A tag with other words in it is text.
const tagAttrs = `((?:\s+(?:open|[a-z][a-z-]*=(?:"[^"<>\s]*"|'[^'<>\s]*'|[^"'<>=\s]+)))*)\s*>`

var (
	fenceOpen   = regexp.MustCompile("^ {0,3}(?:(`{3,})([^`]*)$|(~{3,})(.*)$)")
	headingLine = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*))?$`)
	listItem    = regexp.MustCompile(`^( *)([-*+]|[0-9]{1,9}[.)])( +|$)`)
	quoteLine   = regexp.MustCompile(`^ {0,3}> ?`)
	tableRule   = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$`)
	detailsOpen = regexp.MustCompile(`(?i)^\s*<details` + tagAttrs)
	detailsTag  = regexp.MustCompile(`(?i)<details` + tagAttrs + `|</details\s*>`)
	summaryPart = regexp.MustCompile(`(?is)^\s*<summary` + tagAttrs + `(.*?)</summary\s*>`)
	openAttr    = regexp.MustCompile(`(?i)\sopen(\s|=|$)`)
)

// fenceMark returns the run of backticks or tildes that opens a code block on
// this line, and whatever else the line says.
func fenceMark(line string) (mark, info string) {
	m := fenceOpen.FindStringSubmatch(line)
	if m == nil {
		return "", ""
	}
	return m[1] + m[3], strings.TrimSpace(m[2] + m[4])
}

// languages are the words after a fence opening that only say how to color the
// code. Anything else there is card text.
var languages = func() map[string]bool {
	set := map[string]bool{}
	for _, l := range strings.Fields("bash c console cpp css csv diff dockerfile go golang html ini java javascript js json jsonc jsx makefile markdown md mermaid patch php plain plaintext powershell py python rb ruby rust rs sh shell sql swift text toml ts tsx txt typescript xml yaml yml zsh") {
		set[l] = true
	}
	return set
}()

func isRule(line string) bool {
	s := strings.ReplaceAll(strings.ReplaceAll(line, " ", ""), "\t", "")
	if len(s) < 3 || !strings.ContainsRune("-*_", rune(s[0])) {
		return false
	}
	return strings.Count(s, s[:1]) == len(s)
}

func isBlank(line string) bool { return strings.TrimSpace(line) == "" }

func isTableStart(lines []string, i int) bool {
	return i+1 < len(lines) && strings.Contains(lines[i], "|") && strings.Contains(lines[i+1], "|") && tableRule.MatchString(lines[i+1])
}

// startsBlock reports whether a line ends the paragraph before it.
func startsBlock(lines []string, i int) bool {
	l := lines[i]
	return fenceOpen.MatchString(l) || headingLine.MatchString(l) || listItem.MatchString(l) ||
		quoteLine.MatchString(l) || detailsOpen.MatchString(l) || isRule(l) || isTableStart(lines, i)
}

func (r *renderer) blocks(lines []string, depth int) {
	if depth > maxDepth {
		r.out.WriteString("<pre>" + html.EscapeString(strings.Join(lines, "\n")) + "</pre>")
		return
	}
	for i := 0; i < len(lines); {
		r.step()
		line := lines[i]
		switch {
		case isBlank(line):
			i++
		case fenceOpen.MatchString(line):
			i = r.fence(lines, i)
		case detailsOpen.MatchString(line):
			i = r.details(lines, i, depth)
		case headingLine.MatchString(line):
			m := headingLine.FindStringSubmatch(line)
			// The ask's title is the page's h1.
			level := strconv.Itoa(min(len(m[1])+1, 6))
			r.out.WriteString("<h" + level + ">")
			r.inline(strings.TrimSpace(m[2]), 0)
			r.out.WriteString("</h" + level + ">")
			i++
		case isRule(line):
			r.out.WriteString("<hr>")
			i++
		case isTableStart(lines, i):
			i = r.table(lines, i)
		case quoteLine.MatchString(line):
			var inner []string
			for ; i < len(lines) && quoteLine.MatchString(lines[i]); i++ {
				inner = append(inner, quoteLine.ReplaceAllString(lines[i], ""))
			}
			r.out.WriteString("<blockquote>")
			r.blocks(inner, depth+1)
			r.out.WriteString("</blockquote>")
		case listItem.MatchString(line):
			i = r.list(lines, i, depth)
		default:
			start := i
			for i++; i < len(lines) && !isBlank(lines[i]) && !startsBlock(lines, i); i++ {
			}
			r.paragraph(lines[start:i], true)
		}
	}
}

func (r *renderer) paragraph(lines []string, wrap bool) {
	trimmed := make([]string, len(lines))
	for i, l := range lines {
		trimmed[i] = strings.TrimSpace(l)
	}
	text := strings.Join(trimmed, "\n")
	// A paragraph that is only an image is a figure.
	if alt, dest, n, ok := imageAt(text); ok && n == len(text) {
		r.image(alt, dest)
		return
	}
	if wrap {
		r.out.WriteString("<p>")
	}
	r.inline(text, 0)
	if wrap {
		r.out.WriteString("</p>")
	}
}

func (r *renderer) fence(lines []string, i int) int {
	mark, info := fenceMark(lines[i])
	var body []string
	if info != "" && !languages[strings.ToLower(info)] {
		body = append(body, info)
	}
	for i++; i < len(lines); i++ {
		s := strings.TrimSpace(lines[i])
		if len(s) >= len(mark) && strings.Count(s, mark[:1]) == len(s) {
			i++
			break
		}
		body = append(body, lines[i])
	}
	r.out.WriteString("<pre><code>" + html.EscapeString(strings.Join(body, "\n")) + "</code></pre>")
	return i
}

func (r *renderer) details(lines []string, i, depth int) int {
	open := detailsOpen.FindStringSubmatch(lines[i])
	var inner []string
	rest := detailsOpen.ReplaceAllString(lines[i], "")
	level, after, closed := 1, "", false
	for {
		r.step()
		end := -1
		for _, loc := range detailsTag.FindAllStringIndex(rest, -1) {
			if rest[loc[0]+1] == '/' {
				if level--; level == 0 {
					end, after = loc[0], rest[loc[1]:]
					break
				}
			} else {
				level++
			}
		}
		if end >= 0 {
			closed = true
			inner = append(inner, rest[:end])
			i++
			break
		}
		inner = append(inner, rest)
		if i++; i >= len(lines) {
			break
		}
		if fenceOpen.MatchString(lines[i]) {
			// Tags inside a code block are text.
			mark, _ := fenceMark(lines[i])
			for {
				inner = append(inner, lines[i])
				if i++; i >= len(lines) {
					break
				}
				if s := strings.TrimSpace(lines[i]); len(s) >= len(mark) && strings.Count(s, mark[:1]) == len(s) {
					break
				}
			}
			if i >= len(lines) {
				break
			}
		}
		rest = lines[i]
	}
	// A section that is never closed is not folded: it would take the rest of
	// the card with it.
	start, label, stop := "<details>", "summary", "</details>"
	switch {
	case !closed:
		start, label, stop = "<p>", "strong", ""
	case open[1] != "" && openAttr.MatchString(open[1]):
		start = "<details open>"
	}
	body := strings.Join(inner, "\n")
	if m := summaryPart.FindStringSubmatchIndex(body); m != nil {
		r.out.WriteString(start + "<" + label + ">")
		r.inline(strings.Join(strings.Fields(body[m[4]:m[5]]), " "), 0)
		r.out.WriteString("</" + label + ">")
		if !closed {
			r.out.WriteString("</p>")
		}
		body = body[m[1]:]
	} else if closed {
		r.out.WriteString(start + "<summary>Details</summary>")
	}
	r.blocks(strings.Split(body, "\n"), depth+1)
	r.out.WriteString(stop)
	if !isBlank(after) {
		r.blocks([]string{after}, depth+1)
	}
	return i
}

func tableCells(row string) []string {
	row = strings.TrimSpace(row)
	row = strings.TrimPrefix(row, "|")
	var cells []string
	var cell strings.Builder
	code := false
	for i := 0; i < len(row); i++ {
		switch c := row[i]; {
		case c == '\\' && i+1 < len(row) && row[i+1] == '|':
			cell.WriteByte('|')
			i++
		case c == '`':
			code = !code
			cell.WriteByte(c)
		case c == '|' && !code:
			cells = append(cells, strings.TrimSpace(cell.String()))
			cell.Reset()
		default:
			cell.WriteByte(c)
		}
	}
	if last := strings.TrimSpace(cell.String()); last != "" {
		cells = append(cells, last)
	}
	return cells
}

func (r *renderer) table(lines []string, i int) int {
	head := tableCells(lines[i])
	var classes []string
	for _, rule := range tableCells(lines[i+1]) {
		switch {
		case strings.HasPrefix(rule, ":") && strings.HasSuffix(rule, ":"):
			classes = append(classes, ` class="center"`)
		case strings.HasSuffix(rule, ":"):
			classes = append(classes, ` class="right"`)
		default:
			classes = append(classes, "")
		}
	}
	// A row is written with the cells it has. Padding it to the header's width
	// would make the output rows times columns.
	row := func(tag string, cells []string) {
		r.step()
		r.out.WriteString("<tr>")
		for n, text := range cells {
			r.step()
			class := ""
			if n < len(classes) {
				class = classes[n]
			}
			r.out.WriteString("<" + tag + class + ">")
			r.inline(text, 0)
			r.out.WriteString("</" + tag + ">")
		}
		r.out.WriteString("</tr>")
	}
	r.out.WriteString(`<div class="table"><table><thead>`)
	row("th", head)
	r.out.WriteString("</thead><tbody>")
	for i += 2; i < len(lines) && !isBlank(lines[i]) && strings.Contains(lines[i], "|"); i++ {
		// Cells beyond the header are kept: dropping them would hide text.
		row("td", tableCells(lines[i]))
	}
	r.out.WriteString("</tbody></table></div>")
	return i
}

func (r *renderer) list(lines []string, i, depth int) int {
	first := listItem.FindStringSubmatch(lines[i])
	indent := len(first[1])
	ordered := first[2][0] >= '0' && first[2][0] <= '9'
	tag := "ul"
	if ordered {
		tag = "ol"
		if start := strings.TrimRight(first[2], ".)"); start != "1" {
			if n, err := strconv.Atoi(start); err == nil {
				r.out.WriteString(`<ol start="` + strconv.Itoa(n) + `">`)
			}
		} else {
			r.out.WriteString("<ol>")
		}
	} else {
		r.out.WriteString("<ul>")
	}
	text := 0 // the next line that is not blank, once it has been looked for
	for i < len(lines) {
		r.step()
		m := listItem.FindStringSubmatch(lines[i])
		if m == nil || len(m[1]) != indent || isRule(lines[i]) || (m[2][0] >= '0' && m[2][0] <= '9') != ordered {
			break
		}
		width := len(m[0])
		item := []string{lines[i][width:]}
		for i++; i < len(lines); i++ {
			l := lines[i]
			lead := len(l) - len(strings.TrimLeft(l, " "))
			if isBlank(l) {
				// A blank line stays in the item only if indented text follows. A run
				// of them is scanned once.
				if text <= i {
					for text = i + 1; text < len(lines) && isBlank(lines[text]); text++ {
					}
				}
				if j := text; j < len(lines) && len(lines[j])-len(strings.TrimLeft(lines[j], " ")) > indent {
					item = append(item, "")
					continue
				}
				break
			}
			if lead > indent {
				item = append(item, l[min(lead, width):])
				continue
			}
			if startsBlock(lines, i) || isBlank(item[len(item)-1]) {
				break
			}
			item = append(item, l)
		}
		for i < len(lines) && isBlank(lines[i]) {
			if i+1 < len(lines) {
				if next := listItem.FindStringSubmatch(lines[i+1]); next != nil && len(next[1]) == indent {
					i++
					continue
				}
			}
			break
		}
		r.out.WriteString("<li>")
		switch {
		case strings.HasPrefix(item[0], "[ ] "):
			r.out.WriteString("☐ ")
			item[0] = item[0][4:]
		case strings.HasPrefix(item[0], "[x] "), strings.HasPrefix(item[0], "[X] "):
			r.out.WriteString("☑ ")
			item[0] = item[0][4:]
		}
		// The first paragraph of an item is written without <p>, so short lists
		// stay tight.
		n := 0
		for n < len(item) && !isBlank(item[n]) && (n == 0 || !startsBlock(item, n)) {
			n++
		}
		if n > 0 && !startsBlock(item, 0) {
			r.paragraph(item[:n], false)
		} else {
			n = 0
		}
		r.blocks(item[n:], depth+1)
		r.out.WriteString("</li>")
	}
	r.out.WriteString("</" + tag + ">")
	return i
}

// imageAt parses ![alt](dest) at the start of s and returns its length.
func imageAt(s string) (alt, dest string, n int, ok bool) {
	if !strings.HasPrefix(s, "![") {
		return "", "", 0, false
	}
	alt, dest, n, ok = linkAt(s[1:])
	return alt, dest, n + 1, ok
}

// linkAt parses [text](dest) at the start of s and returns its length.
func linkAt(s string) (text, dest string, n int, ok bool) {
	if !strings.HasPrefix(s, "[") {
		return "", "", 0, false
	}
	window := s[:min(len(s), maxSpan)]
	depth, end := 0, -1
	for i := 0; i < len(window) && end < 0; i++ {
		switch window[i] {
		case '\\':
			i++
		case '[':
			depth++
		case ']':
			if depth--; depth == 0 {
				end = i
			}
		}
	}
	if end < 0 || end+1 >= len(window) || window[end+1] != '(' {
		return "", "", 0, false
	}
	depth = 0
	for i := end + 1; i < len(window); i++ {
		switch window[i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				dest = strings.TrimSpace(window[end+2 : i])
				if strings.HasPrefix(dest, "<") && strings.HasSuffix(dest, ">") {
					dest = dest[1 : len(dest)-1]
				}
				return window[1:end], dest, i + 1, true
			}
		case '\n':
			return "", "", 0, false
		}
	}
	return "", "", 0, false
}

func (r *renderer) image(alt, dest string) {
	if r.figure != nil {
		if uri, ok := r.figure(dest); ok {
			src := html.EscapeString(uri)
			r.figures += len(src)
			r.out.WriteString(`<figure><img src="` + src + `" alt="` + html.EscapeString(alt) + `"></figure>`)
			return
		}
	}
	// A destination that is not a file name is words somebody wrote.
	text := alt
	switch {
	case text == "":
		text = dest
	case dest != "" && (!siblingName.MatchString(dest) || figureTypes[strings.ToLower(filepath.Ext(dest))] == ""):
		text += " (" + dest + ")"
	}
	r.out.WriteString(`<span class="missing">Figure unavailable: ` + html.EscapeString(text) + `</span>`)
}

// webLink returns dest when it is an absolute http or https URL.
func webLink(dest string) (string, bool) {
	if strings.ContainsAny(dest, " \t\n\"<>\\") {
		return "", false
	}
	u, err := url.Parse(dest)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	return dest, true
}

func (r *renderer) anchor(dest string, label func()) {
	esc := html.EscapeString(dest)
	r.out.WriteString(`<a href="` + esc + `" title="` + esc + `" target="_blank" rel="noopener noreferrer">`)
	label()
	r.out.WriteString("</a>")
}

var (
	breakTag = regexp.MustCompile(`(?i)^<br\s*/?>`)
	bareURL  = regexp.MustCompile(`^https?://[^\s<>"'\x60\\]+`)
)

func isWordByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func isPunct(c byte) bool {
	return c > ' ' && c < 0x7f && !isWordByte(c)
}

func (r *renderer) inline(s string, depth int) {
	if depth > maxDepth {
		r.out.WriteString(html.EscapeString(s))
		return
	}
	plain := 0 // start of text not yet written
	flush := func(to int) {
		if to > plain {
			r.out.WriteString(html.EscapeString(s[plain:to]))
		}
	}
	// noClose remembers code-span lengths with no closing run ahead.
	noClose := map[int]bool{}
	for i := 0; i < len(s); {
		r.step()
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && isPunct(s[i+1]):
			flush(i)
			r.out.WriteString(html.EscapeString(s[i+1 : i+2]))
			i += 2
			plain = i
			continue
		case c == '`':
			run := 1
			for i+run < len(s) && s[i+run] == '`' {
				run++
			}
			end := -1
			if !noClose[run] {
				for j := i + run; j < len(s); {
					if s[j] != '`' {
						j++
						continue
					}
					k := j
					for k < len(s) && s[k] == '`' {
						k++
					}
					if k-j == run {
						end = j
						break
					}
					j = k
				}
				noClose[run] = end < 0
			}
			if end >= 0 {
				flush(i)
				code := strings.ReplaceAll(s[i+run:end], "\n", " ")
				if len(code) > 2 && code[0] == ' ' && code[len(code)-1] == ' ' {
					code = code[1 : len(code)-1]
				}
				r.out.WriteString("<code>" + html.EscapeString(code) + "</code>")
				i = end + run
				plain = i
			} else {
				i += run
			}
			continue
		case c == '!':
			if alt, dest, n, ok := imageAt(s[i:min(len(s), i+maxSpan)]); ok {
				flush(i)
				r.image(alt, dest)
				i += n
				plain = i
				continue
			}
		case c == '[':
			if text, dest, n, ok := linkAt(s[i:min(len(s), i+maxSpan)]); ok {
				flush(i)
				if href, safe := webLink(dest); safe {
					if strings.TrimSpace(text) == "" {
						text = href
					}
					r.anchor(href, func() { r.out.WriteString(html.EscapeString(text)) })
				} else {
					// Not a web link: show the text and where it claims to go.
					r.inline(text, depth+1)
					r.out.WriteString(html.EscapeString(" (" + dest + ")"))
				}
				i += n
				plain = i
				continue
			}
		case c == '<':
			if m := breakTag.FindString(s[i:min(len(s), i+16)]); m != "" {
				flush(i)
				r.out.WriteString("<br>")
				i += len(m)
				plain = i
				continue
			}
			if end := strings.IndexByte(s[i:min(len(s), i+maxSpan)], '>'); end > 1 {
				if href, safe := webLink(s[i+1 : i+end]); safe {
					flush(i)
					r.anchor(href, func() { r.out.WriteString(html.EscapeString(href)) })
					i += end + 1
					plain = i
					continue
				}
			}
		case c == 'h' && (i == 0 || !isWordByte(s[i-1])):
			if m := bareURL.FindString(s[i:min(len(s), i+maxSpan)]); m != "" {
				m = strings.TrimRight(m, ".,;:!?)]}*_")
				if href, safe := webLink(m); safe {
					flush(i)
					r.anchor(href, func() { r.out.WriteString(html.EscapeString(href)) })
					i += len(m)
					plain = i
					continue
				}
			}
		case c == '*' || c == '_' || c == '~':
			if tag, inner, n, ok := emphasisAt(s, i); ok {
				flush(i)
				r.out.WriteString("<" + tag + ">")
				r.inline(inner, depth+1)
				r.out.WriteString("</" + tag + ">")
				i += n
				plain = i
				continue
			}
		}
		i++
	}
	flush(len(s))
}

// emphasisAt parses **strong**, __strong__, *em*, _em_ or ~~del~~ at s[i:].
func emphasisAt(s string, i int) (tag, inner string, n int, ok bool) {
	c := s[i]
	delim, tag := s[i:i+1], "em"
	if i+1 < len(s) && s[i+1] == c {
		delim = s[i : i+2]
		tag = "strong"
		if c == '~' {
			tag = "del"
		}
	} else if c == '~' {
		return "", "", 0, false
	}
	start := i + len(delim)
	if start >= len(s) || s[start] == ' ' || s[start] == '\n' || s[start] == c {
		return "", "", 0, false
	}
	if c == '_' && i > 0 && isWordByte(s[i-1]) {
		return "", "", 0, false
	}
	window := s[:min(len(s), start+maxSpan)]
	for j := start + 1; j+len(delim) <= len(window); j++ {
		if window[j] == '`' {
			// A code span may hold the delimiter.
			if k := strings.IndexByte(window[j+1:], '`'); k >= 0 {
				j += k + 1
			}
			continue
		}
		if window[j:j+len(delim)] != delim || window[j-1] == ' ' || window[j-1] == '\n' || window[j-1] == '\\' {
			continue
		}
		end := j + len(delim)
		if len(delim) == 1 && end < len(s) && s[end] == c {
			j++
			continue
		}
		if c == '_' && end < len(s) && isWordByte(s[end]) {
			continue
		}
		return tag, s[start:j], end - i, true
	}
	return "", "", 0, false
}
