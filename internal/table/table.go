// Package table prints the CLI's lists, all in one form: headings in capitals,
// two spaces between columns, "-" where there is nothing to say.
package table

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
)

// Print writes rows under head.
func Print(w io.Writer, head []string, rows [][]string) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, r := range append([][]string{head}, rows...) {
		cells := make([]string, len(r))
		for i, c := range r {
			if cells[i] = strings.TrimSpace(c); cells[i] == "" {
				cells[i] = "-"
			}
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	tw.Flush()
}
