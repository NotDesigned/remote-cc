package cli

import (
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"remote-cc/internal/client"
	"remote-cc/internal/remote"
)

func find(t *testing.T, args ...string) *command {
	t.Helper()
	c, rest, noun := lookup(args)
	if c == nil || noun != "" || len(rest) != 0 {
		t.Fatalf("lookup %q: %v %q %q", args, c, rest, noun)
	}
	return c
}

func TestParse(t *testing.T) {
	c := find(t, "server", "user", "add")
	in, err := parse(c, []string{"-vvv", "-p", "22", "--alias", "w", "--key", "a", "-6", "host", "--key", "b", "dir"})
	if err != nil {
		t.Fatal(err)
	}
	if !in.target.Verbose || !reflect.DeepEqual(in.target.Args, []string{"-o", "LogLevel=DEBUG2", "-p", "22", "-6"}) {
		t.Fatalf("target %+v", in.target)
	}
	if in.s("--alias") != "w" || !reflect.DeepEqual(in.l("--key"), []string{"a", "b"}) || !reflect.DeepEqual(in.pos, []string{"host", "dir"}) {
		t.Fatalf("flags %+v", in)
	}

	s := commands[0]
	in, err = parse(s, []string{"--account", "w", "h", "--no-prompt", "--", "--resume", "-x"})
	if err != nil || in.s("--account") != "w" || !in.b("--no-prompt") || !reflect.DeepEqual(in.after, []string{"--resume", "-x"}) {
		t.Fatalf("session: %+v %v", in, err)
	}
	for _, bad := range [][]string{{"--bogus"}, {"-p"}, {"--account"}, {"--purge"}} {
		if _, err := parse(s, bad); err == nil {
			t.Errorf("session accepted %q", bad)
		}
	}
	if in, _ := parse(s, []string{"-v"}); !in.target.Verbose || len(in.target.Args) != 0 {
		t.Fatalf("-v: %+v", in.target)
	}
	if _, err := parse(s, []string{"h", "--help"}); err != errHelp {
		t.Fatalf("--help: %v", err)
	}
}

// Options a command does not take are refused, not silently dropped.
func TestOwnOptionsOnly(t *testing.T) {
	for _, tc := range []struct{ args, line []string }{
		{[]string{"server", "remove"}, []string{"--install-docker", "h"}},
		{[]string{"server", "user", "list"}, []string{"--key", "k", "h"}},
		{[]string{"server", "user", "list"}, []string{"--image", "i", "h"}}, // would do nothing
		{[]string{"server", "update"}, []string{"--data", "/d", "h"}},       // the server knows it
		{[]string{"device", "list"}, []string{"-p", "2222", "h"}},           // device commands use the ssh alias only
		{[]string{"device", "join"}, []string{"-v", "x"}},
		{[]string{"version"}, []string{"--bogus"}},
	} {
		if _, err := parse(find(t, tc.args...), tc.line); err == nil {
			t.Errorf("%q accepted %q", tc.args, tc.line)
		}
	}
}

// serve's -q is its own, not ssh's.
func TestServeQuiet(t *testing.T) {
	in, err := parse(find(t, "serve"), []string{"--listen", "127.0.0.1:0", "-q"})
	if err != nil || !in.b("-q") || len(in.target.Args) != 0 {
		t.Fatalf("%+v %v", in, err)
	}
}

func TestLookup(t *testing.T) {
	for args, want := range map[string]string{
		"server user add root@h alice": "server user add", "device join inv": "device join", "server user rebuild h bob": "server user rebuild", "host list": "host list", "server update --all": "server update", "server list": "server list",
		"account login cc": "account login", "account list cc": "account list", "rcb use p": "rcb use", "server egress h": "server egress",
	} {
		c, _, _ := lookup(strings.Fields(args))
		if c == nil || c.name != want || !strings.HasPrefix(args, c.name) {
			t.Errorf("%q: %v", args, c)
		}
	}
	for _, noun := range []string{"server user", "server", "device", "rcb", "account"} {
		if c, _, n := lookup(append(strings.Fields(noun), "bogus")); c != nil || n != noun {
			t.Errorf("%s bogus: %v %q", noun, c, n)
		}
	}
	// Earlier names are gone, and the new ones they point to exist.
	for old, now := range renamed {
		if c, _, _ := lookup([]string{old, "h"}); c != nil {
			t.Errorf("%s still runs %q", old, c.name)
		}
		if c, rest, n := lookup(strings.Fields(now)); (c == nil || len(rest) != 0) && n != now {
			t.Errorf("%s → %q: no such command", old, now)
		}
	}
	// A host is a session.
	if c, _, n := lookup([]string{"myserver-cc", "."}); c != nil || n != "" {
		t.Errorf("host: %v %q", c, n)
	}
}

// The table is consistent: names are unique, and the help says what every
// argument and option is.
func TestCommandTable(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range commands {
		if seen[c.name] {
			t.Errorf("command %q twice", c.name)
		}
		seen[c.name] = true
		if c.run == nil {
			t.Errorf("%q has no run", c.name)
		}
		if c.group == "" {
			continue // not in the help
		}
		if c.summary == "" {
			t.Errorf("%q has no summary", c.name)
		}
		known := map[string]bool{}
		for _, d := range c.help {
			known[d.name] = true
		}
		opts := map[string]bool{}
		for _, o := range c.opts {
			if opts[o.name] || o.help == "" {
				t.Errorf("%q: option %s twice, or without help", c.name, o.name)
			}
			opts[o.name] = true
			if strings.Contains(c.args, o.name+" "+o.arg) {
				known[o.arg] = true
			}
		}
		for _, w := range regexp.MustCompile(`[A-Z][A-Z-]+`).FindAllString(c.args, -1) {
			if !known[w] {
				t.Errorf("%q: the help does not say what %s is", c.name, w)
			}
		}
	}
}

// The help fits a terminal: no line wraps, and nothing starts with a space
// too many or too few.
func TestHelpLayout(t *testing.T) {
	var all strings.Builder
	usage(&all)
	for _, c := range commands {
		if c.group != "" {
			commandHelp(&all, c)
		}
	}
	for _, l := range strings.Split(all.String(), "\n") {
		if n := utf8.RuneCountInString(l); n > 120 || strings.TrimRight(l, " ") != l {
			t.Errorf("%d characters, or trailing space: %q", n, l)
		}
	}
}

// cliEnv is every RCC_* variable the CLI reads on the user's computer
// (session, account, rcb, server and update commands). Kept here, not taken
// from internal/docs: that package imports this one.
var cliEnv = []string{"RCC_ACCOUNT", "RCC_PROMPT", "RCC_SHELL", "RCC_RCB_TOKEN", "RCC_EGRESS_TOKEN", "RCC_REPO",
	"RCC_HOST", "RCC_RCB", "RCC_PROFILE", "RCC_FORWARD_AUTH", "RCC_HISTORY_MIRROR", "RCC_REAL_CLAUDE", "RCC_VERBOSE"}

// TestHelpNamesEnv: the help names each variable the CLI reads, and no other.
func TestHelpNamesEnv(t *testing.T) {
	read := map[string]bool{}
	for _, v := range cliEnv {
		read[v] = true
	}
	inHelp := map[string]bool{}
	for _, c := range commands {
		var help strings.Builder
		commandHelp(&help, c)
		for _, v := range regexp.MustCompile(`\bRCC_[A-Z0-9_]*[A-Z0-9]\b`).FindAllString(help.String(), -1) {
			inHelp[v] = true
			if !read[v] {
				t.Errorf("%q: help names %s, which the CLI does not read", c.name, v)
			}
		}
	}
	for _, v := range cliEnv {
		if !inHelp[v] {
			t.Errorf("no command's help names %s", v)
		}
	}
}

// sessionTarget: HOST and DIR as given; a missing default is bad usage
// (exit 2), a failed --rcb a failure (exit 1).
func TestSessionTarget(t *testing.T) {
	for _, v := range []string{"XDG_CONFIG_HOME", "HOME", "APPDATA"} { // the config dir on each OS
		t.Setenv(v, t.TempDir())
	}
	t.Setenv("RCC_ACCOUNT", "work")
	t.Chdir(t.TempDir())
	s := commands[0]
	in, _ := parse(s, []string{"-p", "2200", "h", "d"})
	var c client.Config
	if pos, err := sessionTarget(in, &c); err != nil || !reflect.DeepEqual(pos, []string{"h", "d"}) ||
		c.Dest != "h" || !reflect.DeepEqual(c.Args, []string{"-p", "2200"}) || c.Account != "work" {
		t.Fatalf("%q %+v %v", pos, c, err)
	}
	in, _ = parse(s, nil)
	var bad badUsage
	if _, err := sessionTarget(in, &client.Config{}); !errors.As(err, &bad) {
		t.Errorf("no HOST, no rcb use: %v", err)
	}
	in, _ = parse(s, []string{"--rcb", "p", "h"})
	if _, err := sessionTarget(in, &client.Config{}); err == nil || errors.As(err, &bad) {
		t.Errorf("--rcb, not linked: %v", err)
	}
}

// Paths on the server are compared with what Docker says there, which has
// them in their shortest form.
func TestServerPaths(t *testing.T) {
	in := func(o, v string) *invocation {
		return &invocation{pos: []string{"root@h"}, str: map[string]string{o: v}}
	}
	c, err := serverConfig(in("--data", "/srv//rcc/"))
	if err != nil || c.DataDir != "/srv/rcc" {
		t.Errorf("--data: %q %v", c.DataDir, err)
	}
	if c, err = serverConfig(in("--install-dir", "/opt/rcc/")); err != nil || c.InstallDir != "/opt/rcc" {
		t.Errorf("--install-dir: %q %v", c.InstallDir, err)
	}
	for o, v := range map[string]string{"--data": "rcc", "--install-dir": "~/rcc", "--public-host": "https://cc.example.com"} {
		if _, err := serverConfig(in(o, v)); err == nil || !strings.Contains(err.Error(), o) {
			t.Errorf("%s %s: %v", o, v, err)
		}
	}
}

// What is no version, or one that no remote-cc could prove, never gets to the
// server (which is not there: getting that far is another error).
func TestRequireVersionValue(t *testing.T) {
	for v, want := range map[string]int{"": 2, "on": 2, "0.13": 2, "0.13.0-rc1": 2, "0.12.0": 2, "v0.13.0": 1, "1.0.0": 1, "off": 1} {
		in := &invocation{cmd: commands[0], target: remote.Target{SSH: "/nonexistent/ssh"}, pos: []string{"root@h", v}}
		if code := runRequireVersion(in); code != want {
			t.Errorf("%q: exit %d, want %d", v, code, want)
		}
	}
}
