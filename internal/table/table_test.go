package table

import (
	"strings"
	"testing"
)

func TestPrint(t *testing.T) {
	var b strings.Builder
	Print(&b, []string{"HOST", "USER", "NOTE"}, [][]string{{"a-cc", "me", ""}, {"longer-cc", "", "default here"}})
	want := "HOST       USER  NOTE\na-cc       me    -\nlonger-cc  -     default here\n"
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
}

// Chinese characters take two cells of the screen, and the columns still line
// up under their headings.
func TestPrintWideCharacters(t *testing.T) {
	var b strings.Builder
	Print(&b, []string{"NAME", "NODE", "EMAIL"}, [][]string{{"主号（东京）", "🇯🇵 e\u0301", "a@x"}, {"work", "LA", "b@x"}, {"한글ｶﾅ", "🚀", "c@x"}})
	want := "NAME          NODE  EMAIL\n" +
		"主号（东京）  🇯🇵 e\u0301  a@x\n" +
		"work          LA    b@x\n" +
		"한글ｶﾅ        🚀    c@x\n"
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
}
