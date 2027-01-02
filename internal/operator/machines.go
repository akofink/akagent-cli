package operator

// Permanent mailboxes are the addresses that reach a machine's primary (or a
// lead stream) whether or not an agent runs. The watcher that wakes them
// describes each one in a file; akagent only reads them:
//
//	<state-home>/agent-workflow/mailboxes/<primary | lead-<stream>>.json
//	{"schema":1,"kind":"primary"|"lead","name":"<stream, empty for primary>",
//	 "address":"workflow:v1:<64 hex>","state":"awake"|"asleep"|"off",
//	 "live":{"address":"workflow:v1:<64 hex>","task":"<task-id>"},
//	 "updated_at":<unix seconds>}
//
// Other machines' files are fetched over hc in the background and cached, so
// listing never waits for another machine.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Mailbox kinds and states.
const (
	MailboxPrimary = "primary"
	MailboxLead    = "lead"

	StateAwake       = "awake"
	StateAsleep      = "asleep"
	StateOff         = "off"
	StateUnreachable = "unreachable"
)

const (
	maxMailboxes = 40
	// mailboxRefresh is how old a cached view of another machine may be before
	// a refresh asks it again.
	mailboxRefresh = time.Minute

	remoteDir  = "operator-remote"
	remoteFile = "mailboxes.json"

	machineListTimeout = 2 * time.Second
	remoteListSeconds  = "8"
	remoteListTimeout  = 10 * time.Second
)

var (
	workflowBare    = regexp.MustCompile(`^workflow:v1:[0-9a-f]{64}$`)
	workflowRemote  = regexp.MustCompile(`^(workflow:v1:[0-9a-f]{64})@([A-Za-z0-9][A-Za-z0-9._-]*)$`)
	streamName      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	machineNameSafe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// MailboxHolder is the agent that currently holds a mailbox.
type MailboxHolder struct {
	Address string `json:"address"`
	Task    string `json:"task,omitempty"`
}

// Mailbox is one permanent mailbox of one machine.
type Mailbox struct {
	Schema    int            `json:"schema"`
	Kind      string         `json:"kind"`
	Name      string         `json:"name"`
	Address   string         `json:"address"`
	State     string         `json:"state"`
	Live      *MailboxHolder `json:"live,omitempty"`
	UpdatedAt int64          `json:"updated_at"`
}

func (m Mailbox) valid() bool {
	if m.Schema != 1 || !workflowBare.MatchString(m.Address) {
		return false
	}
	switch m.State {
	case StateAwake, StateAsleep, StateOff:
	default:
		return false
	}
	if m.Live != nil && (!ValidAddress(m.Live.Address) || m.Live.Task != "" && !ValidAddress(m.Live.Task)) {
		return false
	}
	switch m.Kind {
	case MailboxPrimary:
		return m.Name == ""
	case MailboxLead:
		return streamName.MatchString(m.Name)
	}
	return false
}

// Label names the mailbox on machine for the operator.
func (m Mailbox) Label(machine string) string {
	if m.Kind == MailboxLead {
		return m.Name + " lead on " + machine
	}
	return "Primary on " + machine
}

func validMailboxes(in []Mailbox) []Mailbox {
	var out []Mailbox
	seen := map[string]bool{}
	for _, m := range in {
		if len(out) < maxMailboxes && m.valid() && !seen[m.Address] {
			seen[m.Address] = true
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Kind == MailboxPrimary) != (out[j].Kind == MailboxPrimary) {
			return out[i].Kind == MailboxPrimary
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (f *ListenerFinder) mailboxDir() string {
	home := f.home()
	if home == "" {
		return ""
	}
	return filepath.Join(home, "mailboxes")
}

// Mailboxes reads this machine's mailbox files. Unreadable ones are skipped.
func (f *ListenerFinder) Mailboxes() []Mailbox {
	dir := f.mailboxDir()
	if dir == "" {
		return nil
	}
	paths, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	var out []Mailbox
	for _, p := range paths {
		if strings.HasPrefix(filepath.Base(p), ".") {
			continue
		}
		data, err := readSmall(p)
		var m Mailbox
		if err == nil && json.Unmarshal(data, &m) == nil {
			out = append(out, m)
		}
	}
	return validMailboxes(out)
}

// Runner runs hc with args and returns its standard output.
type Runner func(ctx context.Context, args ...string) ([]byte, error)

func (s *Service) runHC(ctx context.Context, args ...string) ([]byte, error) {
	if s.HC != nil {
		return s.HC(ctx, args...)
	}
	return exec.CommandContext(ctx, "hc", args...).Output()
}

// Machine is one entry of `hc machine ls`.
type Machine struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Host  string `json:"host"`
	State string `json:"state"`
}

// machines lists the machines hc knows here. It asks only the local hc.
func (s *Service) machines() ([]Machine, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), machineListTimeout)
	defer cancel()
	data, err := s.runHC(ctx, "machine", "ls", "--json")
	var listing struct {
		Machines []Machine `json:"machines"`
	}
	if err != nil || json.Unmarshal(data, &listing) != nil {
		return nil, false
	}
	var out []Machine
	for _, m := range listing.Machines {
		if machineNameSafe.MatchString(m.Name) {
			out = append(out, m)
		}
	}
	return out, true
}

// findMachine matches by hc's name first and then by the host name, and
// refuses an ambiguous name.
func findMachine(list []Machine, name string) (Machine, bool) {
	var byName, byHost []Machine
	for _, m := range list {
		if strings.EqualFold(m.Name, name) {
			byName = append(byName, m)
		} else if strings.EqualFold(shortHost(m.Host), name) {
			byHost = append(byHost, m)
		}
	}
	if len(byName) == 0 {
		byName = byHost
	}
	if len(byName) != 1 {
		return Machine{}, false
	}
	return byName[0], true
}

// splitRemote returns the bare address and machine of a workflow address on
// another machine. own is this machine's host name.
func splitRemote(to, own string) (string, string, bool) {
	m := workflowRemote.FindStringSubmatch(to)
	if m == nil || own != "" && strings.EqualFold(m[2], shortHost(own)) {
		return to, "", false
	}
	return m[1], m[2], true
}

// IsRemoteAddress reports whether to names a workflow inbox on another machine.
func IsRemoteAddress(to string) bool {
	own, _ := hostname()
	_, _, remote := splitRemote(to, own)
	return remote
}

type remoteMachine struct {
	// At is when Mailboxes was read there, Tried when it was last asked.
	At        time.Time `json:"at"`
	Tried     time.Time `json:"tried"`
	Mailboxes []Mailbox `json:"mailboxes"`
}

type remoteCache struct {
	Machines map[string]remoteMachine `json:"machines"`
}

func (s *Service) remoteCache() remoteCache {
	c := remoteCache{}
	if s.Store != nil {
		if data, err := s.Store.ReadOperatorFile(remoteDir, remoteFile); err == nil {
			_ = json.Unmarshal(data, &c)
		}
	}
	if c.Machines == nil {
		c.Machines = map[string]remoteMachine{}
	}
	return c
}

var refreshing sync.Mutex

// RefreshMailboxes asks each connected machine for its mailboxes and caches the
// answers. A machine that keeps no mailbox of its own asks nobody unless force
// is set, and one asked within mailboxRefresh is skipped. It does nothing while
// another refresh of this process runs.
func (s *Service) RefreshMailboxes(f *ListenerFinder, force bool) {
	if s.guard() != nil || s.Store == nil || !refreshing.TryLock() {
		return
	}
	defer refreshing.Unlock()
	if !force {
		if info, err := os.Stat(f.mailboxDir()); err != nil || !info.IsDir() {
			return
		}
	}
	cache := s.remoteCache()
	now := s.now()
	list, ok := s.machines()
	if !ok {
		return
	}
	var due []Machine
	for _, m := range list {
		if m.State == "connected" && !strings.HasPrefix(m.Name, "-") && (force || now.Sub(cache.Machines[m.Name].Tried) >= mailboxRefresh) {
			due = append(due, m)
		}
	}
	if len(due) == 0 {
		return
	}
	results := make([]remoteMachine, len(due))
	var wait sync.WaitGroup
	for i, m := range due {
		wait.Add(1)
		go func() {
			defer wait.Done()
			entry := cache.Machines[m.Name]
			entry.Tried = now
			ctx, cancel := context.WithTimeout(context.Background(), remoteListTimeout)
			defer cancel()
			data, err := s.runHC(ctx, "exec", "--on", m.Name, "--timeout", remoteListSeconds, "--", "akagent", "operator", "mailboxes", "--format", "json")
			var reply struct {
				Mailboxes []Mailbox `json:"mailboxes"`
			}
			if err == nil && json.Unmarshal(data, &reply) == nil && reply.Mailboxes != nil {
				entry.At, entry.Mailboxes = now, validMailboxes(reply.Mailboxes)
			}
			results[i] = entry
		}()
	}
	wait.Wait()
	cache = s.remoteCache()
	for i, m := range due {
		cache.Machines[m.Name] = results[i]
	}
	if data, err := json.Marshal(cache); err == nil {
		_ = s.Store.WriteOperatorFile(remoteDir, remoteFile, data)
	}
}

// machineRows lists one recipient per permanent mailbox: primaries first, this
// machine before the others, then leads in the same order. It reads local files
// and the cache of the other machines, and asks only the local hc whether each
// is connected.
func (s *Service) machineRows(f *ListenerFinder) []Recipient {
	own, _ := hostname()
	own = shortHost(own)
	var primaries, leads []Recipient
	add := func(m Mailbox, machine, addr, state string, at time.Time) {
		r := Recipient{Addr: addr, Name: m.Label(machine), Tag: state, Source: SourceMailbox, Machine: machine, At: at, Holder: m.Live}
		if m.Kind == MailboxPrimary {
			primaries = append(primaries, r)
		} else {
			leads = append(leads, r)
		}
	}
	for _, m := range f.Mailboxes() {
		add(m, own, m.Address, m.State, time.Unix(m.UpdatedAt, 0).UTC())
	}
	cache := s.remoteCache()
	var names []string
	for name, entry := range cache.Machines {
		if len(entry.Mailboxes) > 0 && machineNameSafe.MatchString(name) && !strings.EqualFold(name, own) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) > 0 {
		list, ok := s.machines()
		for _, name := range names {
			machine, found := findMachine(list, name)
			if ok && !found {
				continue // hc no longer lists it: nothing could reach it
			}
			entry := cache.Machines[name]
			for _, m := range validMailboxes(entry.Mailboxes) {
				state := m.State
				if !ok || machine.State != "connected" {
					state = StateUnreachable
				}
				add(m, name, m.Address+"@"+name, state, entry.At)
			}
		}
	}
	return append(primaries, leads...)
}

// mailboxNames maps every known mailbox address to its label.
func (s *Service) mailboxNames(f *ListenerFinder) map[string]string {
	own, _ := hostname()
	own = shortHost(own)
	out := map[string]string{}
	for _, m := range f.Mailboxes() {
		out[m.Address] = m.Label(own)
	}
	for name, entry := range s.remoteCache().Machines {
		for _, m := range validMailboxes(entry.Mailboxes) {
			out[m.Address+"@"+name] = m.Label(name)
		}
	}
	return out
}
