// Package tui is the interactive terminal view of the operator inbox. The
// model and renderer are pure: HandleKey changes state and queues effects,
// Render is a function of (state, size), and only Session and the terminal
// driver touch the message store or the terminal.
package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
)

// Status is the data-source state shown on screen.
type Status int

const (
	StatusLoading Status = iota
	StatusOnline
	StatusOffline
	StatusDisabled
)

// Mode is the active screen.
type Mode int

const (
	ModeList Mode = iota
	ModeDetail
	ModeInput
	ModeHelp
	ModePick
	ModeConfirm
	ModeThreads // the list of conversations
	ModeThread  // one conversation, newest message at the bottom
)

// Group is how the list is arranged.
type Group int

const (
	GroupFlat Group = iota
	GroupSender
	GroupTask
)

func (g Group) String() string {
	return [...]string{"flat", "by sender", "by task"}[g]
}

// ExpiringSoon is the window in which an ask is badged.
const ExpiringSoon = 10 * time.Minute

// SnoozeFor is how long `d` hides a non-blocking ask.
const SnoozeFor = time.Hour

// EffectKind names a side effect the model asks its driver to perform.
type EffectKind int

const (
	EffAnswer EffectKind = iota + 1
	EffAckFYI
	EffDismiss
	EffRefresh
	EffQuit
	// EffCancel withdraws the message ID that still waits for its machine.
	EffCancel
	EffSend
	EffDiscover
	EffThreadOpen // load a conversation and clear its unread marker
	EffRestart    // re-exec the updated akagent binary
)

// MaxMessageBytes is the compose limit, the message store text limit.
const MaxMessageBytes = operator.MaxSendTextBytes

// Recipient is one entry of the message recipient picker. An empty Addr is the
// "type an address" entry.
type Recipient struct {
	Addr  string
	Label string
	Name  string // readable name; empty shows the address
	Badge string // status badge such as active, waiting, finished 3h
	// Tag is "listening" when a live receiver is registered on Addr, else
	// "no listener". Empty means unknown and is resolved from what the model
	// has seen listening.
	Tag        string
	CLI        string // Claude Code, Codex, Pi
	NameSource string // task, hc, tab, or cli
	Where      string // terminal or tab, when known
	At         time.Time
	// Wake is the receiver's wake state; WakeHeld is true when a message may
	// wait until the agent's next turn.
	Wake           string
	WakeHeld       bool
	Why            string
	Session        string
	Finished       bool
	AlsoRegistered []string
	// Stale is a superseded registration; StaleBy is the surviving address.
	Stale   bool
	StaleBy string
	// Asked is when a task:<id> address last wrote to the operator.
	Asked time.Time
	// Mailbox is a permanent mailbox on Machine; Tag is its state.
	Mailbox bool
	Machine string
	// Hidden is a second row for a listed agent, a request record, or a
	// finished task nobody reads. Show-all lists it.
	Hidden bool
}

// Recipient tags.
const (
	TagListening  = "listening"
	TagNoListener = "no listener"
	// TagAsked is a task:<id> address with no registered receiver that wrote
	// to the operator within operator.AskedWindow.
	TagAsked = "asked"
	// TagStale is a superseded registration, shown only with show-all.
	TagStale = "stale"
)

// AddressHint explains the address format in the typed-address prompt.
const AddressHint = "letters, digits and . _ : @ + - only, up to 128 characters, for example task:my-task"

// Effect is one requested side effect.
type Effect struct {
	Kind   EffectKind
	Answer operator.AnswerInput
	// Revision is the ask revision on screen when a dismiss was requested.
	Revision uint64
	// Displayed maps the notices on screen to their revisions when an ack of
	// all notices from one sender was requested.
	Displayed map[string]uint64
	// Noted counts the notices that ack leaves open for their saved note.
	Noted int
	// Note goes with a dismissal.
	Note    string
	Sender  string
	ID      string
	Summary string
	Send    operator.SendInput
}

// sentEntry is a message the operator sent this session and where it stands.
type sentEntry struct {
	ID      string
	To      string
	Name    string
	Live    bool // a receiver was listening when it was sent
	Held    bool // its wake was not armed
	At      time.Time
	State   string
	StateAt time.Time
	// Note says what a mailbox that is not awake does with the message.
	Note string
}

type row struct {
	Header bool
	Text   string
	Key    string
	Item   operator.Item
	Fyi    []operator.Item
	Thread *operator.ThreadSummary
}

func (r row) selectable() bool { return !r.Header }

// Model is the whole UI state.
type Model struct {
	Machine     string
	Refresh     time.Duration
	Status      Status
	Reason      string
	Now         time.Time
	LastRefresh time.Time
	Items       []operator.Item
	Banner      string
	Notice      string
	Warning     string
	ReadOnly    string // non-empty: why answering is refused (agent environment)

	Mode    Mode
	Group   Group
	Message string

	selKey    string
	curIdx    int
	detailKey string
	snoozed   map[string]time.Time
	picks     map[string]string
	toggles   map[string]map[string]bool
	notes     map[string]string
	noteRevs  map[string]uint64 // the ask revision each note was written on
	// notePick is set while the next digit picks which notice to note.
	notePick bool

	prevMode      Mode
	inputKind     string // "text" or "note"
	inputID       string
	inputRevision uint64
	input         string

	// Compose and picker state.
	discovered []Recipient
	// asked is when each task:<id> address last wrote to the operator, from discovery.
	asked       map[string]time.Time
	sent        []string // recipients messaged this session, newest first
	pickCur     int
	pickAll     bool
	staleBy     map[string]string // stale address to the surviving one
	pickFilter  string
	pickEditing bool
	pickBack    Mode
	msgTo       string
	msgReply    string
	draft       string
	inputErr    string
	confirmID   string
	// confirmRevision is the revision of confirmID when its confirm opened.
	confirmRevision uint64

	// Threads and the open conversation.
	Threads      []operator.ThreadSummary
	ThreadUnread int
	ThreadWarn   string
	thr          *operator.ThreadView
	thrID        string
	thrBack      Mode
	thrCur       int
	thrNew       int
	msgThread    string // non-empty: the compose is a message in this thread
	msgTask      string
	composeBack  Mode
	picked       bool // the open compose started from the picker

	// Live receivers by address, refreshed each poll.
	live map[string]Recipient
	// confirmKind is "send" for the no-listener confirm; empty is a dismiss.
	confirmKind string
	pendingSend operator.SendInput
	sentLog     []sentEntry
	thrNewW     int
	// withdrawnID is a withdrawn ask kept on screen while the operator is on it.
	withdrawnID string

	// Build is the build revision the TUI started with. Updated is set when the
	// installed binary on disk changed since start; Restart is set when the
	// operator asked to re-exec it.
	Build string

	coordinatorRoute CoordinatorRoute
	Updated          bool
	Restart          bool

	// Scrolling of the detail and conversation views.
	scroll int
	stick  bool // conversation follows its newest message
	viewW  int
	viewH  int

	Effects []Effect
	Quit    bool
}

// New returns a model with a fixed refresh interval.
func New(machine string, refresh time.Duration) *Model {
	return &Model{Machine: machine, Refresh: refresh, viewW: 80, viewH: 24, snoozed: map[string]time.Time{}, picks: map[string]string{}, toggles: map[string]map[string]bool{}, notes: map[string]string{}, noteRevs: map[string]uint64{}}
}

// SetData installs a good listing.
func (m *Model) SetData(res operator.ListResult, now time.Time) {
	m.Status, m.Reason = StatusOnline, ""
	m.Now, m.LastRefresh = now, now
	old := make(map[string]uint64, len(m.Items))
	for _, it := range m.Items {
		old[it.ID] = it.Revision
	}
	for _, it := range res.Items {
		if revision, ok := old[it.ID]; ok && revision != it.Revision {
			changed := "ask changed; review its latest revision"
			if m.notes[it.ID] != "" {
				changed = "ask changed; your note was cleared; review its latest revision"
				delete(m.notes, it.ID)
				m.followNotice(it)
			}
			delete(m.picks, it.ID)
			delete(m.toggles, it.ID)
			delete(m.snoozed, it.ID)
			if m.Mode == ModeConfirm && m.confirmKind == "" && m.confirmID == it.ID {
				m.Mode = m.prevMode
				m.confirmID = ""
			}
			m.Message = changed
		}
	}
	m.Items = res.Items
	m.Banner, m.Notice = res.Banner, res.Notice
	m.Warning = ""
	if len(res.Warnings) > 0 {
		m.Warning = res.Warnings[0]
	}
	m.pruneLocal()
}

// SetOffline marks the last good data stale and keeps it.
func (m *Model) SetOffline(reason string, now time.Time) {
	m.Status, m.Reason, m.Now = StatusOffline, reason, now
}

// SetDisabled shows the kill-switch screen. Held data is dropped so nothing
// from the store stays on screen.
func (m *Model) SetDisabled(reason string, now time.Time) {
	m.Status, m.Reason, m.Now = StatusDisabled, reason, now
	m.Items, m.Banner, m.Notice, m.Warning = nil, "", "", ""
	m.Mode = ModeList
	m.input, m.draft, m.inputErr, m.msgTo, m.msgReply, m.confirmID = "", "", "", "", "", ""
	m.discovered, m.live, m.asked, m.sentLog, m.confirmKind = nil, nil, nil, nil, ""
	m.withdrawnID = ""
	m.Threads, m.ThreadUnread, m.ThreadWarn, m.thr, m.thrID, m.msgThread, m.msgTask = nil, 0, "", nil, "", "", ""
}

func (m *Model) pruneLocal() {
	live := map[string]bool{}
	for _, it := range m.Items {
		live[it.ID] = true
	}
	for id := range m.picks {
		if !live[id] {
			delete(m.picks, id)
		}
	}
	for id := range m.toggles {
		if !live[id] {
			delete(m.toggles, id)
		}
	}
	for id := range m.notes {
		if !live[id] {
			delete(m.notes, id)
			m.Message = "an ask with your saved note is no longer open; the note was not sent"
		}
	}
	for id := range m.snoozed {
		if !live[id] {
			delete(m.snoozed, id)
		}
	}
}

func isFYI(it operator.Item) bool { return !it.Malformed && it.Type == "ack" }

// followNotice keeps the cursor and the detail on a notice that moved between
// the collapsed notices and a row of its own, as its note was saved or cleared.
func (m *Model) followNotice(it operator.Item) {
	if !isFYI(it) {
		return
	}
	group := "fyi:" + it.From
	from, to := group, it.ID
	if m.notes[it.ID] == "" {
		from, to = it.ID, group
	}
	if m.selKey == from {
		m.selKey = to
	}
	if m.detailKey == from {
		m.detailKey = to
		m.resetScroll()
	}
}

func (m *Model) hidden(it operator.Item) bool {
	until, ok := m.snoozed[it.ID]
	return ok && until.After(m.Now)
}

// Visible returns the ranked items not currently snoozed.
func (m *Model) Visible() []operator.Item {
	var out []operator.Item
	for _, it := range m.Items {
		if !m.hidden(it) && !m.gone(it.ID) {
			out = append(out, it)
		}
	}
	return out
}

// Counts returns open, blocking, fyi and snoozed totals for the title bar.
func (m *Model) Counts() (open, blocking, fyi, snoozed int) {
	for _, it := range m.Items {
		if it.ID == m.withdrawnID {
			continue
		}
		if m.hidden(it) {
			snoozed++
			continue
		}
		open++
		if it.Blocking {
			blocking++
		}
		if isFYI(it) {
			fyi++
		}
	}
	return
}

func (m *Model) rows() []row {
	var asks, fyis []operator.Item
	for _, it := range m.Visible() {
		// A notice with a saved note has a row of its own until it is sent.
		if isFYI(it) && m.notes[it.ID] == "" {
			fyis = append(fyis, it)
		} else {
			asks = append(asks, it)
		}
	}
	var rows []row
	switch m.Group {
	case GroupSender, GroupTask:
		keyOf := func(it operator.Item) string {
			if m.Group == GroupSender {
				return it.From
			}
			if it.Task == "" {
				return "(no task)"
			}
			return it.Task
		}
		var order []string
		groups := map[string][]operator.Item{}
		for _, it := range asks {
			k := keyOf(it)
			if _, ok := groups[k]; !ok {
				order = append(order, k)
			}
			groups[k] = append(groups[k], it)
		}
		for _, k := range order {
			blocking := 0
			for _, it := range groups[k] {
				if it.Blocking {
					blocking++
				}
			}
			rows = append(rows, row{Header: true, Text: fmt.Sprintf("%s  (%d open, %d blocking)", k, len(groups[k]), blocking), Key: "h:" + k})
			for _, it := range groups[k] {
				rows = append(rows, row{Key: it.ID, Item: it})
			}
		}
	default:
		for _, it := range asks {
			rows = append(rows, row{Key: it.ID, Item: it})
		}
	}
	var order []string
	bySender := map[string][]operator.Item{}
	for _, it := range fyis {
		if _, ok := bySender[it.From]; !ok {
			order = append(order, it.From)
		}
		bySender[it.From] = append(bySender[it.From], it)
	}
	sort.SliceStable(order, func(i, j int) bool { return bySender[order[i]][0].CreatedAt.Before(bySender[order[j]][0].CreatedAt) })
	for _, s := range order {
		rows = append(rows, row{Key: "fyi:" + s, Item: bySender[s][0], Fyi: bySender[s]})
	}
	for i := range m.Threads {
		if t := m.Threads[i]; t.Unread > 0 {
			rows = append(rows, row{Key: "th:" + t.ID, Thread: &m.Threads[i]})
		}
	}
	return rows
}

// resolve returns the rows and the effective cursor index (-1 when empty).
func (m *Model) resolve() ([]row, int) {
	rows := m.rows()
	cur := -1
	for i, r := range rows {
		if r.selectable() && r.Key == m.selKey {
			cur = i
			break
		}
	}
	if cur < 0 {
		for i := min(max(m.curIdx, 0), len(rows)-1); i >= 0 && i < len(rows); i++ {
			if rows[i].selectable() {
				cur = i
				break
			}
		}
	}
	if cur < 0 {
		for i := len(rows) - 1; i >= 0; i-- {
			if rows[i].selectable() {
				cur = i
				break
			}
		}
	}
	return rows, cur
}

func (m *Model) commit(rows []row, cur int) {
	if cur >= 0 && cur < len(rows) {
		m.curIdx, m.selKey = cur, rows[cur].Key
	}
}

func (m *Model) selected() (row, bool) {
	rows, cur := m.resolve()
	if cur < 0 {
		return row{}, false
	}
	return rows[cur], true
}

func (m *Model) move(delta int) {
	rows, cur := m.resolve()
	if cur < 0 {
		return
	}
	for i := cur + delta; i >= 0 && i < len(rows); i += delta {
		if rows[i].selectable() {
			cur = i
			break
		}
	}
	m.commit(rows, cur)
}

func (m *Model) emit(e Effect) { m.Effects = append(m.Effects, e) }

// TakeEffects returns and clears the queued effects.
func (m *Model) TakeEffects() []Effect {
	out := m.Effects
	m.Effects = nil
	return out
}

// Done records the outcome of an effect and clears local state for closed asks.
func (m *Model) Done(message string, closed ...string) {
	m.Message = message
	for _, id := range closed {
		delete(m.picks, id)
		delete(m.toggles, id)
		delete(m.notes, id)
	}
	if m.Mode == ModeDetail {
		m.Mode = ModeList
	}
}

func (m *Model) refuse() bool {
	if m.ReadOnly != "" {
		m.Message = "refused: dispatched-agent environment (" + m.ReadOnly + "); only the operator answers. Run from an operator shell"
		return true
	}
	return false
}

func requiresEnter(it operator.Item) bool { return it.Blocking && it.Kind == "approval" }

// optionIndex maps a digit or option key to an option index, -1 for none and -2 for an out-of-range digit.
func optionIndex(it operator.Item, k Key) int {
	if k.Special != "" {
		return -1
	}
	if k.Rune >= '1' && k.Rune <= '9' {
		if n := int(k.Rune - '0'); n <= len(it.Options) {
			return n - 1
		}
		return -2
	}
	for i, o := range it.Options {
		if len(o.Key) > 0 && o.Key == string(k.Rune) {
			return i
		}
	}
	return -1
}

func isChoiceType(it operator.Item) bool {
	return !it.Malformed && (it.Type == "confirm" || it.Type == "poll" || it.Type == "multi")
}

func isTextType(it operator.Item) bool {
	return it.Malformed || it.Type == "text" || it.Type == "provide"
}

// HandleKey applies one key press.
func (m *Model) HandleKey(k Key) {
	if k.Special == KeyCtrlC {
		m.Quit = true
		m.emit(Effect{Kind: EffQuit})
		return
	}
	m.Message = ""
	if k.Special == KeyCtrlJ && !(m.Mode == ModeInput && m.inputKind == "message") {
		k = Named(KeyEnter)
	}
	if m.Status == StatusDisabled {
		if k.Rune == 'q' {
			m.Quit = true
			m.emit(Effect{Kind: EffQuit})
		} else if k.Rune == 'r' {
			m.emit(Effect{Kind: EffRefresh})
		}
		return
	}
	switch m.Mode {
	case ModeInput:
		m.keyInput(k)
	case ModePick:
		m.keyPick(k)
	case ModeConfirm:
		m.keyConfirm(k)
	case ModeHelp:
		m.Mode = m.prevMode
	case ModeDetail:
		m.keyDetail(k)
	case ModeThreads:
		m.keyThreads(k)
	case ModeThread:
		m.keyThread(k)
	default:
		m.keyList(k)
	}
}

func (m *Model) quit() {
	m.Quit = true
	m.emit(Effect{Kind: EffQuit})
}

func (m *Model) keyList(k Key) {
	row, have := m.selected()
	if have && row.Thread != nil {
		if m.keyThreadRow(row, k) {
			return
		}
	}
	if k.Special == "" && k.Rune >= '1' && k.Rune <= '9' && have && !row.Header {
		m.digitOnList(row, k)
		return
	}
	switch {
	case k.Special == KeyDown || k.Rune == 'j':
		m.move(1)
	case k.Special == KeyUp || k.Rune == 'k':
		m.move(-1)
	case k.Special == KeyEnter || k.Special == KeyRight || k.Rune == 'l':
		if have {
			m.openDetail(row)
		}
	case k.Rune == 'q':
		m.quit()
	case k.Rune == 'T':
		m.toggleThreads()
	case k.Rune == 'R':
		m.restart()
	case k.Rune == 'r':
		m.emit(Effect{Kind: EffRefresh})
		m.Message = "refreshing"
	case k.Rune == '?':
		m.prevMode, m.Mode = ModeList, ModeHelp
	case k.Rune == 'g':
		m.Group = (m.Group + 1) % 3
		m.Message = "grouping: " + m.Group.String()
	case k.Rune == 'A':
		m.ackSender(row, have)
	case k.Rune == 'd':
		m.snooze(row, have)
	case k.Rune == 'x':
		m.dismiss(row, have)
	case k.Rune == 'm':
		m.message(row, have, false)
	case k.Rune == 'M':
		m.message(row, have, true)
	case k.Rune == 'i':
		if have && !row.Header && len(row.Fyi) == 0 && isTextType(row.Item) {
			m.startInput("text", row.Item.ID)
		} else if have {
			m.Message = "i answers text and provide asks"
		}
	case k.Rune == 'n' || k.Rune == 'N':
		if have && !row.Header {
			m.note(row)
		}
	}
}

// note opens the note prompt for the row. Of several collapsed notices the
// operator picks one by its number in the detail.
func (m *Model) note(r row) {
	switch {
	case len(r.Fyi) == 0:
		m.startInput("note", r.Item.ID)
	case len(r.Fyi) == 1:
		m.startInput("note", r.Fyi[0].ID)
	default:
		if m.Mode != ModeDetail {
			m.openDetail(r)
		}
		m.notePick = true
		m.Message = fmt.Sprintf("press 1-%d to pick the notice to note", min(len(r.Fyi), 9))
	}
}

// keyThreadRow handles keys on a thread row of the main list. It reports
// whether the key was consumed; navigation and global keys fall through.
func (m *Model) keyThreadRow(r row, k Key) bool {
	switch {
	case k.Special == KeyEnter || k.Special == KeyRight || k.Rune == 'l':
		m.openThread(r.Thread.ID)
	case k.Rune == 'm':
		if !m.refuse() {
			m.replyInThread(*r.Thread)
		}
	case k.Rune == 'A' || k.Rune == 'd' || k.Rune == 'x' || k.Rune == 'i' || k.Rune == 'n' || k.Rune == 'N' || (k.Special == "" && k.Rune >= '1' && k.Rune <= '9'):
		m.Message = "that is a conversation: Enter opens it, m replies"
	default:
		return false
	}
	return true
}

func (m *Model) openDetail(r row) {
	if r.Header {
		return
	}
	m.detailKey, m.Mode, m.notePick = r.Key, ModeDetail, false
	m.resetScroll()
}

func (m *Model) digitOnList(r row, k Key) {
	if len(r.Fyi) > 0 {
		m.Message = "notices need no answer; A acknowledges them"
		return
	}
	it := r.Item
	switch {
	case isChoiceType(it) && (it.Type == "multi" || requiresEnter(it)):
		m.detailKey, m.Mode = r.Key, ModeDetail
		m.resetScroll()
		m.choose(it, k)
	case isChoiceType(it):
		m.choose(it, k)
	default:
		m.openDetail(r)
	}
}

func (m *Model) detailRow() (row, bool) {
	rows, _ := m.resolve()
	for _, r := range rows {
		if r.selectable() && r.Key == m.detailKey {
			return r, true
		}
	}
	return row{}, false
}

func (m *Model) keyDetail(k Key) {
	r, ok := m.detailRow()
	if !ok {
		m.Mode = ModeList
		m.Message = "that ask is no longer open"
		return
	}
	// Keep the list cursor on what the operator is viewing.
	rows, _ := m.resolve()
	for i, rr := range rows {
		if rr.Key == r.Key {
			m.commit(rows, i)
		}
	}
	it := r.Item
	picking := m.notePick
	m.notePick = false
	if n := int(k.Rune - '1'); picking && k.Special == "" && n >= 0 && n < min(len(r.Fyi), 9) {
		m.startInput("note", r.Fyi[n].ID)
		return
	}
	if len(r.Fyi) == 0 && isChoiceType(it) {
		if idx := optionIndex(it, k); idx != -1 {
			m.choose(it, k)
			return
		}
	}
	if m.scrollKey(k) {
		return
	}
	switch {
	case k.Special == KeyEsc || k.Special == KeyBackspace || k.Special == KeyLeft || k.Rune == 'h':
		m.Mode = ModeList
	case k.Special == KeyEnter:
		m.enterDetail(r)
	case k.Special == KeyDown || k.Rune == 'j':
		m.move(1)
		m.followCursor()
		m.resetScroll()
	case k.Special == KeyUp || k.Rune == 'k':
		m.move(-1)
		m.followCursor()
		m.resetScroll()
	case k.Rune == 'q':
		m.quit()
	case k.Rune == 'R':
		m.restart()
	case k.Rune == 'r':
		m.emit(Effect{Kind: EffRefresh})
	case k.Rune == '?':
		m.prevMode, m.Mode = ModeDetail, ModeHelp
	case k.Rune == 'i':
		if len(r.Fyi) == 0 && isTextType(it) {
			m.startInput("text", it.ID)
		}
	case k.Rune == 'n' || k.Rune == 'N':
		m.note(r)
	case k.Rune == 'A':
		m.ackSender(r, true)
	case k.Rune == 'd':
		m.snooze(r, true)
	case k.Rune == 'x':
		m.dismiss(r, true)
	case k.Rune == 'm':
		m.message(r, true, false)
	case k.Rune == 'M':
		m.message(r, true, true)
	}
}

func (m *Model) followCursor() {
	if r, ok := m.selected(); ok {
		m.detailKey = r.Key
	}
}

func (m *Model) enterDetail(r row) {
	it := r.Item
	if m.refuseWithdrawn(it.ID) {
		return
	}
	switch {
	case len(r.Fyi) > 0:
		m.Message = "press A to acknowledge these notices"
	case it.Type == "multi" && !it.Malformed:
		m.submitMulti(it)
	case isChoiceType(it) && !it.Malformed && m.picks[it.ID] == "" && m.notes[it.ID] != "":
		m.sendNote(it)
	case (isTextType(it) || it.Type == "ack") && m.notes[it.ID] != "":
		m.sendNote(it)
	case requiresEnter(it) && isChoiceType(it):
		key, ok := m.picks[it.ID]
		if !ok {
			m.Message = "pick an option first; Enter then confirms"
			return
		}
		m.sendChoice(it, key)
	case isTextType(it):
		m.startInput("text", it.ID)
	default:
		m.Message = "press an option key to answer"
	}
}

func (m *Model) choose(it operator.Item, k Key) {
	if m.guardAnswer(it) {
		return
	}
	idx := optionIndex(it, k)
	if idx < 0 {
		m.Message = "no such option"
		return
	}
	key := it.Options[idx].Key
	switch {
	case it.Type == "multi":
		t := m.toggles[it.ID]
		if t == nil {
			t = map[string]bool{}
			m.toggles[it.ID] = t
		}
		if !t[key] && it.Envelope.Max != 0 && len(t) >= it.Envelope.Max {
			m.Message = fmt.Sprintf("at most %d choices", it.Envelope.Max)
			return
		}
		if t[key] {
			delete(t, key)
		} else {
			t[key] = true
		}
	case requiresEnter(it):
		if m.picks[it.ID] == key {
			delete(m.picks, it.ID)
			m.Message = "unpicked " + operator.Neutralize(key, 32)
			return
		}
		m.picks[it.ID] = key
		m.Message = "selected " + operator.Neutralize(key, 32) + "; Enter confirms"
	default:
		m.sendChoice(it, key)
	}
}

func (m *Model) guardAnswer(it operator.Item) bool {
	if m.refuse() || m.refuseWithdrawn(it.ID) {
		return true
	}
	if it.Secret {
		m.Message = "refused: secret ask. " + operator.SecretGuidance
		return true
	}
	return false
}

func (m *Model) sendChoice(it operator.Item, key string) {
	if m.refuseWithdrawn(it.ID) {
		return
	}
	in := operator.AnswerInput{ID: it.ID, ExpectedRevision: &it.Revision, Choice: key, Note: m.notes[it.ID]}
	m.emit(Effect{Kind: EffAnswer, Answer: in, ID: it.ID, Summary: key})
}

// sendNote answers an ask with its note alone, for the revision the note was
// written on.
func (m *Model) sendNote(it operator.Item) {
	if m.guardAnswer(it) {
		return
	}
	rev := m.noteRevs[it.ID]
	if rev != it.Revision {
		m.Message = "the ask changed since the note was written; press n, reread it, then Enter"
		return
	}
	m.emit(Effect{Kind: EffAnswer, Answer: operator.AnswerInput{ID: it.ID, ExpectedRevision: &rev, Note: m.notes[it.ID]}, ID: it.ID, Summary: "note only"})
}

func (m *Model) submitMulti(it operator.Item) {
	if m.guardAnswer(it) {
		return
	}
	var chosen []string
	for _, o := range it.Options {
		if m.toggles[it.ID][o.Key] {
			chosen = append(chosen, o.Key)
		}
	}
	if len(chosen) == 0 && m.notes[it.ID] != "" {
		m.sendNote(it)
		return
	}
	max := it.Envelope.Max
	if max == 0 {
		max = len(it.Options)
	}
	if len(chosen) < it.Envelope.Min || len(chosen) > max || len(chosen) == 0 {
		lo := max2(it.Envelope.Min, 1)
		m.Message = fmt.Sprintf("choose %d to %d options, then Enter", lo, max)
		return
	}
	m.emit(Effect{Kind: EffAnswer, Answer: operator.AnswerInput{ID: it.ID, ExpectedRevision: &it.Revision, Choices: chosen, Note: m.notes[it.ID]}, ID: it.ID, Summary: strings.Join(chosen, ",")})
}

func max2(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (m *Model) startInput(kind, id string) {
	if m.refuseWithdrawn(id) {
		return
	}
	if kind == "text" {
		var it operator.Item
		for _, x := range m.Items {
			if x.ID == id {
				it = x
			}
		}
		if m.guardAnswer(it) {
			return
		}
		m.inputRevision = it.Revision
	}
	m.prevMode, m.Mode = m.Mode, ModeInput
	m.inputKind, m.inputID = kind, id
	m.input = ""
	if kind == "note" {
		m.input = m.notes[id]
		for _, x := range m.Items {
			if x.ID == id {
				m.inputRevision = x.Revision
			}
		}
	}
}

func (m *Model) keyInput(k Key) {
	if m.inputKind == "message" || m.inputKind == "address" {
		m.keyCompose(k)
		return
	}
	switch {
	case k.Special == KeyEsc:
		m.Mode = m.prevMode
		m.input = ""
		m.Message = "cancelled"
	case k.Special == KeyEnter:
		m.finishInput()
	case k.Special == KeyBackspace:
		if r := []rune(m.input); len(r) > 0 {
			m.input = string(r[:len(r)-1])
		}
	case k.Special == "" && k.Rune >= 0x20 && k.Rune != 0x7f:
		limit := operator.MaxAnswerTextByte
		if m.inputKind == "note" {
			limit = operator.MaxNoteBytes
		}
		if len(m.input)+len(string(k.Rune)) <= limit {
			m.input += string(k.Rune)
		}
	}
}

func (m *Model) finishInput() {
	if m.refuseWithdrawn(m.inputID) {
		return // the prompt stays open so the typed text is not lost
	}
	text := strings.TrimSpace(m.input)
	m.Mode = m.prevMode
	m.input = ""
	if m.inputKind == "note" {
		it, found := m.itemByID(m.inputID)
		if text == "" {
			delete(m.notes, m.inputID)
			m.Message = "note cleared"
		} else {
			m.notes[m.inputID] = text
			m.noteRevs[m.inputID] = m.inputRevision
			switch {
			case !found:
				m.Message = "note saved; it goes with your answer"
			case isFYI(it):
				m.Message = "note saved; Enter in the detail sends it, x dismisses with it"
			case isChoiceType(it) && !it.Malformed:
				m.Message = "note saved; it goes with your pick, or Enter sends it alone"
			default:
				m.Message = "note saved; goes with your answer, or Enter in the detail sends it"
			}
		}
		if found {
			m.followNotice(it)
		}
		return
	}
	if text == "" {
		m.Message = "empty answer ignored"
		return
	}
	m.emit(Effect{Kind: EffAnswer, Answer: operator.AnswerInput{ID: m.inputID, ExpectedRevision: &m.inputRevision, Text: text, Note: m.notes[m.inputID]}, ID: m.inputID, Summary: "text"})
}

func (m *Model) ackSender(r row, have bool) {
	if !have || r.Header {
		return
	}
	if m.refuse() {
		return
	}
	sender := r.Item.From
	displayed := map[string]uint64{}
	noted := 0
	for _, it := range m.Visible() {
		if isFYI(it) && it.From == sender {
			// A bulk acknowledgement would drop a saved note.
			if m.notes[it.ID] != "" {
				noted++
				continue
			}
			displayed[it.ID] = it.Revision
		}
	}
	n := len(displayed)
	if n == 0 {
		m.Message = "no notices from " + operator.Neutralize(sender, 40)
		if noted > 0 {
			m.Message = "left open: a notice with a note is sent with Enter or x"
		}
		return
	}
	m.emit(Effect{Kind: EffAckFYI, Sender: sender, Displayed: displayed, Noted: noted, Summary: fmt.Sprintf("%d notices", n)})
}

func (m *Model) snooze(r row, have bool) {
	if !have || r.Header {
		return
	}
	if m.refuseWithdrawn(r.Item.ID) {
		return
	}
	targets := r.Fyi
	if len(targets) == 0 {
		targets = []operator.Item{r.Item}
	}
	for _, it := range targets {
		if it.Blocking {
			m.Message = "refused: blocking asks cannot be snoozed"
			return
		}
	}
	for _, it := range targets {
		m.snoozed[it.ID] = m.Now.Add(SnoozeFor)
	}
	m.Message = "snoozed 1h (local only, no answer sent)"
	if m.Mode == ModeDetail {
		m.Mode = ModeList
	}
}

func (m *Model) dismiss(r row, have bool) {
	if !have || r.Header {
		return
	}
	if len(r.Fyi) > 0 {
		m.ackSender(r, true)
		return
	}
	if m.refuse() || m.refuseWithdrawn(r.Item.ID) {
		return
	}
	if m.notes[r.Item.ID] != "" && m.noteRevs[r.Item.ID] != r.Item.Revision {
		m.Message = "the ask changed since the note was written; press n, reread it, then x"
		return
	}
	if r.Item.Blocking {
		// An agent is waiting on this ask: one extra Enter confirms.
		m.prevMode, m.Mode, m.confirmID, m.confirmRevision = m.Mode, ModeConfirm, r.Item.ID, r.Item.Revision
		return
	}
	m.emit(Effect{Kind: EffDismiss, ID: r.Item.ID, Revision: r.Item.Revision, Note: m.notes[r.Item.ID]})
}

func (m *Model) keyConfirm(k Key) {
	if m.confirmKind == "send" {
		in := m.pendingSend
		m.confirmKind, m.pendingSend = "", operator.SendInput{}
		if k.Special == KeyEnter {
			m.dispatchSend(in, in.Text)
			return
		}
		m.Mode, m.inputKind = ModeInput, "message"
		m.Message = "not sent; your draft is kept"
		return
	}
	id := m.confirmID
	m.confirmID = ""
	m.Mode = m.prevMode
	if k.Special == KeyEnter {
		m.emit(Effect{Kind: EffDismiss, ID: id, Revision: m.confirmRevision, Note: m.notes[id]})
		return
	}
	m.Message = "dismiss cancelled"
}

// message starts composing. With an ask selected (and not forced) the
// recipient is the ask's sender and the message is sent with reply-to set to
// the ask; otherwise the recipient picker opens.
func (m *Model) message(r row, have, forcePicker bool) {
	if m.refuse() {
		return
	}
	if have && !r.Header && !forcePicker && r.Thread != nil {
		m.replyInThread(*r.Thread)
		return
	}
	if have && !r.Header && !forcePicker {
		m.beginMessage(r.Item.From, r.Item.ID)
		return
	}
	m.pickBack, m.Mode, m.pickCur = m.Mode, ModePick, 0
	m.pickAll, m.pickEditing, m.pickFilter = false, false, ""
	m.emit(Effect{Kind: EffDiscover})
}

func (m *Model) itemByID(id string) (operator.Item, bool) {
	for _, it := range m.Items {
		if it.ID == id {
			return it, true
		}
	}
	return operator.Item{}, false
}

// isListening reports whether a live receiver is registered on addr.
func (m *Model) isListening(addr string) bool {
	_, ok := m.live[addr]
	return ok
}

// askedAt returns when the task:<id> address addr last wrote to the operator
// within operator.AskedWindow, from discovery or an open ask. Other addresses
// are never asked: only a task address carries the inbox convention.
func (m *Model) askedAt(addr string) (time.Time, bool) {
	if !strings.HasPrefix(addr, "task:") {
		return time.Time{}, false
	}
	var best time.Time
	if at, ok := m.asked[addr]; ok {
		best = at
	}
	for _, it := range m.Items {
		if it.From == addr && it.CreatedAt.After(best) {
			best = it.CreatedAt
		}
	}
	if best.IsZero() || m.Now.Sub(best) > operator.AskedWindow {
		return time.Time{}, false
	}
	return best, true
}

// reachable is true when a message to addr is expected to be read: a live
// receiver is registered, or a task address wrote to the operator recently.
func (m *Model) reachable(addr string) bool {
	if _, ok := m.mailbox(addr); ok || operator.IsRemoteAddress(addr) {
		return true
	}
	if m.isListening(addr) {
		return true
	}
	_, ok := m.askedAt(addr)
	return ok
}

// mailbox returns the discovered permanent mailbox at addr.
func (m *Model) mailbox(addr string) (Recipient, bool) {
	for _, d := range m.discovered {
		if d.Mailbox && d.Addr == addr {
			return d, true
		}
	}
	return Recipient{}, false
}

// SetListening installs the live receivers seen on this poll.
func (m *Model) SetListening(list []Recipient) {
	m.live = map[string]Recipient{}
	for _, r := range list {
		if r.Addr != "" {
			r.Tag = TagListening
			m.live[r.Addr] = r
		}
	}
}

func (m *Model) beginMessage(to, replyTo string) {
	if m.Mode != ModePick && !(m.Mode == ModeInput && m.inputKind == "address") {
		m.pickBack = m.Mode
	}
	m.prevMode, m.Mode = m.pickBack, ModeInput
	m.inputKind, m.input, m.inputErr = "message", "", ""
	m.msgTo, m.msgReply = to, replyTo
	m.msgThread, m.msgTask, m.picked = "", "", false
}

// AddRecipients installs best-effort discovered addresses for the picker.
func (m *Model) AddRecipients(list []Recipient) {
	m.discovered = list
	if m.live == nil {
		m.live = map[string]Recipient{}
	}
	m.asked = map[string]time.Time{}
	m.staleBy = map[string]string{}
	for _, r := range list {
		if r.Stale && r.Addr != "" {
			m.staleBy[r.Addr] = r.StaleBy
		}
		if !r.Asked.IsZero() && r.Addr != "" {
			m.asked[r.Addr] = r.Asked
		}
		if r.Tag == TagListening && r.Addr != "" {
			m.live[r.Addr] = r
		}
	}
}

// tagged returns r with its tag resolved against the live receivers.
func (m *Model) tagged(r Recipient) Recipient {
	if r.Mailbox {
		return r
	}
	if l, ok := m.live[r.Addr]; ok {
		if r.CLI == "" {
			r.CLI, r.Where, r.Wake, r.WakeHeld, r.Session = l.CLI, l.Where, l.Wake, l.WakeHeld, l.Session
		}
		if !l.At.IsZero() {
			r.At = l.At
		}
		if l.Name != "" && (r.Name == "" || l.NameSource == operator.SourceHCName || l.NameSource == operator.SourceTask || (r.Name == operator.FallbackName(r.Addr) && strings.HasPrefix(r.Name, "agent "))) {
			r.Name = l.Name
		}
		r.Tag = TagListening
		return r
	}
	if at, ok := m.askedAt(r.Addr); ok {
		r.Tag, r.Asked = TagAsked, at
		return r
	}
	if by, ok := m.staleBy[r.Addr]; ok {
		r.Tag, r.Stale, r.StaleBy = TagStale, true, by
		return r
	}
	r.Tag = TagNoListener
	return r
}

// Candidates lists the picker entries: discovered akagent tasks ranked by
// status (active, then waiting or blocked, then recently finished), then recent
// counterparties from threads and open asks, then recipients messaged this
// session, then the type-an-address entry. Entries are de-duplicated.
func (m *Model) Candidates() []Recipient {
	var out []Recipient
	seen := map[string]bool{}
	folded := map[string]bool{}
	for _, d := range m.discovered {
		if d.Mailbox {
			for _, addr := range d.AlsoRegistered {
				folded[addr] = true
			}
		}
	}
	add := func(r Recipient) {
		if r.Addr == "" || seen[r.Addr] || !operator.ValidAddress(r.Addr) {
			return
		}
		r.Hidden = r.Hidden || folded[r.Addr]
		seen[r.Addr] = true
		out = append(out, m.tagged(r))
	}
	staleRows := map[string]bool{}
	for _, d := range m.discovered {
		if d.Stale {
			staleRows[d.Addr] = true
		}
	}
	for _, d := range m.discovered {
		if m.isListening(d.Addr) {
			for _, addr := range d.AlsoRegistered {
				if !staleRows[addr] {
					seen[addr] = true
				}
			}
		}
		add(d)
	}
	// A live receiver gets a row even when discovery has not listed it.
	var extra []Recipient
	for _, l := range m.live {
		extra = append(extra, l)
	}
	sort.Slice(extra, func(i, j int) bool {
		if !extra[i].At.Equal(extra[j].At) {
			return extra[i].At.After(extra[j].At)
		}
		return extra[i].Addr < extra[j].Addr
	})
	for _, l := range extra {
		add(l)
	}
	for _, t := range m.Threads {
		add(Recipient{Addr: t.Peer, Name: t.Name.Display, Badge: "thread", Label: "thread, last " + age(m.Now.Sub(t.LastAt)) + " ago"})
	}
	items := append([]operator.Item(nil), m.Items...)
	sort.SliceStable(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })
	for _, it := range items {
		add(Recipient{Addr: it.From, Name: it.FromName, Label: "asked " + age(m.Now.Sub(it.CreatedAt)) + " ago"})
	}
	for _, a := range m.sent {
		add(Recipient{Addr: a, Label: "messaged this session"})
	}
	// Listening agents first, then everything nobody is listening on. The sort
	// is stable, so each group keeps its discovery order.
	sort.SliceStable(out, func(i, j int) bool {
		return rank(out[i]) < rank(out[j])
	})
	return append(out, Recipient{Label: "type an address"})
}

// rank puts the mailboxes first, in discovery order.
func rank(r Recipient) int {
	if r.Mailbox {
		return -1
	}
	return tagRank(r.Tag)
}

// tagRank orders the picker: listening, then recently asked, then the rest.
func tagRank(tag string) int {
	switch tag {
	case TagListening:
		return 0
	case TagAsked:
		return 1
	case TagStale:
		return 3
	}
	return 2
}

// pickerRows applies the display settings to the ranked candidates.
func (m *Model) pickerRows() (rows []Recipient, hidden hiddenRows) {
	query := strings.ToLower(m.pickFilter)
	for _, r := range m.Candidates() {
		if r.Addr == "" {
			rows = append(rows, r)
			continue
		}
		if r.Stale && !m.pickAll {
			hidden.stale++
			continue
		}
		if !m.pickAll && !r.Mailbox && !r.Stale {
			switch {
			case r.Finished && r.Tag != TagListening && r.Tag != TagAsked:
				hidden.finished++
				continue
			case r.Hidden:
				hidden.same++
				continue
			case r.Tag != TagListening && r.Tag != TagAsked:
				hidden.other++
				continue
			}
		}
		if query == "" || pickerMatches(r, query) {
			rows = append(rows, r)
		}
	}
	return rows, hidden
}

// hiddenRows counts what the picker leaves out until show-all.
type hiddenRows struct{ finished, same, other, stale int }

func pickerMatches(r Recipient, query string) bool {
	name := r.Name
	if name == "" {
		name = operator.FallbackName(r.Addr)
	}
	for _, field := range []string{name, r.Where, r.CLI, r.Addr} {
		if strings.Contains(strings.ToLower(field), query) {
			return true
		}
	}
	return false
}

func (m *Model) keyPick(k Key) {
	cands, _ := m.pickerRows()
	last := len(cands) - 1
	m.pickCur = min(max(m.pickCur, 0), last)
	choose := func(i int) {
		if i == last {
			m.prevMode, m.Mode = m.pickBack, ModeInput
			m.inputKind, m.input, m.inputErr = "address", "", ""
			return
		}
		m.startThreadTo(cands[i].Addr)
	}
	if m.pickEditing {
		switch {
		case k.Special == KeyEsc:
			m.pickEditing, m.pickFilter, m.pickCur = false, "", 0
			return
		case k.Special == KeyTab:
			m.pickEditing = false
			return
		case k.Special == KeyBackspace:
			if r := []rune(m.pickFilter); len(r) > 0 {
				m.pickFilter, m.pickCur = string(r[:len(r)-1]), 0
			}
			return
		case k.Special == "" && k.Rune >= 0x20 && k.Rune != 0x7f:
			if len(m.pickFilter)+len(string(k.Rune)) <= 256 {
				m.pickFilter += string(k.Rune)
				m.pickCur = 0
			}
			return
		case k.Special == KeyEnter && last == 0:
			return
		}
	}
	_, avail := m.viewport()
	top, room := m.pickWindow(cands, m.pickCur, m.viewW, avail)
	switch {
	case k.Special == KeyEsc || k.Rune == 'q':
		m.Mode = m.pickBack
		m.Message = "cancelled"
	case k.Special == KeyDown || k.Rune == 'j':
		m.pickCur = min(m.pickCur+1, last)
	case k.Special == KeyUp || k.Rune == 'k':
		m.pickCur = max(m.pickCur-1, 0)
	case k.Special == KeyPgDn:
		m.pickCur = min(m.pickCur+room, last)
	case k.Special == KeyPgUp:
		m.pickCur = max(m.pickCur-room, 0)
	case k.Special == KeyEnter:
		choose(m.pickCur)
	case k.Rune == 't':
		choose(last)
	case k.Rune == '/':
		m.pickEditing = true
	case k.Rune == 'A':
		m.pickAll, m.pickCur = !m.pickAll, 0
	case k.Special == "" && k.Rune >= '1' && k.Rune <= '9':
		n := int(k.Rune - '1')
		if n < room && top+n < last {
			choose(top + n)
		}
	}
}

func (m *Model) keyCompose(k Key) {
	switch {
	case k.Special == KeyEsc:
		if m.inputKind == "address" {
			m.Mode, m.input, m.inputErr = ModePick, "", ""
			return
		}
		m.Mode = m.prevMode
		m.input, m.inputErr = "", ""
		m.Message = "cancelled"
	case k.Special == KeyCtrlJ:
		if m.inputKind == "message" {
			m.appendInput('\n', MaxMessageBytes)
		}
	case k.Special == KeyEnter:
		if m.inputKind == "message" && strings.HasSuffix(m.input, "\\") {
			m.input = strings.TrimSuffix(m.input, "\\")
			m.appendInput('\n', MaxMessageBytes)
			return
		}
		m.finishCompose()
	case k.Special == KeyBackspace:
		if r := []rune(m.input); len(r) > 0 {
			m.input = string(r[:len(r)-1])
		}
		m.inputErr = ""
	case k.Special == "" && k.Rune >= 0x20 && k.Rune != 0x7f:
		limit := MaxMessageBytes
		if m.inputKind == "address" {
			limit = 128
		}
		m.appendInput(k.Rune, limit)
	}
}

func (m *Model) appendInput(r rune, limit int) {
	if len(m.input)+len(string(r)) > limit {
		m.inputErr = fmt.Sprintf("limit of %d bytes reached", limit)
		return
	}
	m.input += string(r)
	m.inputErr = ""
}

func (m *Model) finishCompose() {
	if m.inputKind == "address" {
		addr := strings.TrimSpace(m.input)
		if !operator.ValidAddress(addr) {
			m.inputErr = "not a valid address (see the format above)"
			return
		}
		m.startThreadTo(addr)
		return
	}
	text := strings.TrimSpace(m.input)
	if text == "" {
		m.inputErr = "type a message first, or Esc to cancel"
		return
	}
	in := operator.SendInput{To: m.msgTo, Text: text, ReplyTo: m.msgReply, Thread: m.msgThread, Task: m.msgTask}
	if !m.reachable(m.msgTo) {
		// Nobody is registered to read this address: the operator must say so.
		// The draft stays in the prompt if they back out.
		m.confirmKind, m.pendingSend, m.inputErr = "send", in, ""
		m.Mode = ModeConfirm
		return
	}
	m.dispatchSend(in, text)
}

func (m *Model) dispatchSend(in operator.SendInput, text string) {
	m.composeBack = m.prevMode
	m.Mode = m.prevMode
	m.draft, m.input, m.inputErr = text, "", ""
	m.emit(Effect{Kind: EffSend, Send: in})
}

// SendFailed returns to the compose prompt with the draft kept.
func (m *Model) SendFailed(reason string) {
	m.Mode, m.inputKind, m.input = ModeInput, "message", m.draft
	m.inputErr = "not sent: " + reason
}

// Sent records a delivered message and shows the confirmation line.
func (m *Model) Sent(to string) { m.SentIn(to, "") }

// SentResult records a delivered message: the confirmation line, and an entry
// whose delivery state the next refreshes keep up to date from the store.
func (m *Model) SentResult(res operator.SendResult, thread string, now time.Time) {
	m.SentIn(res.To, thread)
	l, live := m.live[res.To]
	e := sentEntry{ID: res.ID, To: res.To, Name: m.nameOf(res.To), Live: live, Held: live && l.WakeHeld, At: now, State: operator.StateQueued, StateAt: now}
	if res.State != "" {
		e.State = res.State
	}
	if box, ok := m.mailbox(res.To); ok {
		e.Live, e.Held = true, false
		switch box.Tag {
		case operator.StateAsleep:
			e.Note = "it is asleep; this starts one"
		case operator.StateOff:
			e.Note = "its watcher is off; it waits in the mailbox"
		}
	} else if operator.IsRemoteAddress(res.To) {
		e.Live = true
	}
	// The delivery line in the header carries the state from here on, so no
	// separate (and soon stale) confirmation is kept in the footer.
	m.Message = ""
	m.sentLog = append([]sentEntry{e}, m.sentLog...)
	if len(m.sentLog) > 5 {
		m.sentLog = m.sentLog[:5]
	}
}

// PendingDeliveries returns the sent messages whose state may still change.
func (m *Model) PendingDeliveries() []sentEntry {
	var out []sentEntry
	for _, e := range m.sentLog {
		switch e.State {
		case operator.StateHandled, operator.SendSent, operator.SendGaveUp, operator.SendCancelled, operator.SendRefused:
		default:
			out = append(out, e)
		}
	}
	return out
}

// SetDelivery records the store's current state of a sent message.
func (m *Model) SetDelivery(id string, st operator.DeliveryState) {
	for i := range m.sentLog {
		if m.sentLog[i].ID == id {
			m.sentLog[i].State = st.State
			if !st.At.IsZero() {
				m.sentLog[i].StateAt = st.At
			}
		}
	}
}

// SetUpdated records whether the installed binary changed since start.
func (m *Model) SetUpdated(changed bool) { m.Updated = changed }

func (m *Model) restart() {
	if !m.Updated {
		m.Message = "no update found: the installed akagent has not changed since this view started"
		return
	}
	m.emit(Effect{Kind: EffRestart})
}

// SentIn is Sent for a message that went into a thread: the conversation opens
// so the operator sees the message in place.
func (m *Model) SentIn(to, thread string) {
	m.draft, m.inputErr = "", ""
	m.Message = "sent to " + m.nameOf(to)
	if !m.reachable(to) {
		m.Message += " (nobody is listening; it will not be read)"
	}
	if thread != "" && m.Mode != ModeThread {
		back := m.composeBack
		if back != ModeThreads {
			back = ModeList
		}
		m.thrBack, m.Mode, m.thrID = back, ModeThread, thread
		if m.thr != nil && m.thr.Summary.ID != thread {
			m.thr = nil
		}
		m.stick = true
	} else if thread != "" {
		m.stick = true
	}
	kept := []string{to}
	for _, a := range m.sent {
		if a != to && len(kept) < 10 {
			kept = append(kept, a)
		}
	}
	m.sent = kept
}
