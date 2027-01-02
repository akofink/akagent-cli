package operator

import (
	"regexp"
	"strings"

	"github.com/akofink/akagent-cli/internal/store"
)

// Name is a human-friendly label for an address. Raw is always the address
// itself and is shown in detail views and --format json output.
type Name struct {
	// Display is the short label used in lists.
	Display string
	// Full adds the task id when the name came from a task record.
	Full   string
	Raw    string
	Source string // hc_name, task, sender, claimed-task, fallback
	TaskID string
	// Candidates are the other names known for the address, for json output
	// and detail views. Empty fields are unknown.
	Candidates NameCandidates
}

// NameCandidates are the names a live agent can be shown under.
type NameCandidates struct {
	HCName    string `json:"hc_name,omitempty"`
	TaskTitle string `json:"task_title,omitempty"`
	HCTitle   string `json:"hc_title,omitempty"`
	Tab       string `json:"-"`
	// Fallback is the name to keep when no candidate applies, with its source.
	Fallback       string `json:"-"`
	FallbackSource string `json:"-"`
}

// PickName is the one place that orders names for a listening agent: the hc
// terminal name (what herdr-app shows), the task title, the hc terminal title,
// the hc tab, then the fallback (CLI and session). Inputs must already be
// neutralized and truncated.
func PickName(c NameCandidates) (name, source string) {
	switch {
	case c.HCName != "":
		return c.HCName, SourceHCName
	case c.TaskTitle != "":
		return c.TaskTitle, SourceTask
	case c.HCTitle != "":
		return c.HCTitle, "hc"
	case c.Tab != "":
		return c.Tab, "tab"
	}
	return c.Fallback, c.FallbackSource
}

// WithLive applies a live listener's names to n. Only an hc terminal name
// outranks the recorded name, so everything else is left unchanged.
func (n Name) WithLive(l Listener) Name {
	if !l.Listening || l.HCName == "" {
		return n
	}
	n.Candidates = NameCandidates{HCName: l.HCName, TaskTitle: firstNonEmpty(l.TaskTitle, taskTitleOf(n)), HCTitle: l.HCTitle}
	long := firstNonEmpty(l.HCTitle, n.Candidates.TaskTitle)
	n.Display, n.Source = l.HCName, SourceHCName
	n.Full = l.HCName
	if long != "" && long != l.HCName {
		n.Full += " (" + long + ")"
	}
	return n
}

func taskTitleOf(n Name) string {
	if n.Source == SourceTask || n.Source == SourceClaimedTask {
		return n.Display
	}
	return ""
}

// Name sources, strongest first.
const (
	SourceHCName      = "hc_name"      // the hc terminal name of a live listening agent (shown by herdr-app)
	SourceTask        = "task"         // a task:<id> address resolved through the task manifest title
	SourceSender      = "sender"       // the sender supplied name in an akagent.msg/v1 envelope
	SourceClaimedTask = "claimed-task" // the sender named a task in its envelope and that task exists
	SourceFallback    = "fallback"     // derived from the address text only
)

const maxTitleDisplay = 48

// Namer resolves display names. It reads task manifests only for task:<id>
// addresses and for task ids a sender named in an envelope, and caches the
// result for its lifetime. It never invents an address to task mapping:
// akagent task and execution records carry no inbox address, so
// workflow:v1:<hash> addresses are not resolved to a task unless the sender
// says so itself.
type Namer struct {
	Store *store.Store
	cache map[string]string // task id -> title, "" when unknown
	// Mailboxes maps a permanent mailbox address to its label.
	Mailboxes map[string]string
}

// NewNamer returns a namer reading from s (which may be nil).
func NewNamer(s *store.Store) *Namer { return &Namer{Store: s, cache: map[string]string{}} }

func (n *Namer) title(taskID string) string {
	if n == nil || n.Store == nil || taskID == "" {
		return ""
	}
	if t, ok := n.cache[taskID]; ok {
		return t
	}
	title := ""
	if env, err := n.Store.ReadManifest(taskID); err == nil {
		if man, derr := env.DecodeManifest(); derr == nil {
			title = strings.TrimSpace(Neutralize(oneLine(man.Title), maxTitleDisplay))
		}
	}
	n.cache[taskID] = title
	return title
}

func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, s)
}

func (n *Namer) mailbox(addr string) string {
	if n == nil {
		return ""
	}
	return n.Mailboxes[addr]
}

// FallbackName derives a short stable label from the address text alone. An
// address whose last segment is a long opaque value, such as
// workflow:v1:<64 hex characters> or a UUID, becomes "agent <first 8 characters>".
func FallbackName(addr string) string {
	seg := addr
	if i := strings.LastIndexByte(addr, ':'); i >= 0 {
		seg = addr[i+1:]
	}
	if opaqueSegment.MatchString(seg) {
		return "agent " + seg[:8]
	}
	return Neutralize(addr, 64)
}

// opaqueSegment matches a long hash or id with no readable content, such as the
// 64 hex characters of a workflow:v1:<hash> address or a UUID.
var opaqueSegment = regexp.MustCompile(`^[0-9A-Fa-f][0-9A-Fa-f-]{15,}$`)

// Resolve names addr. senderName is the display name the sender supplied (an
// already sanitized envelope field) and claimedTask the task id the sender
// said the conversation is about; both may be empty.
func (n *Namer) Resolve(addr, senderName, claimedTask string) Name {
	out := Name{Raw: addr, Display: FallbackName(addr), Source: SourceFallback}
	out.Full = out.Display
	if label := n.mailbox(addr); label != "" {
		out.Display, out.Full, out.Source = label, label, SourceMailbox
		return out
	}
	if id, ok := strings.CutPrefix(addr, "task:"); ok && id != "" {
		out.TaskID = id
		if t := n.title(id); t != "" {
			out.Display, out.Source = t, SourceTask
			out.Full = t + " (task " + id + ")"
			return out
		}
		out.Display = "task " + id
		out.Full = out.Display
		return out
	}
	if senderName != "" {
		out.Display, out.Full, out.Source = senderName, senderName, SourceSender
		return out
	}
	if claimedTask != "" {
		if t := n.title(claimedTask); t != "" {
			out.Display, out.Source, out.TaskID = t, SourceClaimedTask, claimedTask
			out.Full = t + " (task " + claimedTask + ")"
		}
	}
	return out
}
