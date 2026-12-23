// Package operator implements the operator inbox channel as a thin layer over
// the message store. Asks are ordinary messages addressed to the reserved
// operator address; nothing here changes the message store itself.
//
// The functions in this package take a store and a clock and return plain
// values, so a terminal UI can reuse List, Answer, and AckFYI directly.
package operator

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// AskTag prefixes the JSON body of an ask message.
	AskTag = "akagent.ask/v1 "
	// AnswerTag prefixes the JSON body of an answer or expiry reply.
	AnswerTag = "akagent.answer/v1 "

	MaxOptions        = 9
	MaxDetailBytes    = 1024
	MaxEnvelopeBytes  = 8 * 1024
	MaxTitleRunes     = 200
	MaxAnswerTextByte = 4 * 1024
	MaxNoteBytes      = 1024
	// MaxOpenPerSender is the per-sender cap on open asks.
	MaxOpenPerSender = 5
	// MaxVisible is the most pending messages the message store lists.
	MaxVisible = 100
	// WarnPending is the pending count from which list adds a notice.
	WarnPending = 80
	// maxIDLen leaves room for the ans-/exp- prefixes inside the 128 byte ID limit.
	maxIDLen = 120
)

// Option is one selectable answer.
type Option struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// Envelope is the ask body. It deliberately has no wall-clock or relative time
// field, so an identical retry produces byte-identical message text.
type Envelope struct {
	Type        string   `json:"type"`
	Kind        string   `json:"kind"`
	Title       string   `json:"title"`
	Urgency     string   `json:"urgency"`
	Blocking    bool     `json:"blocking"`
	Options     []Option `json:"options,omitempty"`
	Recommended []string `json:"recommended,omitempty"`
	Min         int      `json:"min,omitempty"`
	Max         int      `json:"max,omitempty"`
	Task        string   `json:"task,omitempty"`
	Expires     string   `json:"expires,omitempty"`
	Default     string   `json:"default,omitempty"`
	Dedupe      string   `json:"dedupe,omitempty"`
	Secret      bool     `json:"secret,omitempty"`
	Detail      string   `json:"detail,omitempty"`
}

var (
	// Types are the answer types.
	Types = []string{"confirm", "poll", "multi", "text", "provide", "ack"}
	// Kinds say why the operator is interrupted.
	Kinds = []string{"decision", "approval", "blocked", "fyi", "review"}
	// Urgencies are ordered most urgent first.
	Urgencies = []string{"now", "high", "normal", "low"}

	keyPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,31}$`)
	dedupePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	// relativeExpiry matches the shapes agents tend to type, to give a precise error.
	relativeExpiry = regexp.MustCompile(`^(\+|in )?\d+\s*(s|m|h|d|sec|min|hour|day)s?$`)
)

// Error is a structured, user-presentable operator failure.
type Error struct {
	Category  string
	Message   string
	Retryable bool
	Recovery  string
}

func (e *Error) Error() string { return e.Message }

func usageErr(message, recovery string) *Error {
	return &Error{Category: "usage", Message: message, Recovery: recovery}
}

// SecretGuidance is the recovery text for any secret-flagged ask or answer.
const SecretGuidance = "Secrets must never travel through the message store. Use the credential path instead: the operator provisions the credential in the tool's own credential store or environment out of band, and the agent reads readiness from that tool. Send an ask without a value, such as an ack or confirm that the credential is in place"

func secretErr() *Error {
	return &Error{Category: "secret_refused", Message: "Secret asks and answers are refused by the operator inbox", Recovery: SecretGuidance}
}

func contains(list []string, v string) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

// ParseExpires accepts only an absolute RFC3339 time with an explicit zone and
// returns it normalized to UTC. Relative durations and zoneless or
// wall-clock-derived forms are rejected so retries stay byte-identical.
func ParseExpires(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if relativeExpiry.MatchString(strings.ToLower(raw)) || strings.EqualFold(raw, "now") || strings.EqualFold(raw, "none") {
		return "", usageErr("--expires must be an absolute RFC3339 time, not a relative duration", "Compute the time yourself and pass it, for example --expires 2026-11-29T18:00:00-05:00; relative values would change on every retry")
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return "", usageErr("--expires must be an absolute RFC3339 time with a zone offset", "Use a value such as 2026-11-29T18:00:00-05:00 or 2026-11-29T23:00:00Z")
	}
	return parsed.UTC().Format(time.RFC3339), nil
}

// Validate checks and normalizes an ask envelope and returns its message text.
func (e *Envelope) Validate() (string, error) {
	if e.Secret {
		return "", secretErr()
	}
	if !contains(Types, e.Type) {
		return "", usageErr("Unknown ask type", "Use --type confirm, poll, multi, text, provide, or ack")
	}
	if e.Kind == "" {
		e.Kind = "decision"
		if e.Type == "ack" {
			e.Kind = "fyi"
		}
	}
	if !contains(Kinds, e.Kind) {
		return "", usageErr("Unknown ask kind", "Use --kind decision, approval, blocked, fyi, or review")
	}
	if e.Urgency == "" {
		e.Urgency = "normal"
	}
	if !contains(Urgencies, e.Urgency) {
		return "", usageErr("Unknown urgency", "Use --urgency now, high, normal, or low")
	}
	if strings.TrimSpace(e.Title) == "" || utf8.RuneCountInString(e.Title) > MaxTitleRunes {
		return "", usageErr("--title is required and limited to 200 characters", "Provide a short plain-text title")
	}
	if len(e.Detail) > MaxDetailBytes {
		return "", usageErr("--detail is limited to 1024 bytes", "Shorten the detail or move it to --artifact")
	}
	if e.Kind == "fyi" && e.Blocking {
		return "", usageErr("An fyi ask cannot be blocking", "Drop --blocking or use another kind")
	}
	if e.Type == "ack" && e.Blocking {
		return "", usageErr("An ack ask cannot be blocking", "Use confirm for a blocking question")
	}
	if e.Dedupe != "" && !dedupePattern.MatchString(e.Dedupe) {
		return "", usageErr("--dedupe must be 1 to 64 letters, digits, dots, underscores, plus signs, or hyphens", "Use a short stable key")
	}
	if e.Type == "confirm" && len(e.Options) == 0 {
		e.Options = []Option{{Key: "y", Label: "yes"}, {Key: "n", Label: "no"}}
	}
	switch e.Type {
	case "confirm", "poll", "multi":
		min := 2
		if e.Type == "multi" {
			min = 1
		}
		if len(e.Options) < min || len(e.Options) > MaxOptions {
			return "", usageErr(fmt.Sprintf("A %s ask needs %d through %d --option values", e.Type, min, MaxOptions), "Add --option key=label, at most 9 times")
		}
		seen := map[string]bool{}
		for _, o := range e.Options {
			if !keyPattern.MatchString(o.Key) || strings.TrimSpace(o.Label) == "" || utf8.RuneCountInString(o.Label) > 80 || seen[o.Key] {
				return "", usageErr("Each option needs a unique short key and a label up to 80 characters", "Use --option key=label with keys of letters, digits, dots, underscores, plus signs, or hyphens")
			}
			seen[o.Key] = true
		}
		if e.Type == "confirm" && len(e.Options) != 2 {
			return "", usageErr("A confirm ask has exactly two options", "Use poll for more choices")
		}
		for _, r := range e.Recommended {
			if !seen[r] {
				return "", usageErr("--recommended must name an option key", "Use one of the option keys")
			}
		}
		if e.Type != "multi" && len(e.Recommended) > 1 {
			return "", usageErr("Only a multi ask can recommend several options", "Give one --recommended key")
		}
		if e.Default != "" && e.Default != "none" && !seen[e.Default] {
			return "", usageErr("--default must be an option key or none", "Use one of the option keys")
		}
		if e.Type == "multi" {
			if e.Min < 0 || e.Max < 0 || e.Max > len(e.Options) || (e.Max != 0 && e.Min > e.Max) {
				return "", usageErr("Invalid --min/--max for the option count", "Use 0 <= min <= max <= number of options")
			}
		}
	default:
		if len(e.Options) > 0 || len(e.Recommended) > 0 || e.Min != 0 || e.Max != 0 {
			return "", usageErr("Options, recommended, min, and max apply only to confirm, poll, and multi asks", "Remove them or change --type")
		}
		if e.Default != "" && e.Default != "none" && e.Type != "text" && e.Type != "provide" {
			return "", usageErr("--default is not valid for this type", "Remove --default")
		}
	}
	if e.Default == "none" {
		e.Default = ""
	}
	text, err := e.encode()
	if err != nil {
		return "", err
	}
	return text, nil
}

func (e *Envelope) encode() (string, error) {
	body, err := json.Marshal(e)
	if err != nil {
		return "", &Error{Category: "internal", Message: "Failed to encode the ask envelope", Recovery: "Retry the ask"}
	}
	text := AskTag + string(body)
	if len(text) >= MaxEnvelopeBytes {
		return "", usageErr("The ask envelope must stay under 8 KB", "Shorten the title, labels, or detail")
	}
	return text, nil
}

// DecodeEnvelope parses an ask message text. ok is false for a missing tag,
// invalid JSON, or an envelope that fails structural validation; callers still
// list such messages.
func DecodeEnvelope(text string) (Envelope, bool) {
	if !strings.HasPrefix(text, AskTag) {
		return Envelope{}, false
	}
	var env Envelope
	if err := json.Unmarshal([]byte(text[len(AskTag):]), &env); err != nil {
		return Envelope{}, false
	}
	if !contains(Types, env.Type) {
		return Envelope{}, false
	}
	if env.Urgency == "" {
		env.Urgency = "normal"
	}
	if !contains(Urgencies, env.Urgency) {
		env.Urgency = "normal"
	}
	return env, true
}

// Neutralize makes untrusted text safe to print: control, escape, and
// invisible formatting characters become '?', and the result is capped.
func Neutralize(s string, maxRunes int) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxRunes {
			b.WriteString("...")
			break
		}
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			r = '?'
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// NeutralizeLines is Neutralize for text that may hold numbered steps: line
// breaks are kept and the whole text is capped.
func NeutralizeLines(s string, maxRunes int) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if r := []rune(s); len(r) > maxRunes {
		s = string(r[:maxRunes]) + "..."
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = Neutralize(line, len(line))
	}
	return strings.Join(lines, "\n")
}

func nonIDChars() *regexp.Regexp { return regexp.MustCompile(`[^A-Za-z0-9._+-]+`) }
