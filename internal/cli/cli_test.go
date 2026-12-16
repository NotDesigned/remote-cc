package cli

import (
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"remote-cc/internal/client"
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
		{[]string{"device", "list"}, []string{"-p", "2222", "h"}}, // device commands use the ssh alias only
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

// The table is consistent: options are declared, names are unique, and the
// synopsis or help mentions every option a command takes.
func TestCommandTable(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range commands {
		for _, n := range []string{c.name} {
			if seen[n] {
				t.Errorf("command %q twice", n)
			}
			seen[n] = true
		}
		if c.run == nil {
			t.Errorf("%q has no run", c.name)
		}
		for _, f := range c.flags {
			if flagKinds[f] == 0 {
				t.Errorf("%q: undeclared option %s", c.name, f)
			}
			if !regexp.MustCompile(regexp.QuoteMeta(f) + `([^a-z-]|$)`).MatchString(c.args + "\n" + c.help) {
				t.Errorf("%q: %s is not in its synopsis or help", c.name, f)
			}
		}
	}
}

// cliEnv is every RCC_* variable the CLI reads on the user's computer
// (session, account, rcb, server and update commands). Kept here, not taken
// from internal/docs: that package imports this one.
var cliEnv = []string{"RCC_ACCOUNT", "RCC_PROMPT", "RCC_SHELL", "RCC_RCB_TOKEN", "RCC_EGRESS_TOKEN", "RCC_REPO",
	"RCC_HOST", "RCC_RCB", "RCC_PROFILE", "RCC_FORWARD_AUTH", "RCC_LOCAL_MCP", "RCC_HISTORY_MIRROR", "RCC_REAL_CLAUDE", "RCC_VERBOSE"}

// TestHelpNamesEnv: the help names each variable the CLI reads, and no other.
func TestHelpNamesEnv(t *testing.T) {
	read := map[string]bool{}
	for _, v := range cliEnv {
		read[v] = true
	}
	inHelp := map[string]bool{}
	for _, c := range commands {
		for _, v := range regexp.MustCompile(`\bRCC_[A-Z0-9_]*[A-Z0-9]\b`).FindAllString(c.help, -1) {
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
