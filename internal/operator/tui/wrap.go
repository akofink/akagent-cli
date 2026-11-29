package tui

import (
	"strings"

	"github.com/akofink/akagent-cli/internal/operator"
)

// Ellipsis marks a one-line preview that was cut.
const Ellipsis = "…"

// textLines splits untrusted multi-line text into display lines: line breaks
// are kept, a carriage return is dropped, a tab becomes a space, and control,
// escape, and invisible formatting characters become '?'.
func textLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	raw := strings.Split(s, "\n")
	out := make([]string, len(raw))
	for i, l := range raw {
		l = strings.ReplaceAll(l, "\t", " ")
		out[i] = operator.Neutralize(l, len(l)+1)
	}
	return out
}

// wrapFull wraps text to at most w cells per line, preserving line breaks,
// breaking at spaces and hard-wrapping a token longer than a line. It never
// drops text and never splits a wide character. Width comes from runeWidth.
func wrapFull(s string, w int) []string {
	if w < 1 {
		w = 1
	}
	var out []string
	for _, line := range textLines(s) {
		out = append(out, wrapLine(line, w)...)
	}
	return out
}

// tokens splits a line into alternating runs of spaces and non-space text.
func tokens(line string) (words, gaps []string) {
	rs := []rune(line)
	for i := 0; i < len(rs); {
		j := i
		for j < len(rs) && rs[j] == ' ' {
			j++
		}
		gap := string(rs[i:j])
		i = j
		for j < len(rs) && rs[j] != ' ' {
			j++
		}
		words = append(words, string(rs[i:j]))
		gaps = append(gaps, gap)
		i = j
	}
	return words, gaps
}

func wrapLine(line string, w int) []string {
	if strings.TrimSpace(line) == "" {
		return []string{""}
	}
	words, gaps := tokens(line)
	var lines []string
	cur, curW := "", 0
	empty := true
	flush := func() {
		lines = append(lines, cur)
		cur, curW, empty = "", 0, true
	}
	for i, word := range words {
		gap := gaps[i]
		if empty {
			// Keep a line's own indentation on its first row only.
			gap = ""
			if len(lines) == 0 {
				gap = gaps[i]
				if textWidth(gap) > w/2 {
					gap = strings.Repeat(" ", w/2)
				}
			}
		}
		for textWidth(word) > w {
			// Hard wrap a token too long for any line.
			if !empty {
				flush()
			}
			rs := []rune(word)
			cut, n := 0, 0
			for cut < len(rs) && n+runeWidth(rs[cut]) <= w {
				n += runeWidth(rs[cut])
				cut++
			}
			if cut == 0 {
				cut = 1
			}
			lines = append(lines, string(rs[:cut]))
			word, gap = string(rs[cut:]), ""
		}
		if empty && textWidth(gap)+textWidth(word) > w {
			gap = ""
		}
		if word == "" {
			continue
		}
		ww := textWidth(word)
		switch {
		case empty:
			cur, curW, empty = gap+word, textWidth(gap)+ww, false
		case curW+textWidth(gap)+ww <= w:
			cur, curW = cur+gap+word, curW+textWidth(gap)+ww
		default:
			flush()
			cur, curW, empty = word, ww, false
		}
	}
	if !empty {
		lines = append(lines, cur)
	}
	if len(lines) == 0 {
		lines = []string{""}
	}
	return lines
}

// preview returns a one-line preview of s in at most w cells, ending with the
// ellipsis marker when cut. Line breaks become spaces. The result is not padded.
func preview(s string, w int) string {
	if w <= 0 {
		return ""
	}
	one := strings.Join(strings.Fields(strings.Join(textLines(s), " ")), " ")
	if textWidth(one) <= w {
		return one
	}
	var b strings.Builder
	n := 0
	for _, r := range one {
		rw := runeWidth(r)
		if n+rw > w-1 {
			break
		}
		b.WriteRune(r)
		n += rw
	}
	return strings.TrimRight(b.String(), " ") + Ellipsis
}

// indentLines prefixes every line.
func indentLines(lines []string, prefix string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = prefix + l
	}
	return out
}
