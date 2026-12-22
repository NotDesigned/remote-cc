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
