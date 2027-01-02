package tui

// The input views: one wrapping field at the bottom of the screen, above it
// who the message goes to and what was said before.

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/akofink/akagent-cli/internal/operator"
)

const (
	maxAddressBytes = 128
	fieldPrefix     = "│ "
)

// Editing reports whether a text field has the keyboard, which is when the
// terminal is asked for mouse, paste and modified-key reports.
func (m *Model) Editing() bool { return m.Mode == ModeInput && m.Status != StatusDisabled }

func (m *Model) multiline() bool { return m.inputKind != "address" }

func (m *Model) inputLimit() int {
	switch m.inputKind {
	case "address":
		return maxAddressBytes
	case "note":
		return operator.MaxNoteBytes
	case "text":
		return operator.MaxAnswerTextByte
	}
	return MaxMessageBytes
}

// draftKey names what the open field writes, "" for a field with no draft.
func (m *Model) draftKey() string {
	switch m.inputKind {
	case "message":
		return "message:" + m.msgTo
	case "note", "text":
		return m.inputKind + ":" + m.inputID
	}
	return ""
}

// keepDraft records the open field's text as its draft, or drops the draft of
// an emptied field.
func (m *Model) keepDraft() {
	if key := m.draftKey(); key != "" && m.Mode == ModeInput {
		m.setDraft(key, m.input)
	}
}

func (m *Model) setDraft(key, text string) {
	if strings.TrimSpace(text) == "" {
		text = ""
	}
	if m.drafts[key] == text {
		return
	}
	if m.drafts == nil {
		m.drafts = map[string]string{}
	}
	if m.dirty == nil {
		m.dirty = map[string]bool{}
	}
	m.drafts[key], m.dirty[key] = text, true
}

// SetDrafts installs the drafts kept from before.
func (m *Model) SetDrafts(drafts map[string]string) {
	m.drafts = map[string]string{}
	for k, v := range drafts {
		m.drafts[k] = v
	}
}

// TakeDrafts returns the drafts that changed since the last call, the open
// field's included; an empty text means the draft is gone.
func (m *Model) TakeDrafts() map[string]string {
	m.keepDraft()
	if len(m.dirty) == 0 {
		return nil
	}
	out := map[string]string{}
	for k := range m.dirty {
		out[k] = m.drafts[k]
	}
	m.dirty = nil
	return out
}

// TakeClipboard returns text copied or cut since the last call.
func (m *Model) TakeClipboard() string {
	s := m.clipboard
	m.clipboard = ""
	return s
}

// leaveInput is Esc in a field: the text is kept as a draft.
func (m *Model) leaveInput() {
	m.keepDraft()
	kept := strings.TrimSpace(m.input) != ""
	kind := m.inputKind
	m.input, m.inputErr, m.details = "", "", false
	if kind == "address" {
		m.Mode = ModePick
		return
	}
	m.Mode = m.prevMode
	if kept {
		m.Message = "draft kept"
	} else {
		m.Message = "cancelled"
	}
}

func (m *Model) keyInput(k Key) {
	m.ed.sync(m.input)
	switch {
	case k.Special == KeyEsc:
		m.leaveInput()
		return
	case k.Special == "ctrl-o":
		m.details = !m.details
		return
	case k.Special == KeyShiftEnter || k.Special == KeyAltEnter || k.Special == KeyCtrlJ:
		if m.multiline() {
			m.insert("\n", false)
		}
	case k.Special == KeyEnter:
		// A trailing backslash continues the line, for a terminal that tells
		// no modified Enter apart.
		if m.inputKind == "message" && m.ed.cur > 0 && m.ed.cur == utf8.RuneCountInString(m.input) && strings.HasSuffix(m.input, "\\") {
			m.replaceRange(m.ed.cur-1, m.ed.cur, "\n", false)
			break
		}
		m.details = false
		if m.inputKind == "message" || m.inputKind == "address" {
			m.finishCompose()
		} else {
			m.finishInput()
		}
		return
	default:
		m.editKey(k)
	}
	m.scrollField()
}

func (m *Model) replaceRange(from, to int, s string, typed bool) {
	next, ok := m.ed.replace(from, to, s, m.inputLimit(), typed)
	if !ok {
		m.inputErr = fmt.Sprintf("limit of %d bytes reached", m.inputLimit())
		return
	}
	m.input, m.inputErr = next, ""
}

func (m *Model) insert(s string, typed bool) {
	from, to := m.ed.selection()
	m.replaceRange(from, to, s, typed)
}

// erase removes the selection, or else the text between the cursor and to.
func (m *Model) erase(to int) {
	from, end := m.ed.selection()
	if from == end {
		from, end = min(from, to), max(from, to)
	}
	n := utf8.RuneCountInString(m.input)
	from, end = max(from, 0), min(end, n)
	if from < end {
		m.replaceRange(from, end, "", false)
	}
}

func (m *Model) editKey(k Key) {
	e := &m.ed
	r := []rune(m.input)
	_, _, width, _ := m.fieldSize()
	rows := layoutRows(m.input, width)
	at := rowOf(rows, e.cur)
	vertical := func(delta int, extend bool) {
		goal := e.goal
		if goal < 0 {
			goal = columnOf(r, rows[at], e.cur)
		}
		switch next := at + delta; {
		case next < 0:
			e.move(0, extend)
		case next >= len(rows):
			e.move(len(r), extend)
		default:
			e.move(positionAt(r, rows[next], goal), extend)
		}
		e.goal = goal
	}
	horizontal := func(pos int, extend bool) {
		e.move(pos, extend)
		e.goal = -1
	}
	from, to := e.selection()
	rowEnd := rows[at].end
	if rows[at].soft && rowEnd > rows[at].start {
		rowEnd--
	}
	switch k.Special {
	case "":
		if k.Rune >= 0x20 && k.Rune != 0x7f {
			m.insert(string(k.Rune), true)
		}
	case KeyPaste:
		m.insert(cleanPaste(k.Text, m.multiline()), false)
	case KeyBackspace:
		m.erase(e.cur - 1)
	case KeyDelete, "ctrl-d":
		m.erase(e.cur + 1)
	case KeyAltBackspace, "ctrl-w":
		m.erase(wordLeft(r, e.cur))
	case KeyCtrlDelete, "alt-d":
		m.erase(wordRight(r, e.cur))
	case "ctrl-u": // to the start of the typed line, not of the wrapped row
		start := e.cur
		for start > 0 && r[start-1] != '\n' {
			start--
		}
		if start == e.cur && start > 0 {
			start--
		}
		m.erase(start)
	case "ctrl-k":
		end := e.cur
		for end < len(r) && r[end] != '\n' {
			end++
		}
		if end == e.cur && end < len(r) {
			end++ // at the end of a line, join the next
		}
		m.erase(end)
	case KeyLeft, KeyShiftLeft:
		pos := e.cur - 1
		if from != to && k.Special == KeyLeft {
			pos = from
		}
		horizontal(pos, k.Special == KeyShiftLeft)
	case KeyRight, KeyShiftRight:
		pos := e.cur + 1
		if from != to && k.Special == KeyRight {
			pos = to
		}
		horizontal(pos, k.Special == KeyShiftRight)
	case KeyCtrlLeft, "alt-b":
		horizontal(wordLeft(r, e.cur), false)
	case KeyCtrlRight, "alt-f":
		horizontal(wordRight(r, e.cur), false)
	case KeyUp, KeyShiftUp:
		vertical(-1, k.Special == KeyShiftUp)
	case KeyDown, KeyShiftDown:
		vertical(1, k.Special == KeyShiftDown)
	case KeyHome, KeyShiftHome, "ctrl-a":
		horizontal(rows[at].start, k.Special == KeyShiftHome)
	case KeyEnd, KeyShiftEnd, "ctrl-e":
		horizontal(rowEnd, k.Special == KeyShiftEnd)
	case "ctrl-z":
		m.input, m.inputErr = e.step(&e.undo, &e.redo), ""
	case "ctrl-y":
		m.input, m.inputErr = e.step(&e.redo, &e.undo), ""
	case KeyCtrlC:
		m.clipboard = e.selected()
		m.Message = "copied"
	case "ctrl-x":
		if from != to {
			m.clipboard = e.selected()
			m.erase(e.cur)
		}
	case KeyPress, KeyDrag, KeyRelease:
		m.mouse(k)
	case KeyWheelUp:
		m.histScroll += 3
	case KeyWheelDown:
		m.histScroll = max(m.histScroll-3, 0)
	}
}

// mouse places the cursor with a press and selects with a drag.
func (m *Model) mouse(k Key) {
	top, shown, width, first := m.fieldPlace()
	e := &m.ed
	switch k.Special {
	case KeyRelease:
		e.dragging = false
		return
	case KeyPress:
		if k.Y < top || k.Y >= top+shown {
			return
		}
	case KeyDrag:
		if !e.dragging {
			return
		}
	}
	rows := layoutRows(m.input, width)
	row := max(0, min(k.Y-top+first, len(rows)-1))
	pos := positionAt([]rune(m.input), rows[row], max(k.X-textWidth(fieldPrefix), 0))
	e.move(pos, k.Special == KeyDrag)
	e.goal = -1
	e.dragging = true
}

// headRows is the title bar and status line at the top of every view.
func (m *Model) headRows(w int) []string {
	head := []string{m.titleBarFor(w)}
	if s := m.statusLine(); s != "" {
		head = append(head, wrap(s, w, 2)...)
	}
	return head
}

func (m *Model) screen() (int, int) {
	w, h := m.viewW, m.viewH
	if w <= 0 || h <= 0 {
		w, h = 80, 24
	}
	return max(w, 20), max(h, 6)
}

// fieldSize returns the height of the body, the lines of the head, the width
// of the field and the most lines the field takes.
func (m *Model) fieldSize() (avail, head, width, most int) {
	w, h := m.screen()
	head = m.headLines(w)
	avail = h - head - 2
	// One cell is left for a cursor after the last column.
	return avail, head, w - textWidth(fieldPrefix) - 1, max(avail-3, 1)
}

// fieldPlace returns the screen line of the field's first drawn row, how many
// rows are drawn, their width and the first one drawn.
func (m *Model) fieldPlace() (top, shown, width, first int) {
	avail, head, width, most := m.fieldSize()
	rows := layoutRows(m.input, width)
	least := 1
	if m.multiline() {
		least = min(3, most)
	}
	shown = min(max(len(rows), least), most)
	cur := m.cursor()
	at := rowOf(rows, cur)
	first = max(0, min(max(min(m.fieldTop, at), at-shown+1), len(rows)-shown))
	return head + avail - shown, shown, width, first
}

// cursor is the cursor position, at the end for text the editor has not seen.
func (m *Model) cursor() int {
	if m.input != m.ed.seen {
		return utf8.RuneCountInString(m.input)
	}
	return m.ed.cur
}

// scrollField remembers which row of the field is drawn first, so the view
// stays still while the cursor moves inside it.
func (m *Model) scrollField() {
	if m.Mode == ModeInput {
		_, _, _, m.fieldTop = m.fieldPlace()
	}
}

// fieldLines draws the field. The cursor after the last character shows as an
// underscore, for a reader of plain text.
func (m *Model) fieldLines(cursor bool) []string {
	_, shown, width, first := m.fieldPlace()
	r := []rune(m.input)
	rows := layoutRows(m.input, width)
	at := rowOf(rows, m.cursor())
	var out []string
	for i := first; i < first+shown; i++ {
		line := fieldPrefix
		if i < len(rows) {
			line += showRunes(r[rows[i].start:rows[i].end])
			if cursor && i == at && m.cursor() == rows[i].end {
				line += "_"
			}
		}
		out = append(out, line)
	}
	return out
}

// Span is a run of cells on one screen line, drawn in reverse video.
type Span struct{ Line, From, To int }

// Highlights returns the cursor and the selection of the open field.
func (m *Model) Highlights() []Span {
	if !m.Editing() {
		return nil
	}
	top, shown, width, first := m.fieldPlace()
	r := []rune(m.input)
	rows := layoutRows(m.input, width)
	from, to := m.cursor(), m.cursor()
	if m.input == m.ed.seen {
		from, to = m.ed.selection()
	}
	var out []Span
	left := textWidth(fieldPrefix)
	for i := first; i < first+shown && i < len(rows); i++ {
		row := rows[i]
		if from != to {
			a, b := max(from, row.start), min(to, row.end)
			if a < b {
				out = append(out, Span{top + i - first, left + columnOf(r, row, a), left + columnOf(r, row, b)})
			}
		} else if i == rowOf(rows, from) {
			col := left + columnOf(r, row, from)
			n := 1
			if from < row.end {
				n = textWidth(showRune(r[from]))
			}
			out = append(out, Span{top + i - first, col, col + n})
		}
	}
	return out
}

// recipientStatus says in plain words what a message to addr does.
func (m *Model) recipientStatus(addr string) string {
	if box, ok := m.mailbox(addr); ok {
		switch box.Tag {
		case operator.StateAwake:
			return "It is running and gets your message."
		case operator.StateAsleep:
			return "Asleep. Your message starts it."
		case operator.StateOff:
			return "Waking is paused there. Your message waits."
		}
		return box.Machine + " is not reachable. Your message waits and is sent when it is back."
	}
	if operator.IsRemoteAddress(addr) {
		return "On another machine. Sent there, or waits until it is reachable."
	}
	ask := " You will be asked to confirm."
	if m.Mode == ModeConfirm {
		ask = ""
	}
	l, live := m.live[addr]
	switch {
	case live && l.WakeHeld:
		return "Busy. It may not see your message until its next turn."
	case live:
		return "It is running and gets your message."
	}
	if at, asked := m.askedAt(addr); asked {
		return "It asked you something " + age(m.Now.Sub(at)) + " ago and should read your answer."
	}
	if _, stale := m.staleBy[addr]; stale {
		return "It was replaced, so nobody reads this." + ask
	}
	return "Nobody is reading this." + ask
}

// recipientDetails is what the details key shows.
func (m *Model) recipientDetails(w int) []string {
	lines := wrapFull("address "+m.msgTo, w-1)
	if l, ok := m.live[m.msgTo]; ok {
		var parts []string
		for _, p := range []string{l.CLI, l.Where} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		if l.Session != "" {
			parts = append(parts, "session "+clean(l.Session, 40))
		}
		lines = append(lines, wrapFull("listening: "+strings.Join(parts, ", "), w-1)...)
	}
	if m.msgThread != "" {
		lines = append(lines, wrapFull("thread "+m.msgThread+"; sent in an akagent.msg/v1 envelope carrying the thread id", w-1)...)
	} else {
		lines = append(lines, "sent as plain text")
		if m.msgReply != "" {
			lines = append(lines, wrapFull("reply to "+m.msgReply, w-1)...)
		}
	}
	return append(lines, fmt.Sprintf("%d of %d bytes", len(m.input), m.inputLimit()))
}

// history draws the conversation with the recipient, without addresses.
func (m *Model) history(w int) []string {
	if m.thr == nil || m.msgThread == "" || m.thr.Summary.ID != m.msgThread {
		return nil
	}
	var lines []string
	name := m.nameOf(m.msgTo)
	for _, msg := range m.thr.Messages {
		if msg.Sys != "" {
			lines = append(lines, wrapFull("-- "+operator.Neutralize(msg.Text, 400), w-1)...)
			continue
		}
		who := "You"
		if msg.Dir == "in" {
			who = name
		}
		head := preview(who, max(w-16, 8)) + ", " + since(m.Now, msg.At)
		switch msg.State {
		case operator.SendWaiting:
			head += " (waiting)"
		case operator.SendGaveUp, operator.SendCancelled, operator.SendRefused:
			head += " (not sent)"
		}
		lines = append(lines, head)
		lines = append(lines, indentLines(wrapFull(msg.Text, w-3), "  ")...)
	}
	return lines
}

func since(now, at time.Time) string { return age(now.Sub(at)) + " ago" }

// inputHead says what the field writes.
func (m *Model) inputHead(w int) []string {
	switch m.inputKind {
	case "address":
		return append([]string{"Send a message to which address?"}, wrapFull("Format: "+AddressHint+".", w-2)...)
	case "note", "text":
		label := "Your answer to: "
		if m.inputKind == "note" {
			label = "Note on: "
		}
		it, _ := m.itemByID(m.inputID)
		return []string{preview(label+it.Title, w-1)}
	}
	lines := []string{preview("To: "+m.nameOf(m.msgTo), w-1)}
	lines = append(lines, wrapFull(m.recipientStatus(m.msgTo), w-1)...)
	if ask, ok := m.itemByID(m.msgReply); ok && m.msgThread == "" {
		lines = append(lines, preview("About: "+ask.Title, w-1))
		lines = append(lines, wrapFull("This does not answer it; it stays open.", w-1)...)
	}
	return lines
}

// inputBody draws an input view: what is being written at the top, the text it
// belongs to in the middle, and the field at the bottom.
func (m *Model) inputBody(w, avail int) []string {
	field := m.fieldLines(m.Mode == ModeInput)
	room := avail - len(field)
	head := m.inputHead(w)
	if len(head) > room {
		head = head[:max(room, 0)]
	}
	room -= len(head)
	var middle []string
	switch {
	case m.details && m.inputKind == "message":
		middle = m.recipientDetails(w)
	case m.inputKind == "message":
		middle = m.history(w)
	case m.inputKind != "address":
		under := m.underlay(w, avail)
		// The card stays readable above the field, from its top.
		if len(under) > room-1 {
			under = under[:max(room-1, 0)]
		}
		middle = under
	}
	lines := append([]string(nil), head...)
	if room > 1 {
		keep := room - 1 // a blank line under the head
		lines = append(lines, "")
		if len(middle) > keep {
			if m.inputKind == "message" && !m.details {
				// The newest messages, unless the wheel scrolled back.
				m.histScroll = min(m.histScroll, len(middle)-keep)
				end := len(middle) - m.histScroll
				middle = middle[end-keep : end]
			} else {
				middle = middle[:keep]
			}
		}
		lines = append(lines, middle...)
	}
	for len(lines)+len(field) < avail {
		lines = append(lines, "")
	}
	return append(lines, field...)
}

// inputFooter is the context line and the keys of an input view.
func (m *Model) inputFooter(w int) []string {
	context := ""
	switch {
	case m.inputErr != "":
		context = "! " + clean(m.inputErr, 300)
	case len(m.input) > m.inputLimit()*9/10:
		context = fmt.Sprintf("%d of %d bytes", len(m.input), m.inputLimit())
	case m.Message != "":
		context = clean(m.Message, 300)
	}
	send := "Enter send"
	if m.inputKind == "note" {
		send = "Enter save note"
	}
	if m.inputKind == "address" {
		return []string{context, "Enter next  Esc back to the list"}
	}
	details := ""
	if m.inputKind == "message" {
		details = "  Ctrl-O details"
	}
	keys := send + "  Shift+Enter new line  Esc keep draft" + details
	if textWidth(keys) > w-1 {
		keys = send + "  S-Enter line  Esc back"
		if details != "" {
			keys += "  ^O info"
		}
		if textWidth(keys) > w-1 {
			keys = send + "  Esc back"
		}
	}
	return []string{context, keys}
}
