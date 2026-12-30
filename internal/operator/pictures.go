package operator

import (
	"path/filepath"
	"regexp"
	"strings"
)

// Picture is a figure a card shows, for a view that cannot draw it.
type Picture struct{ Name, Description string }

var picturePattern = regexp.MustCompile(`!\[([^\]\n]*)\]\(\s*<?([^)>\s]+)`)

// Pictures lists the figures of the Markdown card an ask's artifact names. A
// card that is not there or is not a bounded regular file lists none.
func Pictures(artifact string) []Picture {
	if !filepath.IsAbs(artifact) || !strings.EqualFold(filepath.Ext(artifact), ".md") {
		return nil
	}
	card, err := readLimited(artifact, maxCardBytes)
	if err != nil {
		return nil
	}
	var pictures []Picture
	for _, match := range picturePattern.FindAllSubmatch(card, maxCopyFigures) {
		pictures = append(pictures, Picture{Neutralize(string(match[2]), 100), Neutralize(string(match[1]), 300)})
	}
	return pictures
}
