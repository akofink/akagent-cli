// Package tui is the interactive terminal view of the operator inbox. The
// model and renderer are pure: HandleKey changes state and queues effects,
// Render is a function of (state, size), and only Session and the terminal
// driver touch the message store or the terminal.
package tui

import (
	"fmt"
	"sort"
	"strconv"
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
	ModeBatch
	ModeHelp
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
	EffBatch
	EffAckFYI
	EffDismiss
	EffRefresh
	EffQuit
)

// Effect is one requested side effect.
type Effect struct {
	Kind    EffectKind
	Answer  operator.AnswerInput
	Batch   []operator.AnswerInput
	Sender  string
	ID      string
	Summary string
}

type row struct {
	Header bool
	Text   string
	Key    string
	Item   operator.Item
	Fyi    []operator.Item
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

	prevMode  Mode
	inputKind string // "text" or "note"
	inputID   string
	input     string

	batch   []operator.AnswerInput
	batchOf []operator.Item

	Effects []Effect
	Quit    bool
}

// New returns a model with a fixed refresh interval.
func New(machine string, refresh time.Duration) *Model {
	return &Model{Machine: machine, Refresh: refresh, snoozed: map[string]time.Time{}, picks: map[string]string{}, toggles: map[string]map[string]bool{}, notes: map[string]string{}}
}

// SetData installs a good listing.
func (m *Model) SetData(res operator.ListResult, now time.Time) {
	m.Status, m.Reason = StatusOnline, ""
	m.Now, m.LastRefresh = now, now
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
	m.input = ""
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
		}
	}
	for id := range m.snoozed {
		if !live[id] {
			delete(m.snoozed, id)
		}
	}
}

func isFYI(it operator.Item) bool { return !it.Malformed && it.Type == "ack" }

func (m *Model) hidden(it operator.Item) bool {
	until, ok := m.snoozed[it.ID]
	return ok && until.After(m.Now)
}

// Visible returns the ranked items not currently snoozed.
func (m *Model) Visible() []operator.Item {
	var out []operator.Item
	for _, it := range m.Items {
		if !m.hidden(it) {
			out = append(out, it)
		}
	}
	return out
}

// Counts returns open, blocking, fyi and snoozed totals for the title bar.
func (m *Model) Counts() (open, blocking, fyi, snoozed int) {
	for _, it := range m.Items {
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
		if isFYI(it) {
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
	case ModeBatch:
		m.keyBatch(k)
	case ModeHelp:
		m.Mode = m.prevMode
	case ModeDetail:
		m.keyDetail(k)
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
	case k.Rune == 'r':
		m.emit(Effect{Kind: EffRefresh})
		m.Message = "refreshing"
	case k.Rune == '?':
		m.prevMode, m.Mode = ModeList, ModeHelp
	case k.Rune == 'g':
		m.Group = (m.Group + 1) % 3
		m.Message = "grouping: " + m.Group.String()
	case k.Rune == 'a':
		m.startBatch()
	case k.Rune == 'A':
		m.ackSender(row, have)
	case k.Rune == 'd':
		m.snooze(row, have)
	case k.Rune == 'x':
		m.dismiss(row, have)
	case k.Rune == 'i':
		if have && !row.Header && len(row.Fyi) == 0 && isTextType(row.Item) {
			m.startInput("text", row.Item.ID)
		} else if have {
			m.Message = "i answers text and provide asks"
		}
	case k.Rune == 'n' || k.Rune == 'N':
		if have && !row.Header && len(row.Fyi) == 0 {
			m.startInput("note", row.Item.ID)
		}
	}
}

func (m *Model) openDetail(r row) {
	if r.Header {
		return
	}
	m.detailKey, m.Mode = r.Key, ModeDetail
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
	if len(r.Fyi) == 0 && isChoiceType(it) {
		if idx := optionIndex(it, k); idx != -1 {
			m.choose(it, k)
			return
		}
	}
	switch {
	case k.Special == KeyEsc || k.Special == KeyBackspace || k.Special == KeyLeft || k.Rune == 'h':
		m.Mode = ModeList
	case k.Special == KeyEnter:
		m.enterDetail(r)
	case k.Special == KeyDown || k.Rune == 'j':
		m.move(1)
		m.followCursor()
	case k.Special == KeyUp || k.Rune == 'k':
		m.move(-1)
		m.followCursor()
	case k.Rune == 'q':
		m.quit()
	case k.Rune == 'r':
		m.emit(Effect{Kind: EffRefresh})
	case k.Rune == '?':
		m.prevMode, m.Mode = ModeDetail, ModeHelp
	case k.Rune == 'i':
		if len(r.Fyi) == 0 && isTextType(it) {
			m.startInput("text", it.ID)
		}
	case k.Rune == 'n' || k.Rune == 'N':
		if len(r.Fyi) == 0 {
			m.startInput("note", it.ID)
		}
	case k.Rune == 'A':
		m.ackSender(r, true)
	case k.Rune == 'd':
		m.snooze(r, true)
	case k.Rune == 'x':
		m.dismiss(r, true)
	}
}

func (m *Model) followCursor() {
	if r, ok := m.selected(); ok {
		m.detailKey = r.Key
	}
}

func (m *Model) enterDetail(r row) {
	it := r.Item
	switch {
	case len(r.Fyi) > 0:
		m.Message = "press A to acknowledge these notices"
	case it.Type == "multi" && !it.Malformed:
		m.submitMulti(it)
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
		m.picks[it.ID] = key
		m.Message = "selected " + operator.Neutralize(key, 32) + "; Enter confirms"
	default:
		m.sendChoice(it, key)
	}
}

func (m *Model) guardAnswer(it operator.Item) bool {
	if m.refuse() {
		return true
	}
	if it.Secret {
		m.Message = "refused: secret ask. " + operator.SecretGuidance
		return true
	}
	return false
}

func (m *Model) sendChoice(it operator.Item, key string) {
	in := operator.AnswerInput{ID: it.ID, Choice: key, Note: m.notes[it.ID]}
	m.emit(Effect{Kind: EffAnswer, Answer: in, ID: it.ID, Summary: key})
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
	max := it.Envelope.Max
	if max == 0 {
		max = len(it.Options)
	}
	if len(chosen) < it.Envelope.Min || len(chosen) > max || len(chosen) == 0 {
		lo := max2(it.Envelope.Min, 1)
		m.Message = fmt.Sprintf("choose %d to %d options, then Enter", lo, max)
		return
	}
	m.emit(Effect{Kind: EffAnswer, Answer: operator.AnswerInput{ID: it.ID, Choices: chosen, Note: m.notes[it.ID]}, ID: it.ID, Summary: strings.Join(chosen, ",")})
}

func max2(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (m *Model) startInput(kind, id string) {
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
	}
	m.prevMode, m.Mode = m.Mode, ModeInput
	m.inputKind, m.inputID = kind, id
	m.input = ""
	if kind == "note" {
		m.input = m.notes[id]
	}
}

func (m *Model) keyInput(k Key) {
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
	text := strings.TrimSpace(m.input)
	m.Mode = m.prevMode
	m.input = ""
	if m.inputKind == "note" {
		if text == "" {
			delete(m.notes, m.inputID)
			m.Message = "note cleared"
		} else {
			m.notes[m.inputID] = text
			m.Message = "note saved; it goes with your answer"
		}
		return
	}
	if text == "" {
		m.Message = "empty answer ignored"
		return
	}
	m.emit(Effect{Kind: EffAnswer, Answer: operator.AnswerInput{ID: m.inputID, Text: text, Note: m.notes[m.inputID]}, ID: m.inputID, Summary: "text"})
}

func (m *Model) ackSender(r row, have bool) {
	if !have || r.Header {
		return
	}
	if m.refuse() {
		return
	}
	sender := r.Item.From
	n := 0
	for _, it := range m.Visible() {
		if isFYI(it) && it.From == sender {
			n++
		}
	}
	if n == 0 {
		m.Message = "no notices from " + operator.Neutralize(sender, 40)
		return
	}
	m.emit(Effect{Kind: EffAckFYI, Sender: sender, Summary: fmt.Sprintf("%d notices", n)})
}

func (m *Model) snooze(r row, have bool) {
	if !have || r.Header {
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
	if r.Item.Blocking {
		m.Message = "refused: blocking asks cannot be dismissed"
		return
	}
	if m.refuse() {
		return
	}
	m.emit(Effect{Kind: EffDismiss, ID: r.Item.ID})
}

// BatchCandidate returns the answer a batch accept would send for an item.
// It never includes blocking asks, approvals, secrets, malformed or
// recommendation-less asks.
func BatchCandidate(it operator.Item) (operator.AnswerInput, bool) {
	if it.Blocking || it.Kind == "approval" || it.Secret || it.Malformed || len(it.Recommended) == 0 {
		return operator.AnswerInput{}, false
	}
	switch it.Type {
	case "confirm", "poll":
		if len(it.Recommended) != 1 {
			return operator.AnswerInput{}, false
		}
		return operator.AnswerInput{ID: it.ID, Choice: it.Recommended[0]}, true
	case "multi":
		max := it.Envelope.Max
		if max == 0 {
			max = len(it.Options)
		}
		if n := len(it.Recommended); n < it.Envelope.Min || n > max {
			return operator.AnswerInput{}, false
		}
		return operator.AnswerInput{ID: it.ID, Choices: append([]string(nil), it.Recommended...)}, true
	}
	return operator.AnswerInput{}, false
}

func (m *Model) startBatch() {
	if m.refuse() {
		return
	}
	m.batch, m.batchOf = nil, nil
	for _, it := range m.Visible() {
		if in, ok := BatchCandidate(it); ok {
			in.Note = m.notes[it.ID]
			m.batch = append(m.batch, in)
			m.batchOf = append(m.batchOf, it)
		}
	}
	if len(m.batch) == 0 {
		m.Message = "nothing to batch accept (blocking asks and approvals are never batched)"
		return
	}
	m.Mode = ModeBatch
}

func (m *Model) keyBatch(k Key) {
	switch {
	case k.Special == KeyEnter || k.Rune == 'y':
		m.Mode = ModeList
		batch := m.batch
		m.batch, m.batchOf = nil, nil
		m.emit(Effect{Kind: EffBatch, Batch: batch, Summary: strconv.Itoa(len(batch))})
	case k.Special == KeyEsc || k.Rune == 'n' || k.Rune == 'q':
		m.Mode = ModeList
		m.batch, m.batchOf = nil, nil
		m.Message = "batch cancelled"
	}
}
