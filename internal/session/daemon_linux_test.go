package session

import (
	"slices"
	"testing"
)

// Claude Code gets the daemon's environment with the terminal variables
// replaced by rcc's (only those on TerminalEnv, and not empty ones), TERM
// defaulting to xterm-256color, and without the daemon's own marker.
func TestTerminalEnv(t *testing.T) {
	base := []string{"PATH=/bin", "HOME=/home/u", "TERM=dumb", "LANG=C", "COLORTERM=truecolor",
		daemonChildEnv + "=1", "CLAUDE_CONFIG_DIR=/cfg"}
	for _, c := range []struct {
		name string
		from map[string]string
		want []string
	}{
		{"rcc's terminal", map[string]string{"TERM": "xterm-kitty", "LANG": "en_US.UTF-8", "TERM_PROGRAM": "kitty"},
			[]string{"TERM=xterm-kitty", "LANG=en_US.UTF-8", "TERM_PROGRAM=kitty"}},
		{"no TERM", map[string]string{"LC_ALL": "C.UTF-8"},
			[]string{"LC_ALL=C.UTF-8", "TERM=xterm-256color"}},
		{"empty TERM and values", map[string]string{"TERM": "", "LANG": "", "COLORTERM": "24bit"},
			[]string{"COLORTERM=24bit", "TERM=xterm-256color"}},
		{"nothing", nil, []string{"TERM=xterm-256color"}},
		{"variables not on the list", map[string]string{"TERM": "xterm", "CLAUDE_CODE_OAUTH_TOKEN": "secret",
			"LD_PRELOAD": "/tmp/x.so", "PATH": "/evil", daemonChildEnv: "1"},
			[]string{"TERM=xterm"}},
	} {
		got := terminalEnv(base, c.from)
		want := append([]string{"PATH=/bin", "HOME=/home/u", "CLAUDE_CONFIG_DIR=/cfg"}, c.want...)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, want)
		}
	}
}
