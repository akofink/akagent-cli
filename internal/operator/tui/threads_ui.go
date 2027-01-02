package tui

import (
	"fmt"
	"strings"

	"github.com/akofink/akagent-cli/internal/operator"
)

// SetSize tells the model the terminal size so scrolling keys know the page.
func (m *Model) SetSize(w, h int) { m.viewW, m.viewH = max(w, 20), max(h, 6) }

// SetThreads installs the conversation list.
func (m *Model) SetThreads(tl operator.ThreadList) {
	m.Threads, m.ThreadUnread, m.ThreadWarn = tl.Threads, tl.Unread, ""
	if len(tl.Warnings) > 0 {
		m.ThreadWarn = tl.Warnings[0]
	}
	if m.thrCur >= len(m.Threads) {
		m.thrCur = max(len(m.Threads)-1, 0)
	}
}

// SetThreadError records that the conversation list could not be read.
func (m *Model) SetThreadError(reason string) { m.ThreadWarn = reason }

// SetThread installs the open conversation. Unread messages from before the
// view cleared its marker are remembered so they can be flagged as new.
func (m *Model) SetThread(v operator.ThreadView) {
	prev := m.thr
	m.thr = &v
	if prev == nil || prev.Summary.ID != v.Summary.ID {
		m.thrNew, m.thrNewW = v.Summary.Unread, v.Summary.Withdrawn
	} else {
		m.thrNew += v.Summary.Unread
		m.thrNewW += v.Summary.Withdrawn
	}
}

// OpenThreadID is the conversation the operator has open, if any.
func (m *Model) OpenThreadID() string { return m.thrID }

func (m *Model) unreadThreads() int {
	n := 0
	for _, t := range m.Threads {
		if t.Unread > 0 {
			n++
		}
	}
	return n
}

// nameOf returns the readable name of an address, falling back to a short
// stable form derived from the address text.
func (m *Model) nameOf(addr string) string {
	if box, ok := m.mailbox(addr); ok {
		return box.Name
	}
	live, isLive := m.live[addr]
	if isLive && live.Name != "" && (live.NameSource == operator.SourceHCName || live.NameSource == operator.SourceTask) {
		return live.Name
	}
	name := m.recordedName(addr)
	if isLive && live.Name != "" && name == operator.FallbackName(addr) && strings.HasPrefix(name, "agent ") {
		// Only an opaque address text is known: the CLI and session are better.
		return live.Name
	}
	return name
}

func (m *Model) recordedName(addr string) string {
	for _, it := range m.Items {
		if it.From == addr && it.FromName != "" {
			return it.FromName
		}
	}
	for _, t := range m.Threads {
		if t.Peer == addr && t.Name.Display != "" {
			return t.Name.Display
		}
	}
	for _, d := range m.discovered {
		if d.Addr == addr && d.Name != "" {
			return d.Name
		}
	}
	return operator.FallbackName(addr)
}

func (m *Model) threadByID(id string) (operator.ThreadSummary, bool) {
	for _, t := range m.Threads {
		if t.ID == id {
			return t, true
		}
	}
	if m.thr != nil && m.thr.Summary.ID == id {
		return m.thr.Summary, true
	}
	return operator.ThreadSummary{}, false
}

// ---- scrolling ----

func (m *Model) headLines(w int) int {
	n := 1
	if s := m.statusLine(); s != "" {
		n += len(wrap(s, w, 2))
	}
	return n
}

func (m *Model) viewport() (all []string, avail int) {
	w, h := max(m.viewW, 20), max(m.viewH, 6)
	switch m.Mode {
	case ModeThread:
		all = m.conversationLines(w)
	case ModeDetail:
		all = m.detailBody(w)
	}
	return all, h - m.headLines(w) - 2
}

// topFor is the first visible line of a view of total lines in avail rows.
func (m *Model) topFor(total, avail int) int {
	maxTop := max(total-avail, 0)
	if m.stick {
		return maxTop
	}
	return min(max(m.scroll, 0), maxTop)
}

// scrollKey applies a scrolling key to the detail or conversation view and
// reports whether it was one. In the ask detail j/k and the arrows scroll only
// while the text overflows the pane; otherwise they keep moving to the next
// ask. Paging, g/G, Home and End always scroll.
func (m *Model) scrollKey(k Key) bool {
	all, avail := m.viewport()
	total := len(all)
	maxTop := max(total-avail, 0)
	cur := m.topFor(total, avail)
	step := max(avail-1, 1)
	next := cur
	line := k.Special == KeyDown || k.Special == KeyUp || k.Rune == 'j' || k.Rune == 'k'
	switch {
	case k.Special == KeyDown || (k.Special == "" && k.Rune == 'j'):
		next = cur + 1
	case k.Special == KeyUp || (k.Special == "" && k.Rune == 'k'):
		next = cur - 1
	case k.Special == KeyPgDn || (k.Special == "" && k.Rune == ' '):
		next = cur + step
	case k.Special == KeyPgUp || (k.Special == "" && k.Rune == 'b'):
		next = cur - step
	case k.Special == KeyHome || (k.Special == "" && k.Rune == 'g'):
		next = 0
	case k.Special == KeyEnd || (k.Special == "" && k.Rune == 'G'):
		next = maxTop
	default:
		return false
	}
	if line && m.Mode == ModeDetail && total <= avail {
		return false
	}
	next = min(max(next, 0), maxTop)
	m.scroll = next
	m.stick = m.Mode == ModeThread && next >= maxTop
	return true
}

func (m *Model) resetScroll() { m.scroll, m.stick = 0, false }

// ---- conversation rendering ----

func (m *Model) threadContext() string {
	if m.Message != "" {
		return clean(m.Message, 300)
	}
	return ""
}

func (m *Model) threadsContext() string {
	if m.Message != "" {
		return clean(m.Message, 300)
	}
	if len(m.Threads) == 0 {
		return ""
	}
	t := m.Threads[min(max(m.thrCur, 0), len(m.Threads)-1)]
	return "address " + clean(t.Peer, 100)
}

// conversationLines renders the open conversation, oldest first.
func (m *Model) conversationLines(w int) []string {
	if m.thr == nil {
		return []string{"", "  Loading the conversation..."}
	}
	v := m.thr
	sum := v.Summary
	var lines []string
	lines = append(lines, wrapFull(sum.Name.Full, w-1)...)
	if m.details {
		meta := "address " + sum.Peer + "  thread " + sum.ID
		if sum.Task != "" {
			meta += "  task " + sum.Task
		}
		lines = append(lines, wrapFull(meta, w-1)...)
		lines = append(lines, wrapFull(sourceNote(sum.Name.Source), w-1)...)
	}
	if v.Truncated > 0 {
		lines = append(lines, fmt.Sprintf("(%d older messages not shown)", v.Truncated))
	}
	// The newest thrNew incoming messages are flagged as new.
	newFrom := len(v.Messages)
	for i, seen := len(v.Messages)-1, 0; i >= 0 && seen < m.thrNew; i-- {
		if v.Messages[i].Dir == "in" && v.Messages[i].Sys == "" {
			newFrom = i
			seen++
		}
	}
	newSysFrom := len(v.Messages)
	for i, seen := len(v.Messages)-1, 0; i >= 0 && seen < m.thrNewW; i-- {
		if v.Messages[i].Sys != "" {
			newSysFrom = i
			seen++
		}
	}
	for i, msg := range v.Messages {
		lines = append(lines, "")
		if msg.Sys != "" {
			note := fmt.Sprintf("-- %s  %s ago", operator.Neutralize(msg.Text, 400), age(m.Now.Sub(msg.At)))
			if i >= newSysFrom {
				note += "  [new]"
			}
			lines = append(lines, wrapFull(note, w-1)...)
			continue
		}
		who := "you"
		if msg.Dir == "in" {
			who = sum.Name.Display
		}
		head := fmt.Sprintf("%s  %s ago", operator.Neutralize(who, 60), age(m.Now.Sub(msg.At)))
		if msg.Dir == "in" && i >= newFrom {
			head += "  [new]"
		}
		switch msg.State {
		case operator.SendWaiting:
			head += "  [waiting for its machine]"
		case operator.SendGaveUp, operator.SendCancelled, operator.SendRefused:
			head += "  [not sent: " + msg.State + "]"
		}
		lines = append(lines, wrapFull(head, w-1)...)
		lines = append(lines, indentLines(wrapFull(msg.Text, w-3), "  ")...)
	}
	if len(v.Messages) == 0 {
		lines = append(lines, "", "  No messages yet. m starts the conversation.")
	}
	return lines
}

// ---- threads list ----

func (m *Model) threadsBody(w, avail int) []string {
	lines := []string{fmt.Sprintf("Threads: %d, unread messages: %d", len(m.Threads), m.ThreadUnread), ""}
	if len(m.Threads) == 0 {
		lines = append(lines, "  No conversations yet.", "  M starts one: pick an agent or task, then type a message.")
		return append(lines, indentLines(wrapFull("A reply from an agent to the operator inbox, plain text or akagent.msg/v1, appears here.", w-4), "  ")...)
	}
	cur := min(max(m.thrCur, 0), len(m.Threads)-1)
	room := max(avail-len(lines), 1)
	top := 0
	if cur >= room {
		top = cur - room + 1
	}
	for i := top; i < len(m.Threads) && len(lines) < avail; i++ {
		lines = append(lines, m.threadLine(m.Threads[i], i == cur, w))
	}
	return lines
}

func (m *Model) threadLine(t operator.ThreadSummary, selected bool, w int) string {
	mark := "  "
	if selected {
		mark = "> "
	}
	badge := ""
	switch {
	case t.Unread > 0:
		badge = fmt.Sprintf("%d new", t.Unread)
	case t.Withdrawn > 0:
		badge = fmt.Sprintf("%d wd", t.Withdrawn)
	}
	nameW := 18
	if w >= 110 {
		nameW = 30
	}
	ag := age(m.Now.Sub(t.LastAt))
	left := mark + fit(badge, 6) + " " + fit(preview(t.Name.Display, nameW), nameW) + " "
	text := t.LastText
	if t.LastDir == "out" {
		text = "you: " + text
	}
	room := w - 1 - textWidth(left) - 1 - len(ag)
	return left + fit(preview(text, max(room, 1)), max(room, 1)) + " " + ag
}

// ---- keys ----

func (m *Model) keyThreads(k Key) {
	n := len(m.Threads)
	cur := min(max(m.thrCur, 0), max(n-1, 0))
	switch {
	case k.Special == KeyDown || k.Rune == 'j':
		m.thrCur = min(cur+1, max(n-1, 0))
	case k.Special == KeyUp || k.Rune == 'k':
		m.thrCur = max(cur-1, 0)
	case k.Special == KeyEnter || k.Special == KeyRight || k.Rune == 'l':
		if n > 0 {
			m.openThread(m.Threads[cur].ID)
		}
	case k.Special == KeyEsc || k.Rune == 'T' || k.Special == KeyLeft || k.Rune == 'h' || k.Special == KeyBackspace:
		m.Mode = ModeList
	case k.Rune == 'm':
		if m.refuse() {
			return
		}
		if n > 0 {
			m.replyInThread(m.Threads[cur])
		} else {
			m.Message = "no thread selected; M starts one"
		}
	case k.Rune == 'M':
		m.message(row{}, false, true)
	case k.Rune == 'q':
		m.quit()
	case k.Rune == 'R':
		m.restart()
	case k.Rune == 'r':
		m.emit(Effect{Kind: EffRefresh})
		m.Message = "refreshing"
	case k.Rune == '?':
		m.prevMode, m.Mode = ModeThreads, ModeHelp
	}
}

func (m *Model) keyThread(k Key) {
	if m.scrollKey(k) {
		return
	}
	switch {
	case k.Special == KeyEsc || k.Special == KeyLeft || k.Rune == 'h' || k.Special == KeyBackspace:
		m.Mode, m.thrID, m.thr, m.thrNew = m.thrBack, "", nil, 0
		m.resetScroll()
		m.emit(Effect{Kind: EffRefresh})
	case k.Rune == 'm':
		if m.refuse() {
			return
		}
		if sum, ok := m.threadByID(m.thrID); ok {
			m.replyInThread(sum)
		}
	case k.Rune == 'M':
		m.message(row{}, false, true)
	case k.Rune == 'i' || k.Special == "ctrl-o":
		m.details = !m.details
	case k.Rune == 'C':
		if id := m.waitingMessage(); id != "" && !m.refuse() {
			m.emit(Effect{Kind: EffCancel, ID: id})
		}
	case k.Rune == 'q':
		m.quit()
	case k.Rune == 'r':
		m.emit(Effect{Kind: EffRefresh})
	case k.Rune == '?':
		m.prevMode, m.Mode = ModeThread, ModeHelp
	}
}

// waitingMessage is the newest message of the open thread that still waits for
// its machine.
func (m *Model) waitingMessage() string {
	if m.thr == nil || m.thr.Summary.ID != m.thrID {
		return ""
	}
	for i := len(m.thr.Messages) - 1; i >= 0; i-- {
		if m.thr.Messages[i].State == operator.SendWaiting {
			return m.thr.Messages[i].ID
		}
	}
	return ""
}

func (m *Model) toggleThreads() {
	m.Mode = ModeThreads
	m.thrCur = min(max(m.thrCur, 0), max(len(m.Threads)-1, 0))
}

func (m *Model) openThread(id string) {
	back := m.Mode
	if back != ModeThreads {
		back = ModeList
	}
	m.thrBack, m.Mode, m.thrID = back, ModeThread, id
	if m.thr != nil && m.thr.Summary.ID != id {
		m.thr = nil
	}
	m.stick, m.scroll = true, 0
	m.emit(Effect{Kind: EffThreadOpen, ID: id})
}

// replyInThread starts a message inside an existing conversation. The reply
// is addressed to the thread's counterparty and, when the last message came
// from them, carries reply-to of that message.
func (m *Model) replyInThread(sum operator.ThreadSummary) {
	if !operator.ValidAddress(sum.Peer) {
		m.Message = "this thread has no valid address to reply to"
		return
	}
	replyTo := ""
	if m.thr != nil && m.thr.Summary.ID == sum.ID {
		for i := len(m.thr.Messages) - 1; i >= 0; i-- {
			if m.thr.Messages[i].Dir == "in" {
				replyTo = m.thr.Messages[i].ID
				break
			}
		}
	}
	m.beginMessage(sum.Peer, replyTo)
	m.msgThread, m.msgTask = sum.ID, sum.Task
}

// startThreadTo begins a thread with addr: the latest existing thread whose
// counterparty is addr, else a new thread keyed by the address.
func (m *Model) startThreadTo(addr string) {
	for _, t := range m.Threads {
		if t.Peer == addr {
			m.beginMessage(addr, "")
			m.msgThread, m.msgTask = t.ID, t.Task
			m.picked = true
			return
		}
	}
	m.beginMessage(addr, "")
	m.msgThread = addr
	m.picked = true
	if id, ok := strings.CutPrefix(addr, "task:"); ok {
		m.msgTask = id
	}
}

// sourceNote explains where a displayed name came from.
func sourceNote(source string) string {
	switch source {
	case operator.SourceMailbox:
		return "name: permanent mailbox"
	case operator.SourceHCName:
		return "name: hc terminal name (as herdr-app shows it)"
	case operator.SourceTask:
		return "name: task record title"
	case operator.SourceSender:
		return "name: supplied by the sender"
	case operator.SourceClaimedTask:
		return "name: title of the task the sender named"
	}
	return "name: derived from the address (no record names it)"
}
