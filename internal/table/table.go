// Package table prints the CLI's lists, all in one form: headings in capitals,
// two spaces between columns, "-" where there is nothing to say.
package table

import (
	"io"
	"strings"
	"unicode"
)

// Print writes rows under head.
func Print(w io.Writer, head []string, rows [][]string) {
	lines := make([][]string, 0, 1+len(rows))
	var widths []int
	for _, r := range append([][]string{head}, rows...) {
		cells := make([]string, len(r))
		for i, c := range r {
			if cells[i] = strings.TrimSpace(c); cells[i] == "" {
				cells[i] = "-"
			}
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], width(cells[i]))
		}
		lines = append(lines, cells)
	}
	var b strings.Builder
	for _, cells := range lines {
		pad := 0
		for i, c := range cells {
			b.WriteString(strings.Repeat(" ", pad) + c)
			pad = widths[i] - width(c) + 2
		}
		b.WriteByte('\n')
	}
	io.WriteString(w, b.String())
}

// width is how many cells of a terminal s takes.
func width(s string) int {
	n := 0
	for _, r := range s {
		switch {
		case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf): // on the character before
		case unicode.Is(wide, r):
			n += 2
		default: // half of a flag, too
			n++
		}
	}
	return n
}

// wide are the characters that take two cells: Chinese, Japanese and Korean
// ones, full-width forms and emoji (East Asian Width W and F, roughly).
var wide = &unicode.RangeTable{
	R16: []unicode.Range16{{0x1100, 0x115f, 1}, {0x2e80, 0x303e, 1}, {0x3041, 0xa4cf, 1}, {0xac00, 0xd7a3, 1},
		{0xf900, 0xfaff, 1}, {0xfe30, 0xfe6f, 1}, {0xff01, 0xff60, 1}, {0xffe0, 0xffe6, 1}},
	R32: []unicode.Range32{{0x1f300, 0x1faff, 1}, {0x20000, 0x3fffd, 1}},
}
