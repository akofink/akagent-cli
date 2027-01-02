package tui

import (
	"strings"
	"testing"
)

// field opens the message field for an address somebody listens on.
func field(t *testing.T, w, h int) (*fixture, *Session) {
	t.Helper()
	f := newFixture(t)
	f.listen("agent:a")
	s := f.session()
	s.M.SetSize(w, h)
	s.M.beginMessage("agent:a", "")
	return f, s
}

// fieldRow is the screen row and text of the field's first line.
func fieldRow(t *testing.T, s *Session, w, h int) int {
	t.Helper()
	for i, l := range strings.Split(render(s, w, h), "\n") {
		if strings.HasPrefix(l, "│ ") {
			return i
		}
	}
	t.Fatalf("no field:\n%s", render(s, w, h))
	return 0
}

func TestEditorMouseSelectionUndo(t *testing.T) {
	_, s := field(t, 80, 24)
	s.keys("hello world")
	y := fieldRow(t, s, 80, 24)
	// A click puts the cursor on that character.
	s.Key(Key{Special: KeyPress, X: 2 + 6, Y: y})
	s.Key(Key{Special: KeyRelease, X: 2 + 6, Y: y})
	s.keys("big ")
	if s.M.input != "hello big world" {
		t.Fatalf("input = %q", s.M.input)
	}
	// A drag selects, and typing replaces the selection.
	s.Key(Key{Special: KeyPress, X: 2, Y: y})
	s.Key(Key{Special: KeyDrag, X: 2 + 5, Y: y})
	s.Key(Key{Special: KeyRelease, X: 2 + 5, Y: y})
	if len(s.M.Highlights()) == 0 {
		t.Fatal("a selection must be highlighted")
	}
	s.keys("HI")
	if s.M.input != "HI big world" {
		t.Fatalf("input = %q", s.M.input)
	}
	s.keys("<C-z>")
	if s.M.input != "hello big world" {
		t.Fatalf("undo = %q", s.M.input)
	}
	s.keys("<C-y>")
	if s.M.input != "HI big world" {
		t.Fatalf("redo = %q", s.M.input)
	}
	s.keys("<End><shift-left><shift-left><BS><Home><Delete>")
	if s.M.input != "I big wor" {
		t.Fatalf("keys = %q", s.M.input)
	}
}

func TestEditorPasteAndNewLines(t *testing.T) {
	f, s := field(t, 80, 24)
	var d Decoder
	// A paste cut across reads stays one paste, and its newlines do not send.
	for _, part := range []string{"\x1b[200~one\rtw", "o\x1b[20", "1~"} {
		for _, k := range d.Feed([]byte(part)) {
			s.Key(k)
		}
	}
	for _, seq := range []string{"\x1b[13;2u", "three", "\x1b[27;2;13~", "four"} {
		for _, k := range d.Feed([]byte(seq)) {
			s.Key(k)
		}
	}
	if s.M.input != "one\ntwo\nthree\nfour" || s.M.Mode != ModeInput {
		t.Fatalf("mode %v input %q", s.M.Mode, s.M.input)
	}
	screen := render(s, 80, 24)
	mustContain(t, screen, "│ one", "│ two", "│ three", "│ four")
	if strings.Count(screen, "three") != 1 {
		t.Fatalf("the draft shows once:\n%s", screen)
	}
	s.keys("<Enter>")
	if msgs, _ := f.st.PendingMessages("agent:a", 10); len(msgs) != 1 {
		t.Fatalf("sent = %+v", msgs)
	}
}

func TestEditorNarrowAndShortScreens(t *testing.T) {
	for _, size := range [][2]int{{40, 12}, {24, 8}, {80, 6}, {200, 50}} {
		w, h := size[0], size[1]
		_, s := field(t, w, h)
		s.keys(strings.Repeat("wrapping words ", 40) + "TAIL")
		screen := render(s, w, h)
		lines := strings.Split(strings.TrimSuffix(screen, "\n"), "\n")
		if len(lines) != h {
			t.Fatalf("%v: %d lines", size, len(lines))
		}
		for _, l := range lines {
			if textWidth(l) > w {
				t.Fatalf("%v: too wide: %q", size, l)
			}
		}
		mustContain(t, screen, "TAIL", "Enter send")
		for _, span := range s.M.Highlights() {
			if span.Line < 0 || span.Line >= h || span.To > w {
				t.Fatalf("%v: highlight off screen: %+v", size, span)
			}
		}
		// The top of a long draft is reachable.
		for i := 0; i < 60; i++ {
			s.keys("<Up>")
		}
		mustContain(t, render(s, w, h), "│ wrapping")
	}
}

type draftBackend struct {
	*fixture
	kept map[string]string
}

func (b draftBackend) Drafts() map[string]string {
	out := map[string]string{}
	for k, v := range b.kept {
		out[k] = v
	}
	return out
}

func (b draftBackend) SaveDrafts(changed map[string]string) error {
	for k, v := range changed {
		if v == "" {
			delete(b.kept, k)
		} else {
			b.kept[k] = v
		}
	}
	return nil
}

func TestDraftSurvivesTheViewAndTheProgram(t *testing.T) {
	f := newFixture(t)
	f.listen("agent:a")
	b := draftBackend{f, map[string]string{}}
	open := func() *Session {
		s := &Session{M: New("akwin", 0), B: b}
		s.M.Now = f.at
		s.Refresh()
		s.M.beginMessage("agent:a", "")
		return s
	}
	s := open()
	s.keys("half a thought<Esc>")
	if b.kept["message:agent:a"] != "half a thought" {
		t.Fatalf("kept = %v", b.kept)
	}
	s = open()
	mustContain(t, render(s, 80, 24), "│ half a thought")
	s.keys("<Enter>")
	s.Refresh()
	if len(b.kept) != 0 {
		t.Fatalf("a sent draft is dropped: %v", b.kept)
	}
}
