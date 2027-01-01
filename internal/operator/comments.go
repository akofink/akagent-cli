package operator

import (
	"fmt"
	"strings"
)

// Limits on the comments of one reply. Nothing over them is cut to fit.
const (
	MaxComments      = 20
	MaxQuoteBytes    = 2048
	MaxCommentBytes  = 1024
	MaxCommentsBytes = 5120 // all quotes and texts together
)

// Comment is the operator's free text about a passage quoted from a card.
type Comment struct {
	Quote string `json:"quote"`
	Text  string `json:"text"`
}

// replyNote checks the typed note and the comments of a reply. It returns the
// comments as stored and the note to send: the typed note as given without
// comments, else the typed note followed by a rendering of each comment, so a
// reader of the note alone sees everything.
func replyNote(typed string, comments []Comment) (string, []Comment, error) {
	if len(typed) > MaxNoteBytes {
		return "", nil, usageErr(fmt.Sprintf("--note is %d bytes; the limit is %d", len(typed), MaxNoteBytes), "Shorten the note")
	}
	if len(comments) == 0 {
		return typed, nil, nil
	}
	if len(comments) > MaxComments {
		return "", nil, usageErr(fmt.Sprintf("There are %d comments; the limit is %d", len(comments), MaxComments), "Remove a comment")
	}
	var stored []Comment
	var parts []string
	if note := strings.TrimSpace(typed); note != "" {
		parts = append(parts, note)
	}
	total := 0
	for i, c := range comments {
		c.Quote, c.Text = strings.TrimSpace(c.Quote), strings.TrimSpace(c.Text)
		switch {
		case c.Quote == "" || c.Text == "":
			return "", nil, usageErr(fmt.Sprintf("Comment %d needs both a quote and a text", i+1), `Give each comment as {"quote":"..","text":".."}`)
		case len(c.Quote) > MaxQuoteBytes:
			return "", nil, usageErr(fmt.Sprintf("The quote of comment %d is %d bytes; the limit is %d", i+1, len(c.Quote), MaxQuoteBytes), "Quote a shorter passage")
		case len(c.Text) > MaxCommentBytes:
			return "", nil, usageErr(fmt.Sprintf("The text of comment %d is %d bytes; the limit is %d", i+1, len(c.Text), MaxCommentBytes), "Shorten the comment")
		}
		total += len(c.Quote) + len(c.Text)
		stored = append(stored, c)
		quote := strings.ReplaceAll(strings.ReplaceAll(c.Quote, "\r\n", "\n"), "\r", "\n")
		parts = append(parts, "> "+strings.ReplaceAll(quote, "\n", "\n> ")+"\nComment: "+c.Text)
	}
	if total > MaxCommentsBytes {
		return "", nil, usageErr(fmt.Sprintf("The comment quotes and texts are %d bytes together; the limit is %d", total, MaxCommentsBytes), "Shorten or remove a comment")
	}
	return strings.Join(parts, "\n\n"), stored, nil
}
