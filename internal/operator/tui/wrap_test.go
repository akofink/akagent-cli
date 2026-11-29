package tui

import (
	"math/rand"
	"strings"
	"testing"
)

func nonSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '\n' {
			return -1
		}
		return r
	}, s)
}

func TestWrapFullWordBoundaries(t *testing.T) {
	got := wrapFull("the quick brown fox jumps over the lazy dog", 16)
	want := []string{"the quick brown", "fox jumps over", "the lazy dog"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestWrapFullHardWrapsLongToken(t *testing.T) {
	got := wrapFull("see "+strings.Repeat("x", 45)+" end", 20)
	for _, l := range got {
		if textWidth(l) > 20 {
			t.Fatalf("line too wide: %q", l)
		}
	}
	if nonSpace(strings.Join(got, "")) != "see"+strings.Repeat("x", 45)+"end" {
		t.Fatalf("text lost: %q", got)
	}
	if got[0] != "see" {
		t.Fatalf("a long token starts a fresh line: %q", got)
	}
}

func TestWrapFullKeepsLineBreaksAndBlankLines(t *testing.T) {
	got := wrapFull("one\n\ntwo three", 40)
	if strings.Join(got, "|") != "one||two three" {
		t.Fatalf("%q", got)
	}
	if got := wrapFull("a\r\nb", 10); strings.Join(got, "|") != "a|b" {
		t.Fatalf("crlf: %q", got)
	}
}

func TestWrapFullPreservesAlignmentSpaces(t *testing.T) {
	got := wrapFull(" (*) 1  a  in-place", 40)
	if got[0] != " (*) 1  a  in-place" {
		t.Fatalf("%q", got)
	}
}

func TestWrapFullWideCharacters(t *testing.T) {
	text := strings.Repeat("界", 15) // fifteen double-width characters
	got := wrapFull(text, 20)
	if len(got) != 2 || textWidth(got[0]) != 20 || textWidth(got[1]) != 10 {
		t.Fatalf("wide wrap: %q", got)
	}
	// An odd width never splits a wide character.
	for _, l := range wrapFull(text, 21) {
		if textWidth(l) > 21 {
			t.Fatalf("too wide: %q", l)
		}
	}
	mixed := wrapFull("ab \U0001F600\U0001F600\U0001F600 cd", 7)
	for _, l := range mixed {
		if textWidth(l) > 7 {
			t.Fatalf("emoji line too wide: %q", l)
		}
	}
}

func TestWrapFullNeutralizesControls(t *testing.T) {
	got := strings.Join(wrapFull("a\x1b[2Jb\x07c\u202ed\tz", 40), "\n")
	if strings.ContainsAny(got, "\x1b\x07\u202e\t") {
		t.Fatalf("controls survived: %q", got)
	}
	if !strings.Contains(got, "a?[2Jb?c?d z") {
		t.Fatalf("unexpected neutralization: %q", got)
	}
}

func TestWrapFullProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	alphabet := []rune("ab cd  \n界\U0001F600xyz.-")
	for i := 0; i < 400; i++ {
		var b strings.Builder
		for n := rng.Intn(120); n > 0; n-- {
			b.WriteRune(alphabet[rng.Intn(len(alphabet))])
		}
		w := 6 + rng.Intn(30)
		in := b.String()
		lines := wrapFull(in, w)
		for _, l := range lines {
			if textWidth(l) > w {
				t.Fatalf("w=%d line %q too wide for %q", w, l, in)
			}
		}
		if nonSpace(strings.Join(lines, "")) != nonSpace(in) {
			t.Fatalf("w=%d text changed: %q -> %q", w, in, lines)
		}
	}
}

func TestPreviewEllipsis(t *testing.T) {
	if got := preview("short", 20); got != "short" {
		t.Fatal(got)
	}
	got := preview("a long line\nwith a break that is cut", 12)
	if !strings.HasSuffix(got, Ellipsis) || textWidth(got) > 12 || strings.Contains(got, "\n") {
		t.Fatalf("preview = %q", got)
	}
	if w := textWidth(preview(strings.Repeat("界", 20), 9)); w > 9 {
		t.Fatalf("wide preview width %d", w)
	}
}
