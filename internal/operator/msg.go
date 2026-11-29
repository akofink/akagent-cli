package operator

import (
	"bytes"
	"encoding/json"
	"strings"
)

// MsgTag prefixes the JSON body of a thread message. Agents may use it to
// reply to the operator; the operator uses it when sending inside a thread.
// A plain text message with no envelope is accepted too.
const MsgTag = "akagent.msg/v1 "

// MsgEnvelope is the lightweight thread message body.
//
//	akagent.msg/v1 {"thread":"<id>","task":"<task-id>","name":"<label>","text":"..."}
//
// Only text is required. thread groups messages into one conversation; task
// names the akagent task the message is about; name is an optional display
// label the sender wants shown instead of its address. Every field is
// sender-supplied data and is neutralized before display.
type MsgEnvelope struct {
	Thread string `json:"thread,omitempty"`
	Task   string `json:"task,omitempty"`
	Name   string `json:"name,omitempty"`
	Text   string `json:"text"`
}

// MaxNameRunes bounds a sender-supplied display name.
const MaxNameRunes = 40

// EncodeMsg returns the message text carrying env.
func EncodeMsg(env MsgEnvelope) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(env); err != nil {
		return "", &Error{Category: "internal", Message: "Failed to encode the thread message", Recovery: "Retry the command"}
	}
	return MsgTag + strings.TrimRight(buf.String(), "\n"), nil
}

// DecodeMsg parses a message text. For a valid akagent.msg/v1 envelope it
// returns the envelope with sanitized fields; for anything else (plain text, a
// broken envelope, an ask) it returns the whole text as the message text, so a
// reply is never an error. env.Thread and env.Task are cleared when they are
// not valid identifiers.
func DecodeMsg(text string) (MsgEnvelope, bool) {
	if !strings.HasPrefix(text, MsgTag) {
		return MsgEnvelope{Text: text}, false
	}
	var env MsgEnvelope
	if err := json.Unmarshal([]byte(text[len(MsgTag):]), &env); err != nil || strings.TrimSpace(env.Text) == "" {
		return MsgEnvelope{Text: text}, false
	}
	if !ValidAddress(env.Thread) {
		env.Thread = ""
	}
	if !ValidAddress(env.Task) {
		env.Task = ""
	}
	env.Name = strings.TrimSpace(Neutralize(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, env.Name), MaxNameRunes))
	return env, true
}
