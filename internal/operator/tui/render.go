package tui

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/akofink/akagent-cli/internal/operator"
)

// runeWidth approximates terminal cell width: combining and invisible runes
// take none, East Asian wide and emoji ranges take two.
func runeWidth(r rune) int {
	switch {
	case r == 0 || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r):
		return 0
	case r >= 0x1100 && r <= 0x115F, r >= 0x2E80 && r <= 0xA4CF, r >= 0xAC00 && r <= 0xD7A3,
		r >= 0xF900 && r <= 0xFAFF, r >= 0xFE30 && r <= 0xFE6F, r >= 0xFF00 && r <= 0xFF60,
		r >= 0xFFE0 && r <= 0xFFE6, r >= 0x1F300 && r <= 0x1F64F, r >= 0x1F900 && r <= 0x1F9FF,
		r >= 0x20000 && r <= 0x3FFFD:
		return 2
	}
	return 1
}

func textWidth(s string) int {
	n := 0
	for _, r := range s {
		n += runeWidth(r)
	}
	return n
}

// fit truncates s to w cells, ending with "~" when cut, and pads to w.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if textWidth(s) <= w {
		return s + strings.Repeat(" ", w-textWidth(s))
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		rw := runeWidth(r)
		if n+rw > w-1 {
			break
		}
		b.WriteRune(r)
		n += rw
	}
	b.WriteString("~")
	n++
	return b.String() + strings.Repeat(" ", w-n)
}

func trimR(s string) string { return strings.TrimRight(s, " ") }

// wrap breaks s at spaces into lines of at most w cells, at most limit lines.
func wrap(s string, w, limit int) []string {
	var lines []string
	cur := ""
	for _, word := range strings.Fields(s) {
		for textWidth(word) > w {
			r := []rune(word)
			cut, n := 0, 0
			for cut < len(r) && n+runeWidth(r[cut]) <= w {
				n += runeWidth(r[cut])
				cut++
			}
			if cur != "" {
				lines = append(lines, cur)
				cur = ""
			}
			lines = append(lines, string(r[:cut]))
			word = string(r[cut:])
		}
		switch {
		case cur == "":
			cur = word
		case textWidth(cur)+1+textWidth(word) <= w:
			cur += " " + word
		default:
			lines = append(lines, cur)
			cur = word
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	if len(lines) > limit {
		lines = lines[:limit]
		lines[limit-1] = fit(lines[limit-1], w-1)
		lines[limit-1] = trimR(lines[limit-1]) + "~"
	}
	return lines
}

// clean makes untrusted text single-line and safe to print.
func clean(s string, maxRunes int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, s)
	return operator.Neutralize(s, maxRunes)
}

func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(int(d.Seconds()), 0))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func clock(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Format("15:04:05")
}

// expiryBadge returns a short "exp 7m" when an ask expires soon.
func (m *Model) expiryBadge(it operator.Item) string {
	if it.Expires == "" {
		return ""
	}
	at, err := time.Parse(time.RFC3339, it.Expires)
	if err != nil {
		return ""
	}
	rem := at.Sub(m.Now)
	switch {
	case rem <= 0:
		return "expired"
	case rem <= ExpiringSoon:
		return "exp " + age(rem+time.Minute-1)
	}
	return ""
}

func urgencyLabel(u string) string {
	switch u {
	case "now":
		return "NOW"
	case "high":
		return "high"
	case "low":
		return "low"
	}
	return "norm"
}

func typeLabel(it operator.Item) string {
	if it.Malformed {
		return "??"
	}
	return it.Type
}

// Render draws the model as exactly h lines of at most w cells. It is a pure
// function of the model and the size.
func Render(m *Model, w, h int) []string {
	if w < 20 {
		w = 20
	}
	if h < 6 {
		h = 6
	}
	var body []string
	var footer []string
	switch {
	case m.Status == StatusDisabled:
		body = m.disabledBody(w)
		footer = []string{"", "r recheck  q quit"}
	case m.Mode == ModeHelp:
		body = helpBody()
		footer = []string{"", "any key returns"}
	case m.Mode == ModeBatch:
		body = m.batchBody(w)
		footer = []string{m.Message, "Enter send all  Esc cancel"}
	case m.Mode == ModePick:
		footer = []string{m.Message, "j/k move  Enter or 1-9 select  t type address  Esc cancel"}
	case m.Mode == ModeConfirm:
		body = m.detailOrList(w, h)
		footer = []string{"dismiss BLOCKING ask? an agent is waiting; it gets a dismissed reply", "Enter confirm dismiss  any other key cancels"}
	case m.Mode == ModeInput:
		body = m.detailOrList(w, h)
		footer = []string{m.inputLine(w), "Enter send  Esc cancel"}
		switch m.inputKind {
		case "note":
			footer[1] = "Enter save note  Esc cancel"
		case "message":
			body = m.composeBody(w)
			footer[1] = "Enter send  Ctrl-J or trailing \\ newline  Esc cancel"
		case "address":
			body = m.composeBody(w)
			footer[1] = "Enter next  Esc back to the picker"
		}
	case m.Mode == ModeDetail:
		body = m.detailBody(w)
		footer = []string{m.contextLine(), "Esc back  j/k next  n note  d snooze  x dismiss  m message  ? help  q quit"}
	default:
		body = nil
		footer = []string{m.contextLine(), "j/k move  Enter open  a batch  A ack  d snooze  x dismiss  m message  ? help"}
		if w >= 90 {
			footer[1] = "j/k move  Enter open  a batch  A ack fyi  d snooze  x dismiss  m message  g group  r refresh  ? help"
		}
	}
	lines := []string{m.titleBar()}
	if s := m.statusLine(); s != "" {
		lines = append(lines, wrap(s, w, 2)...)
	}
	avail := h - len(lines) - len(footer)
	switch {
	case m.Status == StatusDisabled:
	case m.Mode == ModeList, m.Mode == ModeConfirm && m.prevMode == ModeList:
		body = m.listBody(w, avail)
	case m.Mode == ModePick:
		body = m.pickBody(w, avail)
	}
	if len(body) > avail {
		body = body[:avail]
	}
	lines = append(lines, body...)
	for len(lines) < h-len(footer) {
		lines = append(lines, "")
	}
	lines = append(lines, footer...)
	out := make([]string, h)
	for i := range out {
		out[i] = trimR(fit(lines[i], w))
	}
	return out
}

func (m *Model) detailOrList(w, h int) []string {
	if m.prevMode == ModeDetail {
		return m.detailBody(w)
	}
	return nil
}

func (m *Model) inputLine(w int) string {
	label := "answer> "
	switch m.inputKind {
	case "note":
		label = "note> "
	case "message":
		label = "message> "
	case "address":
		label = "address> "
	}
	text := clean(strings.ReplaceAll(m.input, "\n", "\u21b5"), MaxMessageBytes)
	room := w - len(label) - 1
	if r := []rune(text); len(r) > room && room > 0 {
		text = string(r[len(r)-room:])
	}
	return label + text + "_"
}

// composeBody explains who the message goes to and what happens to it.
func (m *Model) composeBody(w int) []string {
	var lines []string
	if m.inputKind == "address" {
		lines = append(lines, "Send a message to which address?", "")
		lines = append(lines, wrap("Format: "+AddressHint+".", w-2, 3)...)
	} else {
		lines = append(lines, "Message to "+clean(m.msgTo, 128))
		if m.msgReply != "" {
			lines = append(lines, wrap("note on ask "+clean(m.msgReply, 128)+" (sent with reply-to; the ask stays open)", w-2, 2)...)
		}
		lines = append(lines, "", fmt.Sprintf("%d of %d bytes", len(m.input), MaxMessageBytes))
		lines = append(lines, wrap("It lands in that inbox as plain text from this operator address. The agent sees it only when its listener is armed or it polls.", w-2, 3)...)
	}
	if m.inputErr != "" {
		lines = append(lines, "", "! "+clean(m.inputErr, 300))
	}
	return lines
}

// pickBody draws the recipient picker, scrolled to keep the cursor visible.
func (m *Model) pickBody(w, avail int) []string {
	cands := m.Candidates()
	cur := min(max(m.pickCur, 0), len(cands)-1)
	lines := []string{"Message which recipient?", ""}
	room := max(avail-len(lines), 1)
	top := 0
	if cur >= room {
		top = cur - room + 1
	}
	for i := top; i < len(cands) && len(lines) < avail; i++ {
		mark := "  "
		if i == cur {
			mark = "> "
		}
		num := "  "
		if i < 9 {
			num = fmt.Sprintf("%d ", i+1)
		}
		if cands[i].Addr == "" {
			lines = append(lines, mark+"t "+"type an address...")
			continue
		}
		lines = append(lines, fit(mark+num+fit(clean(cands[i].Addr, 60), 34)+" "+clean(cands[i].Label, 60), w-1))
	}
	return lines
}

func (m *Model) titleBar() string {
	open, blocking, fyi, snoozed := m.Counts()
	title := fmt.Sprintf(" akagent operator @%s | open %d | blocking %d | fyi %d", clean(m.Machine, 30), open, blocking, fyi)
	if snoozed > 0 {
		title += fmt.Sprintf(" | snoozed %d", snoozed)
	}
	switch m.Status {
	case StatusDisabled:
		title = fmt.Sprintf(" akagent operator @%s | DISABLED", clean(m.Machine, 30))
	case StatusOffline:
		title += " | STALE"
	}
	return title + " | " + clock(m.LastRefresh)
}

func (m *Model) statusLine() string {
	switch {
	case m.Status == StatusOffline:
		return "offline: " + clean(m.Reason, 160)
	case m.Banner != "":
		return "! " + clean(m.Banner, 200)
	case m.Notice != "":
		return "! " + clean(m.Notice, 200)
	case m.ReadOnly != "":
		return "read-only: dispatched-agent environment (" + clean(m.ReadOnly, 60) + ")"
	case m.Warning != "":
		return "warning: " + clean(m.Warning, 200)
	}
	return ""
}

func (m *Model) disabledBody(w int) []string {
	lines := []string{""}
	lines = append(lines, wrap("disabled: "+clean(m.Reason, 300), w-2, 3)...)
	lines = append(lines, "")
	lines = append(lines, wrap("The operator inbox is switched off. Nothing is read from or written to the message store while it is off.", w-2, 4)...)
	lines = append(lines, "")
	lines = append(lines, wrap("To turn it back on, unset AKAGENT_OPERATOR (or set it to on) and remove the operator.disabled marker file from the akagent state root.", w-2, 4)...)
	lines = append(lines, "", "This screen rechecks the switch every refresh and recovers by itself.")
	return lines
}

func (m *Model) listBody(w, avail int) []string {
	rows, cur := m.resolve()
	if len(rows) == 0 {
		lines := []string{"", "  No open asks.", "  m to message an agent."}
		lines = append(lines, fmt.Sprintf("  Polling every %s. Last refresh %s.", m.Refresh, clock(m.LastRefresh)))
		return lines
	}
	top := 0
	if cur >= avail {
		top = cur - avail + 1
	}
	var lines []string
	for i := top; i < len(rows) && len(lines) < avail; i++ {
		lines = append(lines, m.rowLine(rows[i], i == cur, w))
	}
	return lines
}

func (m *Model) rowLine(r row, selected bool, w int) string {
	if r.Header {
		return "-- " + clean(r.Text, w)
	}
	mark := "  "
	if selected {
		mark = "> "
	}
	it := r.Item
	if len(r.Fyi) > 0 {
		var titles []string
		for _, f := range r.Fyi {
			titles = append(titles, clean(f.Title, 60))
		}
		left := fmt.Sprintf("%s  %-4s %-7s %4s ", mark, "fyi", "notices", age(m.Now.Sub(r.Fyi[0].CreatedAt)))
		text := strings.Join(titles, "; ")
		if w < 60 {
			return fit(left, 22) + text
		}
		return fit(left, 22) + fit(clean(it.From, 12), 12) + " " + fmt.Sprintf("(%d) %s", len(r.Fyi), text)
	}
	flag := " "
	if it.Blocking {
		flag = "!"
	}
	left := fmt.Sprintf("%s%s %-4s %-7s %4s ", mark, flag, urgencyLabel(it.Urgency), clean(typeLabel(it), 7), age(m.Now.Sub(it.CreatedAt)))
	title := clean(it.Title, operator.MaxTitleRunes)
	if it.Malformed {
		title = "(malformed) " + title
	}
	if b := m.expiryBadge(it); b != "" {
		title = "[" + b + "] " + title
	}
	if w < 60 {
		return fit(left, 22) + title
	}
	return fit(left, 22) + fit(clean(it.From, 12), 12) + " " + title
}

// choiceHint describes how to answer the item.
func (m *Model) choiceHint(it operator.Item) string {
	switch {
	case it.Secret:
		return "secret ask: refused, see the credential path"
	case !isChoiceType(it) && isTextType(it):
		return "i types an answer"
	case !isChoiceType(it):
		return ""
	}
	var parts []string
	for i, o := range it.Options {
		star := ""
		for _, r := range it.Recommended {
			if r == o.Key {
				star = "*"
			}
		}
		parts = append(parts, fmt.Sprintf("%d %s=%s%s", i+1, clean(o.Key, 12), clean(o.Label, 20), star))
	}
	hint := strings.Join(parts, "  ")
	switch {
	case it.Type == "multi":
		return hint + "  (digits toggle, Enter submits)"
	case requiresEnter(it):
		return hint + "  (Enter confirms)"
	}
	return hint
}

func (m *Model) contextLine() string {
	if m.Message != "" {
		return clean(m.Message, 300)
	}
	if r, ok := m.selected(); ok && !r.Header {
		if len(r.Fyi) > 0 {
			return "A acknowledges all notices from " + clean(r.Item.From, 40)
		}
		return m.choiceHint(r.Item)
	}
	return ""
}

func (m *Model) detailBody(w int) []string {
	r, ok := m.detailRow()
	if !ok {
		return []string{"", "  That ask is no longer open."}
	}
	if len(r.Fyi) > 0 {
		lines := []string{clean(r.Item.From, 80) + " notices", ""}
		for _, f := range r.Fyi {
			for i, l := range wrap(clean(f.Title, operator.MaxTitleRunes), w-4, 2) {
				prefix := "  - "
				if i > 0 {
					prefix = "    "
				}
				lines = append(lines, prefix+l)
			}
		}
		return lines
	}
	it := r.Item
	var lines []string
	lines = append(lines, wrap(clean(it.Title, operator.MaxTitleRunes), w-1, 3)...)
	if it.Malformed {
		lines = append(lines, "malformed envelope: answer with text (i)")
	}
	flags := fmt.Sprintf("kind %s  type %s  urgency %s", clean(it.Kind, 16), clean(typeLabel(it), 8), clean(it.Urgency, 8))
	if it.Blocking {
		flags += "  BLOCKING"
	}
	lines = append(lines, flags)
	meta := fmt.Sprintf("from %s  age %s", clean(it.From, 60), age(m.Now.Sub(it.CreatedAt)))
	if it.Task != "" {
		meta += "  task " + clean(it.Task, 60)
	}
	lines = append(lines, wrap(meta, w-1, 2)...)
	if it.Expires != "" {
		line := "expires " + clean(it.Expires, 40)
		if b := m.expiryBadge(it); b != "" {
			line += " (" + b + ")"
		}
		if it.Default != "" {
			line += "  sender default " + clean(it.Default, 32)
		}
		lines = append(lines, wrap(line, w-1, 2)...)
	} else if it.Default != "" {
		lines = append(lines, "sender default "+clean(it.Default, 32))
	}
	if it.Artifact != "" {
		lines = append(lines, wrap("artifact "+clean(it.Artifact, 200), w-1, 2)...)
	}
	if it.Detail != "" {
		lines = append(lines, "")
		lines = append(lines, wrap(clean(it.Detail, operator.MaxDetailBytes), w-1, 4)...)
	}
	lines = append(lines, "")
	switch {
	case it.Secret:
		lines = append(lines, wrap("REFUSED: this ask is flagged secret. "+operator.SecretGuidance, w-1, 8)...)
	case isChoiceType(it):
		lines = append(lines, m.optionLines(it, w)...)
	case it.Type == "ack":
		lines = append(lines, "No answer needed. A acknowledges it.")
	default:
		lines = append(lines, "Open response. Press i (or Enter) to type an answer.")
	}
	if n := m.notes[it.ID]; n != "" {
		lines = append(lines, "", "note: "+clean(n, 200))
	}
	return lines
}

func (m *Model) optionLines(it operator.Item, w int) []string {
	var lines []string
	rec := map[string]bool{}
	for _, r := range it.Recommended {
		rec[r] = true
	}
	for i, o := range it.Options {
		box := "  "
		switch {
		case it.Type == "multi":
			box = "[ ]"
			if m.toggles[it.ID][o.Key] {
				box = "[x]"
			}
		case m.picks[it.ID] == o.Key:
			box = "(*)"
		}
		star := ""
		if rec[o.Key] {
			star = "  <- recommended"
		}
		line := fmt.Sprintf(" %s %d  %s  %s%s", box, i+1, clean(o.Key, 12), clean(o.Label, 80), star)
		lines = append(lines, fit(line, w-1))
	}
	switch {
	case it.Type == "multi":
		max := it.Envelope.Max
		if max == 0 {
			max = len(it.Options)
		}
		lines = append(lines, fmt.Sprintf("choose %d to %d; digits toggle, Enter submits", max2(it.Envelope.Min, 1), max))
	case requiresEnter(it):
		lines = append(lines, "approval: pick an option, then Enter confirms")
	default:
		lines = append(lines, "press the option key or its digit to answer")
	}
	return lines
}

func (m *Model) batchBody(w int) []string {
	lines := []string{fmt.Sprintf("Batch accept %d recommended answers", len(m.batch)), "Blocking asks and approvals are never included.", ""}
	for i, in := range m.batch {
		it := m.batchOf[i]
		choice := in.Choice
		if len(in.Choices) > 0 {
			choice = strings.Join(in.Choices, ",")
		}
		lines = append(lines, fit(fmt.Sprintf("  %-8s -> %s", clean(choice, 24), clean(it.Title, 100)), w-1))
	}
	return lines
}

func helpBody() []string {
	return strings.Split(strings.TrimSpace(`
 Operator inbox keys
 j/k, Up/Down  move          Enter  open detail   Esc  back
 1-9 or key    answer confirm/poll with one key (blocking approvals:
               pick, then Enter confirms)
 multi         digits toggle, Enter submits
 i             type an answer (text, provide); Esc cancels
 n             add a note to the next answer
 a             batch accept recommended defaults (never blocking
               asks or approvals), after a review list
 A             acknowledge fyi notices from the selected sender
 d             snooze a non-blocking ask 1h (local, no answer sent)
 x             dismiss an ask: the asker gets a dismissed reply. A
               blocking ask asks for Enter to confirm first
 m             message the selected ask's sender (a note, ask stays
               open); with no ask selected it opens the recipient picker
 M             message anyone: pick a recent sender or active task, or
               type an address. Enter sends, Esc cancels, Ctrl-J or a
               trailing \ adds a newline
 g             group: flat, by sender, by task
 r             refresh now         q  quit         ?  this help`), "\n")
}
