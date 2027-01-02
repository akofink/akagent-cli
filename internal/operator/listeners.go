package operator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

// Receiver discovery reads the per-root receiver files that the agent inbox
// adapter keeps. Nothing here is written by akagent and nothing is required:
// an absent or unreadable adapter root yields no listeners and a note, never an
// error.
//
// Layout (observed, read-only; no stable listing CLI exists, because
// `agent-workflow control` and `control-pilot` operate on one --domain at a
// time and offer no cross-domain listing):
//
//	<state-home>/agent-workflow/v1/<install>/<domain-root>/workflow-root.json
//	<state-home>/agent-workflow/v1/<install>/<domain-root>/receivers/<sha256(address)>/<generation>.json
//	<state-home>/agent-workflow/v1/<install>/<domain-root>/consumed/<sha256(address)>/<sha256(message-id)>.json
//
// A receiver file carries the address (recipient), cli, client, session, pid,
// cli_pid, mode, host, state, expires_at, updated_at, and a wake object.
const (
	// WorkflowRootEnv overrides the agent-workflow state directory (the folder
	// that holds v1/). Tests and isolated runs use it.
	WorkflowRootEnv = "AKAGENT_WORKFLOW_STATE"

	// receiverFresh is how recently a receiver file must have been touched to be
	// read at all: a live receiver rewrites its file about every 20 seconds.
	receiverFresh = 10 * time.Minute
	// maxReceiverFiles bounds how many receiver files are read in one pass.
	maxReceiverFiles = 400
	maxReceiverBytes = 64 << 10
	maxHCTerminals   = 10
	maxHCNameDepth   = 3
)

// Wake states in which the adapter will signal an idle agent about a new
// message. Anything else, including unarmed, unsupported, and gate_unavailable,
// means the agent may not notice a message until its next turn.
var armedWake = map[string]bool{"ready": true, "woke": true}

// HasArmedWake reports whether the exact address has a current armed receiver.
func HasArmedWake(address string) bool {
	listeners, _ := NewListenerFinder().Find(nil)
	for _, listener := range listeners {
		if listener.Addr == address && listener.Listening && !listener.Superseded && armedWake[listener.Wake] {
			return true
		}
	}
	return false
}

// Listener is one inbox receiver registered by the agent inbox adapter.
type Listener struct {
	Addr      string
	CLI       string // Claude Code, Codex, Pi, or the raw client name
	Client    string
	Session   string
	Mode      string
	Host      string
	PID       int
	CLIPID    int
	UpdatedAt time.Time
	ExpiresAt time.Time
	State     string
	Wake      string // wake state; empty when the receiver has none (for example Pi)
	Domain    string
	Root      string
	// TaskID and ExecutionID are set only when the address is the verified
	// sha256 of [host, task, execution] for an execution akagent holds.
	TaskID      string
	ExecutionID string
	Name        string
	NameSource  string // hc_name, task, hc, tab, cli
	// Name candidates, kept so views can show the longer ones: the hc terminal
	// name (what herdr-app shows), the task record title and the hc title.
	HCName, TaskTitle, HCTitle string
	Where                      string
	Listening                  bool
	// HCTerminal is the local hc terminal address (for example t31) this
	// receiver runs under: from the receiver's own hc_terminal field, else from
	// the foreground-pid match. Empty when unknown.
	HCTerminal string
	// SessionKind and ForkSource come from the adapter record: the session kind
	// (for example bg) and the session a --fork-session process resumed from.
	SessionKind, ForkSource string
	// Superseded marks a live receiver hidden behind a newer registration on the
	// same hc terminal; SupersededBy is that survivor's address.
	Superseded   bool
	SupersededBy string
	// AlsoRegistered lists the superseded addresses behind a surviving row.
	AlsoRegistered []string
	// Why says why a receiver is not listening.
	Why string
}

// WakeHeld reports whether the receiver's wake is not armed, so a message may
// wait until the agent's next turn. It is false when no wake state is known.
func (l Listener) WakeHeld() bool { return l.Wake != "" && !armedWake[l.Wake] }

// DiscoveryReport says what discovery could and could not read.
type DiscoveryReport struct {
	Root      string
	Absent    bool // the adapter state directory does not exist
	Scanned   int  // receiver files read
	Malformed int  // receiver files that could not be parsed
}

type receiverFile struct {
	Adapter   string `json:"adapter"`
	CLI       string `json:"cli"`
	PiVersion string `json:"pi_version"`
	Client    struct {
		Name  string `json:"name"`
		Title string `json:"title"`
	} `json:"client"`
	Recipient string `json:"recipient"`
	Host      string `json:"host"`
	PID       int    `json:"pid"`
	CLIPID    int    `json:"cli_pid"`
	Session   string `json:"session"`
	Mode      string `json:"mode"`
	// Optional adapter fields; older receivers omit them.
	HCTerminal        string `json:"hc_terminal"`
	SessionKind       string `json:"session_kind"`
	ForkSourceSession string `json:"fork_source_session"`
	State             string `json:"state"`
	Reason            string `json:"reason"`
	UpdatedAt         int64  `json:"updated_at"`
	ExpiresAt         int64  `json:"expires_at"`
	Wake              *struct {
		State string `json:"state"`
	} `json:"wake"`
}

type cachedName struct {
	at                       time.Time
	name, source, task, exec string
}

// nameCacheTTL is how long a derived name is reused: deriving it reads task and
// execution records.
const nameCacheTTL = time.Minute

// ListenerFinder discovers receivers. The zero value reads the default
// locations; fields are test seams.
type ListenerFinder struct {
	// Home overrides the agent-workflow state directory.
	Home     string
	Now      func() time.Time
	PIDAlive func(pid int) bool
	// HC runs the hc command with a short timeout; nil uses the real one. Return
	// an error when hc is unavailable.
	HC func(args ...string) ([]byte, error)
	// Host is the local short hostname (receivers of other hosts never listen
	// here). Empty means "do not check".
	Host string

	mu        sync.Mutex
	nameCache map[string]cachedName
	hcAt      time.Time
	hcMap     map[int]hcTerminal
	hcAddr    map[string]hcTerminal
	hcDone    bool
}

func (f *ListenerFinder) now() time.Time {
	if f != nil && f.Now != nil {
		return f.Now().UTC()
	}
	return time.Now().UTC()
}

func (f *ListenerFinder) home() string {
	if f != nil && f.Home != "" {
		return f.Home
	}
	if v := os.Getenv(WorkflowRootEnv); v != "" {
		return v
	}
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		h, err := os.UserHomeDir()
		if err != nil || h == "" {
			return ""
		}
		base = filepath.Join(h, ".local", "state")
	}
	return filepath.Join(base, "agent-workflow")
}

func pidAliveDefault(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func (f *ListenerFinder) alive(pid int) bool {
	if f != nil && f.PIDAlive != nil {
		return f.PIDAlive(pid)
	}
	return pidAliveDefault(pid)
}

func shortHost(h string) string {
	if i := strings.IndexByte(h, '.'); i > 0 {
		h = h[:i]
	}
	return strings.ToLower(h)
}

func cliLabel(r receiverFile) string {
	switch strings.ToLower(r.CLI) {
	case "claude":
		return "Claude Code"
	case "codex":
		return "Codex"
	case "":
		if r.PiVersion != "" || strings.Contains(strings.ToLower(r.Adapter), "pi") {
			return "Pi"
		}
		if r.Client.Title != "" {
			return Neutralize(r.Client.Title, 24)
		}
		return "agent"
	}
	return Neutralize(r.CLI, 24)
}

// Find lists the receivers whose files were touched recently, live ones marked
// Listening. It never fails: problems are counted in the report.
func (f *ListenerFinder) Find(st *store.Store) ([]Listener, DiscoveryReport) {
	home := f.home()
	rep := DiscoveryReport{Root: filepath.Join(home, "v1")}
	if home == "" {
		rep.Absent = true
		return nil, rep
	}
	if info, err := os.Stat(rep.Root); err != nil || !info.IsDir() {
		rep.Absent = true
		return nil, rep
	}
	dirs, _ := filepath.Glob(filepath.Join(rep.Root, "*", "*", "receivers", "*"))
	now := f.now()
	type cand struct {
		path string
		mod  time.Time
	}
	newest := map[string]cand{}
	for _, d := range dirs {
		files, _ := filepath.Glob(filepath.Join(d, "*.json"))
		for _, p := range files {
			info, err := os.Stat(p)
			if err != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) > receiverFresh {
				continue
			}
			if c, ok := newest[d]; !ok || info.ModTime().After(c.mod) {
				newest[d] = cand{p, info.ModTime()}
			}
		}
	}
	keys := make([]string, 0, len(newest))
	for k := range newest {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > maxReceiverFiles {
		keys = keys[:maxReceiverFiles]
	}
	host := ""
	if f != nil {
		host = f.Host
	}
	var out []Listener
	for _, k := range keys {
		path := newest[k].path
		data, err := readSmall(path)
		var r receiverFile
		if err != nil || json.Unmarshal(data, &r) != nil || !ValidAddress(r.Recipient) {
			rep.Malformed++
			continue
		}
		rep.Scanned++
		root := filepath.Dir(filepath.Dir(filepath.Dir(path)))
		l := Listener{
			Addr: r.Recipient, CLI: cliLabel(r), Client: Neutralize(r.Client.Name, 40), Session: Neutralize(r.Session, 64), Mode: Neutralize(r.Mode, 16), Host: Neutralize(r.Host, 64),
			PID: r.PID, CLIPID: r.CLIPID, State: Neutralize(r.State, 24), Root: root,
		}
		if r.UpdatedAt > 0 {
			l.UpdatedAt = time.UnixMilli(r.UpdatedAt).UTC()
		}
		if r.ExpiresAt > 0 {
			l.ExpiresAt = time.UnixMilli(r.ExpiresAt).UTC()
		}
		if r.Wake != nil {
			l.Wake = Neutralize(r.Wake.State, 24)
		}
		l.HCTerminal = cleanTerminal(r.HCTerminal, r.Host, host)
		l.SessionKind, l.ForkSource = Neutralize(r.SessionKind, 16), Neutralize(r.ForkSourceSession, 64)
		l.Domain = readDomain(root)
		switch {
		case host != "" && r.Host != "" && shortHost(r.Host) != shortHost(host):
			l.Why = "runs on another host"
		case r.State != "ready":
			l.Why = "receiver " + firstNonEmpty(Neutralize(r.State, 24), "not ready")
		case !l.ExpiresAt.IsZero() && !l.ExpiresAt.After(now):
			l.Why = "receiver registration expired"
		case !f.alive(r.PID):
			l.Why = "receiver process is gone"
		default:
			l.Listening = true
		}
		out = append(out, l)
	}
	f.name(st, out)
	f.locate(out)
	collapse(out, host)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Listening != out[j].Listening {
			return out[i].Listening
		}
		if out[i].Superseded != out[j].Superseded {
			return !out[i].Superseded
		}
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].Addr < out[j].Addr
	})
	return out, rep
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func readSmall(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, maxReceiverBytes)
	n, err := f.Read(buf)
	if err != nil && n == 0 {
		return nil, err
	}
	return buf[:n], nil
}

func readDomain(root string) string {
	data, err := readSmall(filepath.Join(root, "workflow-root.json"))
	if err != nil {
		return ""
	}
	var w struct {
		Domain string `json:"domain"`
	}
	if json.Unmarshal(data, &w) != nil {
		return ""
	}
	return w.Domain
}

// AddressOf is the inbox address of an execution: workflow:v1: followed by the
// sha256 of the compact JSON array [host, task, execution]. Discovery uses it
// only to verify a mapping against a receiver's registered address, never to
// invent one.
func AddressOf(host, task, execution string) string {
	data, _ := json.Marshal([]string{host, task, execution})
	sum := sha256.Sum256(data)
	return "workflow:v1:" + hex.EncodeToString(sum[:])
}

// name derives display names. A receiver maps to an akagent task only when the
// sha256 of [host, task, execution] for an execution akagent holds equals its
// registered address, or when its CLI session id appears in an execution's
// session references. Otherwise it is named from its CLI and session.
func (f *ListenerFinder) name(st *store.Store, ls []Listener) {
	namer := NewNamer(st)
	sessions := map[string]struct{ task, exec string }{}
	sessionsLoaded := false
	loadSessions := func() {
		if sessionsLoaded || st == nil {
			return
		}
		sessionsLoaded = true
		ids, err := st.TaskIDs()
		if err != nil {
			return
		}
		if len(ids) > maxTaskScan {
			ids = ids[len(ids)-maxTaskScan:]
		}
		scanned := 0
		for i := len(ids) - 1; i >= 0 && scanned < maxExecutionScan; i-- {
			scanned++
			exs, err := st.ExecutionIDs(ids[i])
			if err != nil {
				continue
			}
			for _, eid := range exs {
				ex, err := st.ReadExecution(ids[i], eid)
				if err != nil {
					continue
				}
				for _, ref := range ex.SessionReferences {
					if ref.SessionID != "" {
						sessions[ref.SessionID] = struct{ task, exec string }{ids[i], eid}
					}
				}
			}
		}
	}
	for i := range ls {
		l := &ls[i]
		l.Name, l.NameSource = shortLabel(*l), "cli"
		if st == nil {
			continue
		}
		if c, ok := f.cachedName(l.Addr); ok {
			l.Name, l.NameSource, l.TaskID, l.ExecutionID = c.name, c.source, c.task, c.exec
			continue
		}
		defer func(l *Listener) { f.storeName(l) }(l)
		if l.Domain != "" && ValidAddress(l.Domain) && l.Host != "" {
			if exs, err := st.ExecutionIDs(l.Domain); err == nil {
				for _, eid := range exs {
					if AddressOf(l.Host, l.Domain, eid) == l.Addr {
						l.TaskID, l.ExecutionID = l.Domain, eid
						break
					}
				}
			}
		}
		if l.TaskID == "" && l.Session != "" {
			loadSessions()
			if ref, ok := sessions[l.Session]; ok {
				l.TaskID, l.ExecutionID = ref.task, ref.exec
			}
		}
		if l.TaskID != "" {
			if t := namer.title(l.TaskID); t != "" {
				l.TaskTitle = t
				l.Name, l.NameSource = t, SourceTask
			}
		}
	}
}

func shortLabel(l Listener) string {
	id := firstNonEmpty(l.Session, shortTail(l.Addr))
	if len(id) > 8 {
		id = id[:8]
	}
	return l.CLI + " " + id
}

func shortTail(addr string) string {
	if i := strings.LastIndexByte(addr, ':'); i >= 0 {
		return addr[i+1:]
	}
	return addr
}

// locate fills Where from hc when it can tell which terminal runs a receiver's
// CLI process. hc is optional; any failure leaves Where empty.
func (f *ListenerFinder) locate(ls []Listener) {
	any := false
	for _, l := range ls {
		if l.Listening && (l.CLIPID > 0 || l.HCTerminal != "") {
			any = true
		}
	}
	if !any {
		return
	}
	m := f.hcTerminals()
	for i := range ls {
		if !ls[i].Listening {
			continue
		}
		// The adapter's hc_terminal field wins; the foreground pid is the
		// fallback for receivers that do not record it.
		w, ok := hcTerminal{}, false
		if t := ls[i].HCTerminal; t != "" && !strings.Contains(t, "/") {
			w, ok = f.hcByAddress(t)
		}
		if !ok {
			w, ok = m[ls[i].CLIPID]
		}
		if ok {
			ls[i].HCTerminal = w.addr
			ls[i].Where = w.where
			ls[i].HCName, ls[i].HCTitle = w.name, w.title
			if ls[i].NameSource == SourceTask {
				ls[i].TaskTitle = ls[i].Name
			}
			ls[i].Name, ls[i].NameSource = PickName(NameCandidates{HCName: w.name, TaskTitle: ls[i].TaskTitle, HCTitle: w.title, Tab: w.tab, Fallback: ls[i].Name, FallbackSource: ls[i].NameSource})
		}
	}
}

func runHC(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "hc", args...).Output()
}

type hcTerminal struct{ addr, where, name, title, tab string }

// hcTerminals maps a foreground process id to terminal metadata. It is
// cached for half a minute so a 5 second refresh does not spawn hc each time.
func (f *ListenerFinder) hcTerminals() map[int]hcTerminal {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hcDone && f.now().Sub(f.hcAt) < 30*time.Second {
		return f.hcMap
	}
	f.hcDone, f.hcAt, f.hcMap, f.hcAddr = true, f.now(), map[int]hcTerminal{}, map[string]hcTerminal{}
	run := f.HC
	if run == nil {
		run = runHC
	}
	data, err := run("ls", "--json")
	if err != nil {
		return f.hcMap
	}
	var ls struct {
		Terminals []struct {
			Address string `json:"address"`
			State   string `json:"state"`
			Where   string `json:"where"`
		} `json:"terminals"`
	}
	if json.Unmarshal(data, &ls) != nil {
		return f.hcMap
	}
	type hcInfo struct {
		addr, where, name, title, tab, parent string
		pid                                   int
	}
	var infos []hcInfo
	byAddr := map[string]*hcInfo{}
	n := 0
	for _, t := range ls.Terminals {
		if t.State != "live" || strings.Contains(t.Address, "/") || !ValidAddress(t.Address) || n >= maxHCTerminals {
			continue
		}
		n++
		raw, err := run("get", t.Address, "--json")
		if err != nil {
			continue
		}
		var g struct {
			Foreground struct {
				PID int `json:"pid"`
			} `json:"foreground"`
			Name   string            `json:"name"`
			Parent string            `json:"parent"`
			Title  string            `json:"title"`
			Labels map[string]string `json:"labels"`
		}
		if json.Unmarshal(raw, &g) != nil || g.Foreground.PID <= 0 {
			continue
		}
		infos = append(infos, hcInfo{t.Address, firstNonEmpty(g.Labels["where"], t.Where), oneLine(g.Name), g.Title, g.Labels["herdr.tab"], g.Parent, g.Foreground.PID})
		byAddr[t.Address] = &infos[len(infos)-1]
	}
	for _, in := range infos {
		where := hcWherePath(in.where, in.addr, byAddr, func(i *hcInfo) (string, string, string) { return i.name, i.tab, i.parent })
		label := "hc " + in.addr
		if where != "" {
			label += " (" + where + ")"
		}
		term := hcTerminal{in.addr, label, Neutralize(in.name, 64), Neutralize(in.title, 160), Neutralize(in.tab, 160)}
		f.hcMap[in.pid] = term
		f.hcAddr[in.addr] = term
	}
	return f.hcMap
}

// hcWherePath extends a terminal's where label with its hc name and the names
// of its parents, so children that share a herdr tab read apart, for example
// "dev / 🐙 / wake-confirm / wake-probe". A terminal with its own herdr tab
// (label herdr.tab) keeps the plain where. The walk stops at an ancestor that
// has its own tab, no name, or is unknown, revisits nothing, and keeps at most
// maxHCNameDepth names.
func hcWherePath[T any](where, addr string, all map[string]*T, fields func(*T) (name, tab, parent string)) string {
	self, ok := all[addr]
	if !ok {
		return Neutralize(where, 40)
	}
	name, tab, parent := fields(self)
	if tab != "" || name == "" {
		return Neutralize(where, 40)
	}
	names := []string{name}
	seen := map[string]bool{addr: true}
	for len(names) < maxHCNameDepth && parent != "" && !seen[parent] {
		seen[parent] = true
		p, ok := all[parent]
		if !ok {
			break
		}
		pn, ptab, pp := fields(p)
		if ptab != "" || pn == "" {
			break
		}
		names = append([]string{pn}, names...)
		parent = pp
	}
	for i := range names {
		names[i] = Neutralize(names[i], 40)
	}
	return Neutralize(strings.Join(append([]string{where}, names...), " / "), 120)
}

// Recipient is one entry of the message picker: an address, who it is, and
// whether anything is listening on it.
type Recipient struct {
	Addr           string
	Name           string
	NameSource     string // hc_name, task, hc, tab, cli
	CLI            string
	Tag            string // "listening" or "no listener"
	Listening      bool
	Why            string
	Where          string
	Wake           string
	WakeHeld       bool
	Source         string // listener or task-convention
	Task           string
	Status         string // task status for a convention entry
	Tier           int
	At             time.Time
	Session        string
	Mode           string
	PID            int
	AlsoRegistered []string
	// Stale marks a superseded registration (tag stale): a live receiver
	// hidden behind a newer one on the same hc terminal. StaleBy is the
	// surviving address.
	Stale   bool
	StaleBy string
	// Asked is when a task:<id> address last wrote to the operator, within AskedWindow.
	Asked time.Time
	// Machine and Holder are set for a permanent mailbox (Source mailbox): its
	// Tag is the mailbox state and AlsoRegistered lists the rows it stands for.
	Machine string
	Holder  *MailboxHolder
	// Hidden marks a row the send list leaves out: a second row for an agent
	// already listed, a request record, or a finished task nobody reads.
	Hidden bool
}

// Recipient sources.
const (
	SourceListener       = "listener"
	SourceTaskConvention = "task-convention"
	SourceMailbox        = "mailbox"
)

// requestTitle marks a task that records an operator request, not an agent.
const requestTitle = "Request:"

// Tags for a recipient.
const (
	TagListening  = "listening"
	TagNoListener = "no listener"
	// TagAsked marks a task:<id> address that wrote to the operator within
	// AskedWindow and has no registered receiver. Its agent is expected to read
	// the answer from that inbox, so a message to it is not unreachable.
	TagAsked = "asked"
	// TagStale marks a registration superseded by a newer one on the same hc
	// terminal. Nobody is expected to read its inbox.
	TagStale = "stale"
)

// Recipients lists who a message can go to, listening agents first. Every entry
// is tagged: an agent whose registered receiver is live is listening; the
// task:<id> convention entries (task records carry no inbox address) and
// finished tasks with no live receiver are tagged no listener and sort last.
// f may be nil.
func (s *Service) Recipients(f *ListenerFinder) ([]Recipient, DiscoveryReport) {
	if s.guard() != nil {
		return nil, DiscoveryReport{}
	}
	if f == nil {
		f = &ListenerFinder{}
	}
	ls, rep := f.Find(s.Store)
	var out []Recipient
	liveTasks := map[string]bool{}
	type process struct {
		host string
		pid  int
	}
	processRow := map[process]int{}
	addresses := map[string]bool{}
	// Find puts live receivers first and sorts each group newest first.
	for _, l := range ls {
		if addresses[l.Addr] {
			continue
		}
		addresses[l.Addr] = true
		key := process{shortHost(firstNonEmpty(l.Host, f.Host)), l.CLIPID}
		if l.Listening && l.TaskID != "" {
			liveTasks[l.TaskID] = true
		}
		if l.Superseded {
			out = append(out, Recipient{Addr: l.Addr, Name: l.Name, NameSource: l.NameSource, CLI: l.CLI, Tag: TagStale, Where: l.Where, Source: "listener", Task: l.TaskID, At: l.UpdatedAt, Session: l.Session, Mode: l.Mode, PID: l.PID, Stale: true, StaleBy: l.SupersededBy,
				Why: "superseded by a newer registration on the same terminal; nobody reads this inbox"})
			continue
		}
		if key.pid > 0 && key.host != "" {
			if idx, ok := processRow[key]; ok {
				out[idx].AlsoRegistered = addUnique(out[idx].AlsoRegistered, l.Addr)
				continue
			}
			if l.Listening {
				processRow[key] = len(out)
			}
		}
		if l.Listening {
			also := append([]string(nil), l.AlsoRegistered...)
			out = append(out, Recipient{Addr: l.Addr, Name: l.Name, NameSource: l.NameSource, CLI: l.CLI, Tag: TagListening, Listening: true, Where: l.Where, Wake: l.Wake, WakeHeld: l.WakeHeld(), Source: "listener", Task: l.TaskID, At: l.UpdatedAt, Session: l.Session, Mode: l.Mode, PID: l.PID, AlsoRegistered: also})
		}
	}
	var conv []Recipient
	askers := s.RecentAskers()
	for _, sg := range s.Suggest() {
		if liveTasks[sg.Task] {
			continue
		}
		r := Recipient{Addr: sg.Addr, Name: sg.Title, Tag: TagNoListener, Why: "task address convention; no registered receiver", Source: "task-convention", Task: sg.Task, Status: sg.Status, Tier: sg.Tier, At: sg.At,
			Hidden: strings.HasPrefix(sg.Title, requestTitle)}
		if at, ok := askers[sg.Addr]; ok {
			r.Tag, r.Asked, r.Why = TagAsked, at, "wrote to the operator recently; it reads its answer from this inbox"
			delete(askers, sg.Addr)
		}
		conv = append(conv, r)
	}
	// An asker outside the ranked suggestions still counts as reachable.
	extra := make([]string, 0, len(askers))
	for addr := range askers {
		extra = append(extra, addr)
	}
	sort.Strings(extra)
	for _, addr := range extra {
		if live := addresses[addr]; live {
			continue
		}
		conv = append(conv, Recipient{Addr: addr, Name: NewNamer(s.Store).Resolve(addr, "", "").Display, Tag: TagAsked, Why: "wrote to the operator recently; it reads its answer from this inbox", Source: "task-convention", Task: strings.TrimPrefix(addr, "task:"), Asked: askers[addr], At: askers[addr]})
	}
	out = append(out, conv...)
	s.markDuplicates(f, ls, out)
	return append(s.foldMailboxes(s.machineRows(f), ls, out), out...), rep
}

// markDuplicates hides the task:<id> rows that add nothing: the task's agent is
// already listed under the inbox it reads, or the task ended and nobody wrote
// from it lately.
func (s *Service) markDuplicates(f *ListenerFinder, ls []Listener, rows []Recipient) {
	live, sessions := map[string]bool{}, map[string]bool{}
	for _, l := range ls {
		if l.Listening {
			live[l.Addr] = true
			sessions[l.Session] = l.Session != ""
			for _, a := range l.AlsoRegistered {
				live[a] = true
			}
		}
	}
	for _, r := range rows {
		if r.Source == SourceListener {
			for _, a := range r.AlsoRegistered {
				live[a] = true
			}
		}
	}
	own, _ := hostname()
	for i := range rows {
		r := &rows[i]
		if r.Source != SourceTaskConvention {
			continue
		}
		if r.Tag != TagAsked && r.Tier == TierFinished {
			r.Hidden = true
		}
		ids, err := s.Store.ExecutionIDs(r.Task)
		if err != nil {
			continue
		}
		if len(ids) > 8 {
			ids = ids[len(ids)-8:]
		}
		for _, id := range ids {
			if live[AddressOf(firstNonEmpty(f.Host, own), r.Task, id)] {
				r.Hidden = true
			}
			if ex, err := s.Store.ReadExecution(r.Task, id); err == nil {
				for _, ref := range ex.SessionReferences {
					if sessions[ref.SessionID] {
						r.Hidden = true
					}
				}
			}
		}
	}
}

// foldMailboxes hides the rows of the agent that holds each of this machine's
// mailboxes, so that agent has one row, and records them on the mailbox row.
func (s *Service) foldMailboxes(mailboxes []Recipient, ls []Listener, rows []Recipient) []Recipient {
	own, _ := hostname()
	for i := range mailboxes {
		box := &mailboxes[i]
		if box.Holder == nil || !strings.EqualFold(box.Machine, shortHost(own)) {
			continue
		}
		same := map[string]bool{box.Holder.Address: true}
		if task := box.Holder.Task; task != "" {
			same["task:"+task] = true
			for _, l := range ls {
				if l.TaskID == task {
					same[l.Addr] = true
				}
			}
		}
		// A row that stands for one of these addresses stands for all of its own.
		for _, r := range rows {
			group := append([]string{r.Addr}, r.AlsoRegistered...)
			if slices.ContainsFunc(group, func(a string) bool { return same[a] }) {
				for _, a := range group {
					same[a] = true
				}
			}
		}
		for j := range rows {
			if same[rows[j].Addr] {
				rows[j].Hidden = true
			}
		}
		delete(same, box.Addr)
		for a := range same {
			box.AlsoRegistered = append(box.AlsoRegistered, a)
		}
		sort.Strings(box.AlsoRegistered)
	}
	return mailboxes
}

// RecipientIndex returns every fresh receiver keyed by address, for tagging an
// address that came from somewhere else (a thread or an ask sender).
func (s *Service) RecipientIndex(f *ListenerFinder) map[string]Listener {
	if f == nil {
		f = &ListenerFinder{}
	}
	ls, _ := f.Find(s.Store)
	out := map[string]Listener{}
	for _, l := range ls {
		out[l.Addr] = l
	}
	return out
}

// DeliveryState is where a sent message stands.
type DeliveryState struct {
	// State is queued (in the recipient inbox, not yet read), consumed (the
	// receiver's adapter read it), or handled (the recipient acknowledged it).
	State string
	At    time.Time
}

// Delivery states.
const (
	StateQueued   = "queued"
	StateConsumed = "consumed"
	StateHandled  = "handled"
)

// Delivery reads the state of message id in the inbox of to from the store: an
// acknowledgement means handled; an adapter consumed marker (written when the
// receiver reads it) means consumed; otherwise queued. The consumed marker is
// optional adapter data; its absence never fails the lookup.
func (s *Service) Delivery(f *ListenerFinder, id, to string) (DeliveryState, error) {
	own, _ := hostname()
	if bare, _, remote := splitRemote(to, own); remote {
		o, exists, err := s.readOutgoing(id)
		if err != nil || !exists {
			return DeliveryState{}, errors.Join(err, errors.New("no message for another machine has that id"))
		}
		at := o.ClosedAt
		if at.IsZero() {
			at = o.CreatedAt
		}
		return DeliveryState{State: o.State, At: at}, nil
	} else if m := workflowRemote.FindStringSubmatch(bare); m != nil {
		to = m[1]
	}
	m, err := s.Store.ReadMessage(to, id)
	if err != nil {
		return DeliveryState{}, err
	}
	if m.AckedAt != nil {
		return DeliveryState{State: StateHandled, At: m.AckedAt.UTC()}, nil
	}
	if at, ok := f.consumedAt(to, id); ok {
		return DeliveryState{State: StateConsumed, At: at}, nil
	}
	return DeliveryState{State: StateQueued, At: m.CreatedAt.UTC()}, nil
}

func (f *ListenerFinder) consumedAt(addr, id string) (time.Time, bool) {
	if !strings.HasPrefix(addr, "workflow:v1:") {
		return time.Time{}, false
	}
	home := f.home()
	if home == "" {
		return time.Time{}, false
	}
	ah := sha256.Sum256([]byte(addr))
	ih := sha256.Sum256([]byte(id))
	pat := filepath.Join(home, "v1", "*", "*", "consumed", hex.EncodeToString(ah[:]), hex.EncodeToString(ih[:])+".json")
	matches, _ := filepath.Glob(pat)
	for _, p := range matches {
		data, err := readSmall(p)
		if err != nil {
			continue
		}
		var c struct {
			ConsumedAt int64 `json:"consumed_at"`
		}
		if json.Unmarshal(data, &c) != nil {
			continue
		}
		if c.ConsumedAt > 0 {
			return time.UnixMilli(c.ConsumedAt).UTC(), true
		}
		return time.Time{}, true
	}
	return time.Time{}, false
}

// FormatPID is a small helper for detail views.
func FormatPID(pid int) string {
	if pid <= 0 {
		return ""
	}
	return strconv.Itoa(pid)
}

// NewListenerFinder returns a finder for this machine: receivers registered on
// another host are never counted as listening here.
func NewListenerFinder() *ListenerFinder {
	name, _ := hostname()
	return &ListenerFinder{Host: name}
}

func (f *ListenerFinder) cachedName(addr string) (cachedName, bool) {
	if f == nil {
		return cachedName{}, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.nameCache[addr]
	if !ok || f.now().Sub(c.at) > nameCacheTTL {
		return cachedName{}, false
	}
	return c, true
}

func (f *ListenerFinder) storeName(l *Listener) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nameCache == nil {
		f.nameCache = map[string]cachedName{}
	}
	if len(f.nameCache) > 200 {
		f.nameCache = map[string]cachedName{}
	}
	f.nameCache[l.Addr] = cachedName{at: f.now(), name: l.Name, source: l.NameSource, task: l.TaskID, exec: l.ExecutionID}
}

func (f *ListenerFinder) hcByAddress(addr string) (hcTerminal, bool) {
	if f == nil {
		return hcTerminal{}, false
	}
	f.hcTerminals()
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.hcAddr[addr]
	return t, ok
}

// cleanTerminal validates a receiver's hc_terminal. A bare address (t31) or one
// qualified with this machine (machine/t31) is local and returns the bare form.
// A terminal of another machine keeps its qualified form, so it can group
// receivers but is never matched against local hc. Anything else is dropped.
func cleanTerminal(raw, recHost, localHost string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 80 || strings.Count(raw, "/") > 1 {
		return ""
	}
	i := strings.IndexByte(raw, '/')
	if i < 0 {
		if !ValidAddress(raw) {
			return ""
		}
		return raw
	}
	machine, term := raw[:i], raw[i+1:]
	if machine == "" || term == "" || !ValidAddress(machine) || !ValidAddress(term) {
		return ""
	}
	if localHost != "" && shortHost(machine) == shortHost(localHost) {
		return term
	}
	return raw
}

// collapse marks all but one live receiver per (host, hc terminal) as
// superseded, so a /bg fork that keeps its terminal does not show next to the
// stale attached client. The survivor is the newest registration by the record's
// updated_at (ties: address order). A receiver whose session is another's
// fork_source_session on the same terminal is always the superseded one, even
// when its record looks newer. Receivers without a terminal, on other terminals
// or hosts, or not listening, are never touched. ls is modified in place.
func collapse(ls []Listener, localHost string) {
	type key struct{ host, term string }
	groups := map[key][]int{}
	for i, l := range ls {
		if !l.Listening || l.HCTerminal == "" {
			continue
		}
		k := key{shortHost(firstNonEmpty(l.Host, localHost)), l.HCTerminal}
		groups[k] = append(groups[k], i)
	}
	for _, idx := range groups {
		if len(idx) < 2 {
			continue
		}
		sessions := map[string]bool{}
		for _, i := range idx {
			if ls[i].ForkSource != "" {
				sessions[ls[i].ForkSource] = true
			}
		}
		newer := func(a, b int) bool {
			if !ls[a].UpdatedAt.Equal(ls[b].UpdatedAt) {
				return ls[a].UpdatedAt.After(ls[b].UpdatedAt)
			}
			return ls[a].Addr < ls[b].Addr
		}
		best := -1
		for _, i := range idx {
			if ls[i].Session != "" && sessions[ls[i].Session] {
				continue // someone forked from it
			}
			if best < 0 || newer(i, best) {
				best = i
			}
		}
		if best < 0 { // fork cycle: fall back to the newest
			best = idx[0]
			for _, i := range idx {
				if newer(i, best) {
					best = i
				}
			}
		}
		for _, i := range idx {
			if i == best {
				continue
			}
			ls[i].Superseded, ls[i].SupersededBy = true, ls[best].Addr
			ls[best].AlsoRegistered = append(ls[best].AlsoRegistered, ls[i].Addr)
		}
		sort.Strings(ls[best].AlsoRegistered)
	}
}

func addUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}
