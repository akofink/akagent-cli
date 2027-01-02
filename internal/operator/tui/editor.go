package tui

// The one editing field of the view: messages, answers, notes and typed
// addresses. It keeps the text in Model.input and holds only where the cursor
// is, what is selected and what can be undone, as rune positions.

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxUndo = 200

type editState struct {
	text        string
	cur, anchor int
}

type editor struct {
	// seen is Model.input as the editor left it. Anything else was put there
	// from outside, so the cursor goes to its end.
	seen        string
	cur, anchor int // anchor is -1 with nothing selected
	undo, redo  []editState
	// typing joins a run of typed characters into one undo step.
	typing bool
	// goal is the column kept while moving up and down, -1 for none.
	goal     int
	dragging bool
}

// sync accepts a change made to text from outside the editor.
func (e *editor) sync(text string) {
	if text == e.seen {
		return
	}
	*e = editor{seen: text, cur: utf8.RuneCountInString(text), anchor: -1, goal: -1}
}

// selection returns the selected range, empty when nothing is selected.
func (e *editor) selection() (int, int) {
	if e.anchor < 0 || e.anchor == e.cur {
		return e.cur, e.cur
	}
	return min(e.anchor, e.cur), max(e.anchor, e.cur)
}

func (e *editor) selected() string {
	from, to := e.selection()
	return string([]rune(e.seen)[from:to])
}

// move puts the cursor at pos, extending the selection when extend is set.
func (e *editor) move(pos int, extend bool) {
	pos = max(0, min(pos, utf8.RuneCountInString(e.seen)))
	switch {
	case !extend:
		e.anchor = -1
	case e.anchor < 0:
		e.anchor = e.cur
	}
	e.cur, e.typing = pos, false
}

// replace puts s in place of from..to and returns the new text, or false when
// it would pass limit bytes.
func (e *editor) replace(from, to int, s string, limit int, typed bool) (string, bool) {
	r := []rune(e.seen)
	next := string(r[:from]) + s + string(r[to:])
	if len(next) > limit && len(next) > len(e.seen) {
		return e.seen, false
	}
	if !typed || !e.typing || from != to || len(e.undo) == 0 {
		e.undo = append(e.undo, editState{e.seen, e.cur, e.anchor})
		if len(e.undo) > maxUndo {
			e.undo = e.undo[1:]
		}
	}
	e.redo = nil
	e.seen, e.cur, e.anchor, e.goal = next, from+utf8.RuneCountInString(s), -1, -1
	// A space ends a run, so undo takes back about a word.
	e.typing = typed && s != " "
	return next, true
}

// step moves one state from one stack to the other.
func (e *editor) step(from, to *[]editState) string {
	if len(*from) == 0 {
		return e.seen
	}
	s := (*from)[len(*from)-1]
	*from = (*from)[:len(*from)-1]
	*to = append(*to, editState{e.seen, e.cur, e.anchor})
	e.seen, e.cur, e.anchor, e.typing, e.goal = s.text, s.cur, s.anchor, false, -1
	return e.seen
}

// wordLeft and wordRight return the next word boundary from pos.
func wordLeft(r []rune, pos int) int {
	for pos > 0 && unicode.IsSpace(r[pos-1]) {
		pos--
	}
	for pos > 0 && !unicode.IsSpace(r[pos-1]) {
		pos--
	}
	return pos
}

func wordRight(r []rune, pos int) int {
	for pos < len(r) && unicode.IsSpace(r[pos]) {
		pos++
	}
	for pos < len(r) && !unicode.IsSpace(r[pos]) {
		pos++
	}
	return pos
}

// visualRow is one drawn line of the field: the runes start..end, without the
// newline. soft is set when the line was wrapped rather than ended.
type visualRow struct {
	start, end int
	soft       bool
}

// layoutRows wraps text to width cells, at a space where there is one. It keeps
// every rune, so a screen position maps back to a position in the text.
func layoutRows(text string, width int) []visualRow {
	width = max(width, 4)
	r := []rune(text)
	var rows []visualRow
	start, cells, space := 0, 0, -1
	for i := 0; i < len(r); i++ {
		if r[i] == '\n' {
			rows = append(rows, visualRow{start: start, end: i})
			start, cells, space = i+1, 0, -1
			continue
		}
		n := textWidth(showRune(r[i]))
		if cells+n > width && i > start {
			end := i
			if space >= start && r[i] != ' ' {
				end = space + 1
			}
			rows = append(rows, visualRow{start: start, end: end, soft: true})
			start, space = end, -1
			cells = 0
			for _, c := range r[start:i] {
				cells += textWidth(showRune(c))
			}
		}
		if r[i] == ' ' {
			space = i
		}
		cells += n
	}
	return append(rows, visualRow{start: start, end: len(r)})
}

// showRune is how one rune is drawn: control characters never reach the
// terminal.
func showRune(r rune) string {
	if r == '\t' {
		return " "
	}
	if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
		return "?"
	}
	return string(r)
}

func showRunes(r []rune) string {
	var b strings.Builder
	for _, c := range r {
		b.WriteString(showRune(c))
	}
	return b.String()
}

// rowOf returns the row the cursor is drawn on.
func rowOf(rows []visualRow, cur int) int {
	for i, row := range rows {
		if cur < row.end || cur == row.end && !row.soft {
			return i
		}
	}
	return len(rows) - 1
}

func columnOf(r []rune, row visualRow, cur int) int {
	return textWidth(showRunes(r[row.start:max(row.start, min(cur, row.end))]))
}

// positionAt returns the text position at column col of row.
func positionAt(r []rune, row visualRow, col int) int {
	cells := 0
	for i := row.start; i < row.end; i++ {
		n := textWidth(showRune(r[i]))
		if cells+n > col {
			return i
		}
		cells += n
	}
	if row.soft && row.end > row.start {
		return row.end - 1
	}
	return row.end
}

// cleanPaste keeps the lines of pasted text and drops what cannot be typed.
func cleanPaste(s string, multiline bool) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' && multiline:
			return '\n'
		case r == '\n' || r == '\t':
			return ' '
		case unicode.IsControl(r) || r == utf8.RuneError:
			return -1
		}
		return r
	}, s)
}
