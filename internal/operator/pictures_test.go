package operator

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestPicturesNamesEachFigureAndItsDescription(t *testing.T) {
	card := filepath.Join(t.TempDir(), "card.md")
	writeCardFile(t, card, "Ship\n\n![The login page](login.png)\n![](<plan.svg>)\n")
	want := []Picture{{"login.png", "The login page"}, {"plan.svg", ""}}
	if got := Pictures(card); !reflect.DeepEqual(got, want) {
		t.Fatalf("pictures: %#v", got)
	}
	if got := Pictures(card + ".gone.md"); got != nil {
		t.Fatalf("a missing card: %#v", got)
	}
}
