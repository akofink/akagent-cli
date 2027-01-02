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

// fit truncates s to w cells, ending with an ellipsis when cut, and pads to w.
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
	b.WriteString(Ellipsis)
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
		lines[limit-1] = trimR(lines[limit-1]) + Ellipsis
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
	head := []string{m.titleBarFor(w)}
	if s := m.statusLine(); s != "" {
		head = append(head, wrap(s, w, 2)...)
	}
	avail := h - len(head) - 2
	var body []string
	var footer []string
	switch {
	case m.Status == StatusDisabled:
		body = m.disabledBody(w)
		footer = []string{"", "r recheck  q quit"}
	case m.Mode == ModeHelp:
		body = m.helpBody()
		footer = []string{" build " + clean(shortRev(m.Build), 12), "any key returns"}
	case m.Mode == ModePick:
		body = m.pickBody(w, avail)
		footer = []string{m.pickNote(), "j/k PgUp/PgDn move  Enter/1-9 select  / filter  t address  Esc"}
		if m.pickEditing {
			footer[1] = "↑/↓ move  Enter select  Tab stop typing  Esc clear filter"
		}
	case m.Mode == ModeConfirm && m.confirmKind == "send":
		body = m.composeBody(w, avail)
		footer = []string{"nobody is listening; it will not be read. Send it anyway?", "Enter send anyway  any other key returns to your draft"}
	case m.Mode == ModeConfirm:
		body = m.underlay(w, avail)
		footer = []string{"dismiss BLOCKING ask? an agent is waiting; it gets a dismissed reply", "Enter confirm dismiss  any other key cancels"}
		if m.notes[m.confirmID] != "" {
			footer[0] = "dismiss BLOCKING ask? an agent is waiting; it gets a dismissal and your note"
		}
	case m.Mode == ModeInput:
		body = m.underlay(w, avail)
		footer = []string{m.inputLine(w), "Enter send  Esc cancel"}
		switch m.inputKind {
		case "note":
			footer[1] = "Enter save note  Esc cancel"
		case "message":
			body = m.composeBody(w, avail)
			footer[1] = "Enter send  Ctrl-J or trailing \\ newline  Esc cancel"
		case "address":
			body = m.composeBody(w, avail)
			footer[1] = "Enter next  Esc back to the picker"
		}
	case m.Mode == ModeDetail:
		all := m.detailBody(w)
		body, footer = m.scrolled(all, avail), []string{m.scrollContext(all, avail, m.contextLine()), m.detailHint(len(all), avail)}
	case m.Mode == ModeThread:
		all := m.conversationLines(w)
		body = m.scrolled(all, avail)
		keys := "Esc back  j/k PgUp/PgDn scroll  g/G top/bottom  m reply  ? help  q quit"
		if m.waitingMessage() != "" {
			keys = "Esc back  j/k scroll  m reply  C cancel waiting  ? help  q quit"
		}
		footer = []string{m.scrollContext(all, avail, m.threadContext()), keys}
	case m.Mode == ModeThreads:
		body = m.threadsBody(w, avail)
		footer = []string{m.threadsContext(), "j/k move  Enter open  m reply  M new  Esc back  r refresh  ? help"}
	default:
		body = m.listBody(w, avail)
		footer = []string{m.contextLine(), "j/k move  Enter open  d snooze  x dismiss  m message  T threads  ? help"}
		if w >= 112 {
			footer[1] = "j/k move  Enter open  A ack fyi  d snooze  x dismiss  m message  T threads  g group  r refresh  ? help"
		}
		if m.ThreadUnread > 0 && m.Message == "" && footer[0] == "" {
			footer[0] = fmt.Sprintf("%d threads with new messages: T opens the threads view", m.unreadThreads())
		}
	}
	lines := append([]string(nil), head...)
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

// underlay is what stays visible behind a one-line prompt.
func (m *Model) underlay(w, avail int) []string {
	switch m.prevMode {
	case ModeDetail:
		return m.scrolled(m.detailBody(w), avail)
	case ModeThread:
		return m.scrolled(m.conversationLines(w), avail)
	case ModeList:
		return m.listBody(w, avail)
	case ModeThreads:
		return m.threadsBody(w, avail)
	}
	return nil
}

// scrolled returns the window of lines the view currently shows.
func (m *Model) scrolled(all []string, avail int) []string {
	if avail < 1 {
		return nil
	}
	top := m.topFor(len(all), avail)
	end := min(top+avail, len(all))
	return all[top:end]
}

// scrollContext appends the visible line range when the content overflows.
func (m *Model) scrollContext(all []string, avail int, ctx string) string {
	if len(all) <= avail {
		return ctx
	}
	top := m.topFor(len(all), avail)
	rng := fmt.Sprintf("[lines %d-%d of %d]", top+1, min(top+avail, len(all)), len(all))
	if ctx == "" {
		return rng
	}
	return ctx + "  " + rng
}

func (m *Model) detailHint(total, avail int) string {
	if total > avail {
		return "Esc back  j/k PgUp/PgDn scroll  g/G ends  n note  d snooze  x dismiss  m message"
	}
	return "Esc back  j/k next  n note  d snooze  x dismiss  m message  ? help  q quit"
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

// composeBody shows who the message goes to and the draft, wrapped at the pane
// width. In a thread it also shows the end of the conversation above the draft.
func (m *Model) composeBody(w, avail int) []string {
	var lines []string
	if m.inputKind == "address" {
		lines = append(lines, "Send a message to which address?", "")
		lines = append(lines, wrapFull("Format: "+AddressHint+".", w-2)...)
		if m.inputErr != "" {
			lines = append(lines, "", "! "+clean(m.inputErr, 300))
		}
		return lines
	}
	draft := indentLines(wrapFull(strings.ReplaceAll(m.input, "\r", "")+"_", w-2), "  ")
	var info []string
	name := m.nameOf(m.msgTo)
	ask, isAsk := m.itemByID(m.msgReply)
	switch {
	case isAsk && m.msgThread == "":
		info = append(info, preview("Replying to "+name+" about: "+ask.Title, w-1))
	case m.msgReply != "":
		info = append(info, preview("Replying to "+name, w-1))
	default:
		info = append(info, preview("Message to "+name, w-1))
	}
	info = append(info, preview("address "+m.msgTo, w-1))
	info = append(info, m.listenerLines(m.msgTo, w)...)
	if m.msgThread != "" {
		_, existing := m.threadByID(m.msgThread)
		label := "new thread " + m.msgThread
		if existing {
			label = "reply in thread " + m.msgThread
		}
		info = append(info, wrapFull(label+"; sent in an akagent.msg/v1 envelope carrying the thread id", w-1)...)
		info = append(info, fmt.Sprintf("%d of %d bytes", len(m.input), MaxMessageBytes))
	} else {
		if isAsk {
			info = append(info, wrapFull("this note does not answer the ask; the ask stays open until you answer it", w-1)...)
		} else if m.msgReply != "" {
			info = append(info, wrapFull("note on message "+m.msgReply+" (sent with reply-to)", w-1)...)
		}
		info = append(info, fmt.Sprintf("%d of %d bytes; sent as plain text", len(m.input), MaxMessageBytes))
	}
	if m.inputErr != "" {
		info = append(info, "! "+clean(m.inputErr, 300))
	}
	room := avail - len(info) - 1 // one separator line above the draft
	if m.msgThread != "" && m.thr != nil && room > len(draft) {
		convo := m.conversationLines(w)
		keep := room - len(draft)
		if len(convo) > keep {
			convo = convo[len(convo)-keep:]
		}
		lines = append(lines, convo...)
	}
	lines = append(lines, info...)
	lines = append(lines, "draft:")
	if over := len(lines) + len(draft) - avail; over > 0 && over < len(draft) {
		draft = draft[over:] // keep the cursor end visible
	}
	return append(lines, draft...)
}

// listenerLines says whether anything is listening on addr, and when the
// agent may not see a message at once.
func (m *Model) listenerLines(addr string, w int) []string {
	if box, ok := m.mailbox(addr); ok {
		return wrapFull("["+box.Tag+"] "+mailboxMeans(box), w-1)
	}
	if operator.IsRemoteAddress(addr) {
		return wrapFull("[remote] sent over hc, or waits here while that machine is unreachable", w-1)
	}
	l, ok := m.live[addr]
	if at, asked := m.askedAt(addr); !ok && asked {
		return wrapFull("["+TagAsked+"] no registered receiver, but it asked "+age(m.Now.Sub(at))+" ago and should read its inbox", w-1)
	}
	if by, stale := m.staleBy[addr]; !ok && stale {
		return wrapFull("["+TagStale+"] superseded by "+clean(by, 80)+" on the same terminal; nobody reads this inbox (you will confirm)", w-1)
	}
	if !ok {
		return wrapFull("["+TagNoListener+"] nobody is listening; it will not be read (you will confirm)", w-1)
	}
	line := "[" + TagListening + "]"
	if l.CLI != "" {
		line += " " + l.CLI
	}
	if l.Where != "" {
		line += ", " + l.Where
	}
	lines := wrapFull(line, w-1)
	if l.WakeHeld {
		lines = append(lines, wrapFull("agent may not see this until its next turn", w-1)...)
	}
	return lines
}

func (m *Model) pickNote() string {
	_, hidden := m.pickerRows()
	var parts []string
	if hidden.finished > 0 {
		parts = append(parts, fmt.Sprintf("+%d finished tasks", hidden.finished))
	}
	if hidden.same > 0 {
		parts = append(parts, fmt.Sprintf("+%d duplicates", hidden.same))
	}
	if hidden.other > 0 {
		parts = append(parts, fmt.Sprintf("+%d no-listener", hidden.other))
	}
	if hidden.stale > 0 {
		parts = append(parts, fmt.Sprintf("+%d stale", hidden.stale))
	}
	switch {
	case m.pickAll:
		return "Showing all recipients  (A show recent)"
	case len(parts) > 0:
		return strings.Join(parts, ", ") + " hidden  (A show all)"
	default:
		return clean(m.Message, 300)
	}
}

func (m *Model) pickDetail(c Recipient, w, avail int) []string {
	if c.Addr == "" {
		return nil
	}
	detail := append([]string{""}, wrap("address "+c.Addr, w, 7)...)
	if c.Mailbox {
		detail = append(detail, preview(c.Tag+": "+mailboxMeans(c), w-1))
		if stale := m.mailboxAge(c); stale != "" {
			detail = append(detail, preview("state "+stale, w-1))
		}
		return detail
	}
	if c.Tag == TagAsked {
		return append(detail, preview("asked "+age(m.Now.Sub(c.Asked))+" ago: no registered receiver, but it reads its answer from this inbox", w-1))
	}
	if c.Tag == TagStale {
		return append(detail, preview("stale: superseded by "+clean(c.StaleBy, 80)+" on the same terminal; nobody reads this inbox", w-1), "a message will sit unread")
	}
	if c.Tag != TagListening {
		why := c.Why
		if why == "" {
			why = "no registered receiver for this address"
		}
		return append(detail, preview("no listener: "+why, w-1), "a message will sit unread")
	}
	parts := []string{c.CLI}
	if c.Session != "" {
		parts = append(parts, "session "+clean(c.Session, 40))
	}
	if c.Where != "" {
		parts = append(parts, c.Where)
	}
	detail = append(detail, preview("listening: "+strings.Join(nonEmpty(parts), ", "), w-1))
	if c.WakeHeld {
		detail = append(detail, "agent may not see this until its next turn")
	}
	if count := len(c.AlsoRegistered); count > 0 {
		detail = append(detail, "also registered")
		shown := min(count, max(avail-len(detail)-7, 0))
		for _, addr := range c.AlsoRegistered[:shown] {
			detail = append(detail, preview("  "+addr, w-1))
		}
		if shown < count {
			detail = append(detail, fmt.Sprintf("+%d more in operator listeners --format json", count-shown))
		}
	}
	return detail
}

// pickWindow is shared by rendering and numbered selection.
func (m *Model) pickWindow(rows []Recipient, cur, w, avail int) (top, room int) {
	room = max(avail-2-len(m.pickDetail(rows[cur], w, avail)), 1)
	if len(rows) > room {
		room = max(room-1, 1)
	}
	return max(cur-room+1, 0), room
}

// pickBody draws the recipient picker, scrolled to keep the cursor visible.
func (m *Model) pickBody(w, avail int) []string {
	cands, _ := m.pickerRows()
	cur := min(max(m.pickCur, 0), len(cands)-1)
	filter := ""
	if m.pickEditing || m.pickFilter != "" {
		filter = "Filter: " + clean(m.pickFilter, 256)
		if len(cands) == 1 {
			filter += "  (no matching recipients)"
		}
	}
	lines := []string{"Message which recipient?", filter}
	top, listRoom := m.pickWindow(cands, cur, w, avail)
	nameW := 24
	if w >= 110 {
		nameW = 34
	}
	tagW := len("[no listener]")
	for i := top; i < len(cands) && i < top+listRoom; i++ {
		mark := "  "
		if i == cur {
			mark = "> "
		}
		num := "  "
		if i-top < 9 {
			num = fmt.Sprintf("%d ", i-top+1)
		}
		c := cands[i]
		if c.Addr == "" {
			lines = append(lines, mark+"t "+"type an address...")
			continue
		}
		name := c.Name
		if name == "" {
			name = operator.FallbackName(c.Addr)
		}
		var rest []string
		if c.Badge != "" {
			rest = append(rest, c.Badge)
		}
		switch {
		case c.Mailbox:
			rest = append(rest, mailboxMeans(c))
			if stale := m.mailboxAge(c); stale != "" {
				rest = append(rest, "("+stale+")")
			}
		case (c.Tag == TagListening || c.Tag == TagStale) && !c.At.IsZero():
			rest = append(rest, "seen "+age(m.Now.Sub(c.At)))
		case c.Tag == TagAsked && !c.Asked.IsZero():
			rest = append(rest, "asked "+age(m.Now.Sub(c.Asked))+" ago")
		case c.Finished && !c.At.IsZero():
			if c.Badge == "finished" {
				rest = nil
			}
			rest = append(rest, "finished "+age(m.Now.Sub(c.At)))
		}
		if c.Where != "" {
			rest = append(rest, c.Where)
		}
		if c.CLI != "" {
			rest = append(rest, c.CLI)
		}
		restText := strings.Join(rest, " ")
		if restText == "" {
			restText = c.Label
		}
		if restText == "" {
			restText = c.Addr
		}
		tag := "[" + c.Tag + "]"
		room := max(w-1-len(mark+num)-nameW-1-tagW-1, 1)
		lines = append(lines, mark+num+fit(tag, tagW)+" "+fit(preview(name, nameW), nameW)+" "+preview(clean(restText, 120), room))
	}
	var hints []string
	if top > 0 {
		hints = append(hints, fmt.Sprintf("↑ (%d more)", top))
	}
	if below := len(cands) - top - listRoom; below > 0 {
		hints = append(hints, fmt.Sprintf("↓ (%d more)", below))
	}
	if len(hints) > 0 {
		lines = append(lines, strings.Join(hints, "  "))
	}
	return append(lines, m.pickDetail(cands[cur], w, avail)...)
}

// mailboxMeans says what a message to a mailbox in its state does.
func mailboxMeans(c Recipient) string {
	switch c.Tag {
	case operator.StateAwake:
		return "a message reaches it"
	case operator.StateAsleep:
		return "a message starts it"
	case operator.StateOff:
		return "waking is off: a message waits"
	}
	return "a message waits here"
}

// mailboxAge says how old a mailbox's state is when that matters: a watcher
// rewrites it every few minutes, and another machine is asked every minute.
func (m *Model) mailboxAge(c Recipient) string {
	if c.At.IsZero() {
		return ""
	}
	limit := 15 * time.Minute
	if operator.IsRemoteAddress(c.Addr) {
		limit = 5 * time.Minute
	}
	if since := m.Now.Sub(c.At); since > limit {
		return "as of " + age(since) + " ago"
	}
	return ""
}

func nonEmpty(in []string) []string {
	var out []string
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (m *Model) titleBarFor(w int) string {
	open, blocking, fyi, snoozed := m.Counts()
	// Segments in drop order: when the bar is too wide the least important go
	// first. The status segments (STALE, updated) are never dropped.
	type seg struct {
		text string
		keep bool
	}
	head := fmt.Sprintf(" akagent operator @%s", clean(m.Machine, 30))
	var segs []seg
	switch m.Status {
	case StatusDisabled:
		return head + " | DISABLED | " + clock(m.LastRefresh)
	}
	segs = append(segs, seg{fmt.Sprintf("open %d", open), true}, seg{fmt.Sprintf("blocking %d", blocking), true}, seg{fmt.Sprintf("fyi %d", fyi), false})
	if snoozed > 0 {
		segs = append(segs, seg{fmt.Sprintf("snoozed %d", snoozed), false})
	}
	if m.ThreadUnread > 0 {
		segs = append(segs, seg{fmt.Sprintf("unread %d", m.ThreadUnread), true})
	}
	if m.Updated {
		segs = append(segs, seg{"UPDATED: R restarts", true})
	}
	if m.Status == StatusOffline {
		segs = append(segs, seg{"STALE", true})
	}
	clk := clock(m.LastRefresh)
	build := func(withClock bool) string {
		out := head
		for _, sg := range segs {
			out += " | " + sg.text
		}
		if withClock {
			out += " | " + clk
		}
		return out
	}
	title := build(true)
	if textWidth(title) > w {
		title = build(false)
	}
	for textWidth(title) > w {
		dropped := false
		for j := len(segs) - 1; j >= 0; j-- {
			if !segs[j].keep {
				segs = append(segs[:j], segs[j+1:]...)
				dropped = true
				break
			}
		}
		if !dropped {
			break
		}
		title = build(false)
	}
	return title
}

func (m *Model) statusLine() string {
	switch {
	case m.withdrawnID != "" && m.heldAsk() == m.withdrawnID:
		return withdrawnStatus
	case m.Status == StatusOffline:
		return "offline: " + clean(m.Reason, 160)
	case m.Updated:
		return "updated: press R to restart into the new akagent (running build " + clean(shortRev(m.Build), 12) + ")"
	case m.Banner != "":
		return "! " + clean(m.Banner, 200)
	case m.Notice != "":
		return "! " + clean(m.Notice, 200)
	case m.ReadOnly != "":
		return "read-only: dispatched-agent environment (" + clean(m.ReadOnly, 60) + ")"
	case m.Warning != "":
		return "warning: " + clean(m.Warning, 200)
	case m.ThreadWarn != "":
		return "threads: " + clean(m.ThreadWarn, 200)
	}
	return m.deliveryLine()
}

// shortRev abbreviates a build revision.
func shortRev(rev string) string {
	if len(rev) > 8 {
		return rev[:8]
	}
	if rev == "" {
		return "unknown"
	}
	return rev
}

// deliveryLine reports the newest sent message and where the store says it
// stands. It shows for ten minutes after sending and updates on every refresh.
func (m *Model) deliveryLine() string {
	if len(m.sentLog) == 0 || m.Mode == ModeInput || m.Mode == ModePick || m.Mode == ModeConfirm {
		return ""
	}
	e := m.sentLog[0]
	if m.Now.Sub(e.At) > 10*time.Minute {
		return ""
	}
	line := "sent to " + clean(e.Name, 40) + ": " + e.State
	switch e.State {
	case operator.SendSent:
		line = "sent to " + clean(e.Name, 40)
		if e.Note != "" {
			line += "; " + e.Note
		}
	case operator.SendWaiting:
		line = "waiting for " + clean(e.Name, 40) + ": sent when it is reachable (T, open, C cancels)"
	case operator.SendGaveUp, operator.SendCancelled, operator.SendRefused:
		line = "not sent to " + clean(e.Name, 40) + ": " + e.State
	case operator.StateConsumed:
		line += " (the receiver read it " + age(m.Now.Sub(e.StateAt)) + " ago)"
	case operator.StateHandled:
		line += " (acknowledged " + age(m.Now.Sub(e.StateAt)) + " ago)"
	default:
		if e.Note != "" {
			line += "; " + e.Note
		} else if !e.Live {
			line += "; nobody is listening, it will not be read"
		} else if e.Held {
			line += "; agent may not see this until its next turn"
		}
	}
	return line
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
		lines := []string{"", "  No open asks.", "  m to message an agent, T for threads."}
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
	if r.Thread != nil {
		t := r.Thread
		badge := fmt.Sprintf("%d new", t.Unread)
		left := fmt.Sprintf("%s  %-4s %-7s %4s ", mark, "thr", badge, age(m.Now.Sub(t.LastAt)))
		if w < 60 {
			return fit(left, 22) + preview(t.Name.Display+": "+t.LastText, max(w-23, 1))
		}
		return fit(left, 22) + fit(preview(t.Name.Display, 12), 12) + " " + preview(t.LastText, max(w-36, 1))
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
		return fit(left, 22) + fit(preview(m.nameOf(it.From), 12), 12) + " " + fmt.Sprintf("(%d) %s", len(r.Fyi), text)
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
	return fit(left, 22) + fit(preview(m.nameOf(it.From), 12), 12) + " " + title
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
		if r.Thread != nil {
			return "Enter opens the conversation; m replies"
		}
		if len(r.Fyi) > 0 {
			return "A acknowledges all notices from " + clean(m.nameOf(r.Item.From), 40)
		}
		if isFYI(r.Item) && m.notes[r.Item.ID] != "" {
			return "Enter in the detail sends your note; x dismisses with it"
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
		head := m.nameOf(r.Item.From) + " notices"
		if m.nameOf(r.Item.From) != r.Item.From {
			head += " (" + r.Item.From + ")"
		}
		lines := wrapFull(head, w-1)
		lines = append(lines, "")
		for n, f := range r.Fyi {
			for i, l := range wrapFull(f.Title, w-4) {
				prefix := "  - "
				if m.notePick && n < 9 {
					prefix = fmt.Sprintf("  %d ", n+1)
				}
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
	lines = append(lines, wrapFull(it.Title, w-1)...)
	if it.Revision > 0 {
		lines = append(lines, wrapFull(fmt.Sprintf("revision %d  changed: %s", it.Revision, it.Changed), w-1)...)
	}
	if it.Malformed {
		lines = append(lines, "malformed envelope: answer with text (i)")
	}
	flags := fmt.Sprintf("kind %s  type %s  urgency %s", clean(it.Kind, 16), clean(typeLabel(it), 8), clean(it.Urgency, 8))
	if it.Blocking {
		flags += "  BLOCKING"
	}
	lines = append(lines, flags)
	meta := fmt.Sprintf("from %s  age %s", m.nameOf(it.From), age(m.Now.Sub(it.CreatedAt)))
	if it.Task != "" {
		meta += "  task " + it.Task
	}
	lines = append(lines, wrapFull(meta, w-1)...)
	if m.nameOf(it.From) != it.From {
		lines = append(lines, wrapFull("address "+it.From, w-1)...)
	}
	if it.Expires != "" {
		line := "expires " + clean(it.Expires, 40)
		if b := m.expiryBadge(it); b != "" {
			line += " (" + b + ")"
		}
		if it.Default != "" {
			line += "  sender default " + it.Default
		}
		lines = append(lines, wrapFull(line, w-1)...)
	} else if it.Default != "" {
		lines = append(lines, wrapFull("sender default "+it.Default, w-1)...)
	}
	if it.Artifact != "" {
		lines = append(lines, wrapFull("artifact "+it.Artifact, w-1)...)
		for _, p := range operator.Pictures(it.Artifact) {
			lines = append(lines, wrapFull("picture "+p.Name+": "+p.Description+" (not drawn here; open operator web or the Herdr panel)", w-1)...)
		}
	}
	if it.Detail != "" {
		lines = append(lines, "")
		lines = append(lines, wrapFull(it.Detail, w-1)...)
	}
	lines = append(lines, "")
	switch {
	case it.Secret:
		lines = append(lines, wrapFull("REFUSED: this ask is flagged secret. "+operator.SecretGuidance, w-1)...)
	case isChoiceType(it):
		lines = append(lines, m.optionLines(it, w)...)
	case isFYI(it) && m.notes[it.ID] != "":
		lines = append(lines, wrapFull("No answer needed. Enter sends your note; x dismisses with it; A leaves it open.", w-1)...)
	case it.Type == "ack":
		lines = append(lines, "No answer needed. A acknowledges it.")
	case m.notes[it.ID] != "":
		lines = append(lines, wrapFull("Open response. Press i to type an answer; Enter sends your note alone.", w-1)...)
	default:
		lines = append(lines, "Open response. Press i (or Enter) to type an answer.")
	}
	if n := m.notes[it.ID]; n != "" {
		lines = append(lines, "")
		lines = append(lines, wrapFull("note: "+n, w-1)...)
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
		line := fmt.Sprintf(" %s %d  %s  %s%s", box, i+1, o.Key, o.Label, star)
		lines = append(lines, wrapFull(line, w-1)...)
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

func (m *Model) helpBody() []string {
	lines := strings.Split(strings.TrimSpace(`
 Operator inbox keys
 j/k, Up/Down  move          Enter  open detail   Esc  back
 1-9 or key    answer confirm/poll with one key (blocking approvals:
               pick, then Enter confirms); multi: digits toggle, Enter
 i / n         type an answer (text, provide) / note on any ask or notice
 A             acknowledge fyi notices from the selected sender
 d             snooze a non-blocking ask 1h (local, no answer sent)
 x             dismiss an ask: the asker gets a dismissed reply (a
               blocking ask asks for Enter to confirm first)
 m             reply to the selected ask's sender ("Replying to <name>",
               Enter sends; the ask stays open); on a thread, reply in it
 M             picker: [listening] agents first, then recent finished tasks (a
               send to those asks you to confirm). Ctrl-J or a trailing \
               adds a newline
 T             threads view; "N wd" marks asks agents took back
 R             restart into a newer installed akagent (title: UPDATED)
 PgUp/PgDn g/G scroll a long detail or conversation (j/k when long)
 g (list)      group: flat, by sender, by task
 r refresh     q quit        ?  this help`), "\n")
	if route := m.coordinatorRoute; route.Status != "" {
		top := []string{lines[0], " Machine coordinator: " + route.Status}
		if route.Address != "" {
			top = append(top, " "+route.Address)
		}
		lines = append(top, lines[1:]...)
	}
	return lines
}
