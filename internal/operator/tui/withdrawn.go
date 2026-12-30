package tui

import (
	"slices"

	"github.com/akofink/akagent-cli/internal/operator"
)

// A withdrawn ask leaves the queue at the next refresh. The exception is one the
// operator is reading or typing on: it stays, marked and refusing answers, until
// they leave it, so no typed text is lost and no other ask takes its place.

const (
	withdrawnStatus  = "WITHDRAWN by its sender: it takes no answer; Esc leaves it"
	withdrawnRefusal = "not sent: the ask was withdrawn by its sender"
)

// heldAsk is the id of the ask the current view or prompt is about.
func (m *Model) heldAsk() string {
	view := m.Mode
	switch m.Mode {
	case ModeInput, ModeConfirm:
		switch {
		case m.Mode == ModeConfirm && m.confirmKind == "":
			return m.confirmID
		case m.confirmKind == "send":
			if m.pendingSend.ReplyTo != "" {
				return m.pendingSend.ReplyTo
			}
		case m.inputKind == "text" || m.inputKind == "note":
			return m.inputID
		case m.inputKind == "message" && m.msgReply != "":
			return m.msgReply
		}
		view = m.prevMode
	case ModeHelp:
		view = m.prevMode
	case ModePick:
		view = m.pickBack
	}
	if view == ModeDetail {
		return m.detailKey
	}
	return ""
}

// watchedAsk is the held ask, or else the one under the list cursor.
func (m *Model) watchedAsk() string {
	id := m.heldAsk()
	if id == "" {
		if r, ok := m.selected(); ok && !r.Header && r.Thread == nil {
			id = r.Item.ID
		}
	}
	if _, ok := m.itemByID(id); !ok {
		return ""
	}
	return id
}

// withdrawWatched says that the watched ask was withdrawn and, when it is held,
// keeps it in the listing at its old place.
func (m *Model) withdrawWatched(res *operator.ListResult, id string) {
	held := m.heldAsk() == id
	if m.Mode == ModeConfirm && m.confirmKind == "" && m.confirmID == id {
		m.Mode, m.confirmID = m.prevMode, ""
		held = m.heldAsk() == id
		m.Message = "dismiss cancelled: the ask was withdrawn by its sender"
	}
	i := slices.IndexFunc(m.Items, func(it operator.Item) bool { return it.ID == id })
	if !held {
		if m.withdrawnID != id && m.Message == "" {
			m.Message = "the selected ask was withdrawn by its sender"
		}
		return
	}
	m.withdrawnID = id
	res.Items = slices.Insert(slices.Clone(res.Items), min(i, len(res.Items)), m.Items[i])
}

// gone reports a withdrawn ask that the operator has since left.
func (m *Model) gone(id string) bool { return id == m.withdrawnID && m.heldAsk() != id }

// refuseWithdrawn refuses to act on a withdrawn ask that is still on screen.
func (m *Model) refuseWithdrawn(id string) bool {
	if id == "" || id != m.withdrawnID {
		return false
	}
	m.Message = withdrawnRefusal
	return true
}

func listed(items []operator.Item, id string) bool {
	return slices.ContainsFunc(items, func(it operator.Item) bool { return it.ID == id })
}
