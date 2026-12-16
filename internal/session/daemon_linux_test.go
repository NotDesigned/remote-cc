package session

import (
	"slices"
	"testing"
)

// Claude Code gets the daemon's environment with the terminal variables
// replaced by rcc's (only those passable allows, and not empty ones), TERM
// defaulting to xterm-256color in a pseudo-terminal, and without the
// daemon's own marker.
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
		{"variables not on the list", map[string]string{"TERM": "xterm", "CLAUDE_CODE_SHELL_PREFIX": "/x",
			"LD_PRELOAD": "/tmp/x.so", "PATH": "/evil", "HOME": "/evil", daemonChildEnv: "1"},
			[]string{"TERM=xterm"}},
		{"Claude Code's own and credentials", map[string]string{"CLAUDE_CODE_ENTRYPOINT": "sdk-py",
			"MAX_THINKING_TOKENS": "1024", "ANTHROPIC_API_KEY": "k", "CLAUDE_CONFIG_DIR": "/mine"},
			[]string{"CLAUDE_CODE_ENTRYPOINT=sdk-py", "MAX_THINKING_TOKENS=1024", "ANTHROPIC_API_KEY=k", "TERM=xterm-256color"}},
	} {
		got := terminalEnv(base, c.from, false)
		want := append([]string{"PATH=/bin", "HOME=/home/u", "CLAUDE_CONFIG_DIR=/cfg"}, c.want...)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, want)
		}
	}
}

// With pipes there is no terminal: no TERM unless rcc passes one.
func TestTerminalEnvPipe(t *testing.T) {
	got := terminalEnv([]string{"PATH=/bin", "TERM=dumb"}, map[string]string{"LANG": "C.UTF-8"}, true)
	want := []string{"PATH=/bin", "LANG=C.UTF-8"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// What rcc passes on when it stands in for claude.
func TestPassEnv(t *testing.T) {
	environ := []string{"TERM=xterm", "PATH=/bin", "HOME=/h", "CLAUDE_CODE_ENTRYPOINT=sdk-ts", "CLAUDE_CODE_SHELL_PREFIX=/x",
		"CLAUDE_CONFIG_DIR=/c", "ANTHROPIC_MODEL=m", "ANTHROPIC_API_KEY=k", "ANTHROPIC_BASE_URL=http://localhost:1",
		"CLAUDE_CODE_OAUTH_TOKEN=t", "DISABLE_TELEMETRY=1", "CLAUDE_CODE_USE_BEDROCK=1", "EMPTY_ONE=", "CLAUDE_CODE_X="}
	for _, c := range []struct {
		claude, auth bool
		want         []string
	}{
		{false, false, []string{"TERM"}},
		{true, false, []string{"ANTHROPIC_MODEL", "CLAUDE_CODE_ENTRYPOINT", "DISABLE_TELEMETRY", "TERM"}},
		{true, true, []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "ANTHROPIC_MODEL", "CLAUDE_CODE_ENTRYPOINT",
			"CLAUDE_CODE_OAUTH_TOKEN", "DISABLE_TELEMETRY", "TERM"}},
	} {
		var got []string
		for k := range PassEnv(environ, c.claude, c.auth) {
			got = append(got, k)
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("claude=%v auth=%v: got %q, want %q", c.claude, c.auth, got, c.want)
		}
	}
}

func TestRemapPorts(t *testing.T) {
	m := map[int]int{80: 9080, 3456: 3456, 7: 70}
	in := "http://localhost:80/a localhost:8080 [::1]:7 127.0.0.1:3456 example.com:80 127.0.0.1:7x"
	want := "http://localhost:9080/a localhost:8080 [::1]:70 127.0.0.1:3456 example.com:80 127.0.0.1:70x"
	if got := remapPorts(in, m); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
