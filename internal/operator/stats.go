package operator

import (
	"encoding/json"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/akofink/akagent-cli/internal/store"
)

const (
	// MaxStatsAsks bounds how many asks one stats pass keeps in memory.
	MaxStatsAsks = 20000
	// MaxStatsOutcomes bounds how many outcome messages one stats pass keeps.
	MaxStatsOutcomes = 40000
	// MaxStatsSenders is how many senders the stats list.
	MaxStatsSenders = 5
	// StatsNote says what the numbers cover.
	StatsNote = "Only messages still retained in the message store are counted; the window is all retained asks unless --since is given"
)

// SenderStat is one sender's ask count.
type SenderStat struct {
	From     string `json:"from"`
	Name     string `json:"name"`
	Asks     int    `json:"asks"`
	Answered int    `json:"answered"`
}

// Stats summarizes the asks retained in the message store.
type Stats struct {
	// Window is "all retained" or "last <duration>".
	Window string `json:"window"`
	// Oldest is the creation time of the oldest counted ask, empty when none.
	Oldest         string       `json:"oldest"`
	Sent           int          `json:"sent"`
	Open           int          `json:"open"`
	Answered       int          `json:"answered"`
	Dismissed      int          `json:"dismissed"`
	Withdrawn      int          `json:"withdrawn"`
	Expired        int          `json:"expired"`
	ExpiredDefault int          `json:"expired_with_default"`
	Acknowledged   int          `json:"acknowledged"`
	MedianSeconds  *int64       `json:"median_answer_seconds"`
	P90Seconds     *int64       `json:"p90_answer_seconds"`
	Senders        []SenderStat `json:"top_senders"`
	// Truncated is true when a bound stopped the scan early.
	Truncated bool   `json:"truncated"`
	Note      string `json:"note"`
}

type statAsk struct {
	id      string
	from    string
	created time.Time
	acked   *time.Time
	expires time.Time
}

type statOutcome struct {
	kind  string // ans, dis, exp, wd
	from  string
	at    time.Time
	deflt bool
}

var outcomePrefixes = []string{"ans-", "dis-", "exp-", withdrawPrefix}

// Stats counts asks and their outcomes in one bounded streaming pass over the
// message store. since, when positive, keeps only asks created within that
// duration. The result never holds more than MaxStatsAsks asks and
// MaxStatsOutcomes outcome records.
func (s *Service) Stats(since time.Duration) (Stats, error) {
	if err := s.guard(); err != nil {
		return Stats{}, err
	}
	now := s.now()
	var cutoff time.Time
	st := Stats{Window: "all retained", Note: StatsNote, Senders: []SenderStat{}}
	if since > 0 {
		cutoff = now.Add(-since)
		st.Window = "last " + since.String()
	}
	var asks []statAsk
	outcomes := map[string]statOutcome{}
	err := s.Store.ScanMessages(func(m store.Message) bool {
		switch {
		case m.To == s.Address && isAskText(m.Text):
			if !cutoff.IsZero() && m.CreatedAt.Before(cutoff) {
				return true
			}
			if len(asks) >= MaxStatsAsks {
				st.Truncated = true
				return true
			}
			a := statAsk{id: m.ID, from: m.From, created: m.CreatedAt.UTC(), acked: m.AckedAt}
			if env, ok := DecodeEnvelope(m.Text); ok && env.Expires != "" {
				if at, perr := time.Parse(time.RFC3339, env.Expires); perr == nil {
					a.expires = at
				}
			}
			asks = append(asks, a)
		case m.ReplyTo != "":
			for _, p := range outcomePrefixes {
				if m.ID != p+m.ReplyTo {
					continue
				}
				if len(outcomes) >= MaxStatsOutcomes {
					st.Truncated = true
					return true
				}
				o := statOutcome{kind: strings.TrimSuffix(p, "-"), from: m.From, at: m.CreatedAt.UTC()}
				if p == "exp-" {
					var b answerBody
					if strings.HasPrefix(m.Text, AnswerTag) && json.Unmarshal([]byte(m.Text[len(AnswerTag):]), &b) == nil && b.Default != "" {
						o.deflt = true
					}
				}
				outcomes[m.ReplyTo] = prefer(outcomes[m.ReplyTo], o)
				break
			}
		}
		return true
	})
	if err != nil {
		return Stats{}, err
	}
	var waits []int64
	per := map[string]*SenderStat{}
	var oldest time.Time
	for _, a := range asks {
		st.Sent++
		if oldest.IsZero() || a.created.Before(oldest) {
			oldest = a.created
		}
		ss := per[a.from]
		if ss == nil {
			ss = &SenderStat{From: a.from}
			per[a.from] = ss
		}
		ss.Asks++
		o, has := outcomes[a.id]
		if has && o.kind == "wd" && o.from != a.from {
			has = false
		}
		switch {
		case has && o.kind == "ans":
			st.Answered++
			ss.Answered++
			if d := o.at.Sub(a.created); d >= 0 {
				waits = append(waits, int64(d/time.Second))
			} else {
				waits = append(waits, 0)
			}
		case has && o.kind == "dis":
			st.Dismissed++
		case has && o.kind == "exp":
			st.Expired++
			if o.deflt {
				st.ExpiredDefault++
			}
		case has && o.kind == "wd":
			st.Withdrawn++
		case a.acked == nil && !a.expires.IsZero() && !a.expires.After(now):
			st.Expired++
		case a.acked == nil:
			st.Open++
		case !a.expires.IsZero() && !a.expires.After(*a.acked):
			st.Expired++
		default:
			st.Acknowledged++
		}
	}
	if !oldest.IsZero() {
		st.Oldest = oldest.Format(time.RFC3339)
	}
	if len(waits) > 0 {
		sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
		med, p90 := percentile(waits, 50), percentile(waits, 90)
		st.MedianSeconds, st.P90Seconds = &med, &p90
	}
	rows := make([]SenderStat, 0, len(per))
	for _, v := range per {
		rows = append(rows, *v)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Asks != rows[j].Asks {
			return rows[i].Asks > rows[j].Asks
		}
		return rows[i].From < rows[j].From
	})
	if len(rows) > MaxStatsSenders {
		rows = rows[:MaxStatsSenders]
	}
	namer := NewNamer(s.Store)
	for i := range rows {
		rows[i].Name = namer.Resolve(rows[i].From, "", "").Display
	}
	st.Senders = append(st.Senders, rows...)
	return st, nil
}

// prefer keeps the answer over a dismissal, expiry, or withdrawal when a race
// left more than one outcome for an ask.
func prefer(old, next statOutcome) statOutcome {
	rank := map[string]int{"": 0, "wd": 1, "exp": 2, "dis": 3, "ans": 4}
	if rank[next.kind] > rank[old.kind] {
		return next
	}
	return old
}

// percentile is the nearest-rank percentile of sorted values.
func percentile(sorted []int64, p int) int64 {
	rank := int(math.Ceil(float64(p) / 100 * float64(len(sorted))))
	if rank < 1 {
		rank = 1
	}
	return sorted[rank-1]
}

const (
	// AskedWindow is how long a task address that wrote to the operator counts
	// as reachable: its agent is expected to read its inbox for the answer.
	AskedWindow = 24 * time.Hour
	// maxAskers bounds the addresses RecentAskers keeps.
	maxAskers = 200
)

// RecentAskers maps each task:<id> address that sent the operator any message
// within AskedWindow to the time of its latest one. Task records carry no
// inbox address, so an address that just asked is the only sign its agent
// reads that inbox. It scans the message store in one bounded pass and returns
// nothing when the feature is off.
func (s *Service) RecentAskers() map[string]time.Time {
	out := map[string]time.Time{}
	if s.guard() != nil {
		return out
	}
	cutoff := s.now().Add(-AskedWindow)
	_ = s.Store.ScanMessages(func(m store.Message) bool {
		if m.To != s.Address || !strings.HasPrefix(m.From, "task:") || m.CreatedAt.Before(cutoff) {
			return true
		}
		if _, seen := out[m.From]; !seen && len(out) >= maxAskers {
			return true
		}
		if at := m.CreatedAt.UTC(); at.After(out[m.From]) {
			out[m.From] = at
		}
		return true
	})
	return out
}
