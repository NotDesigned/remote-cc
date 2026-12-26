//go:build linux

package session

import (
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Redraws may come together (two outages in a row), and a new size amid one:
// in the end the terminal has rcc's size.
func TestRedrawKeepsSize(t *testing.T) {
	for name, c := range map[string]struct {
		during func(*window)
		want   uint16
	}{
		"a second redraw": {(*window).redraw, 24},
		"a new size":      {func(w *window) { w.resize(Size{Rows: 23, Cols: 80}) }, 23},
	} {
		t.Run(name, func(t *testing.T) {
			master, slave, err := openPTY()
			if err != nil {
				t.Fatal(err)
			}
			defer slave.Close()
			check := func(when string, rows uint16) {
				if ws, _ := unix.IoctlGetWinsize(int(slave.Fd()), unix.TIOCGWINSZ); ws.Row != rows || ws.Col != 80 {
					t.Errorf("%s: %dx%d, want %dx80", when, ws.Row, ws.Col, rows)
				}
			}
			w := &window{master: master}
			defer func() { w.mu.Lock(); master.Close(); w.mu.Unlock() }()
			w.resize(Size{Rows: 24, Cols: 80})
			w.redraw()
			check("in the redraw", 23)
			c.during(w)
			time.Sleep(400 * time.Millisecond)
			check("in the end", c.want)
		})
	}
}
