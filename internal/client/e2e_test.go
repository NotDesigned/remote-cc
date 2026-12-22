//go:build linux

package client

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"remote-cc/internal/shimcmd"
)

// A development build uploads itself as rcc-shim (shimBinary), and so does
// this test: under that name it is the shim.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "rcc-shim" {
		os.Exit(shimcmd.Main(os.Args))
	}
	embeddedShim = func(string) []byte { return nil }
	os.Exit(m.Run())
}

// fakeServer makes this machine its own server: ssh runs its command here
// with a home of its own, and stand-ins for what needs root (namespaces,
// sshfs: the project directory is the same one anyway). claude is the shell
// script given. It also returns the server's home.
func fakeServer(t *testing.T, claude string) (cfg Config, home string) {
	t.Helper()
	if _, err := os.Stat("/dev/fuse"); err != nil {
		t.Skip("no /dev/fuse here, which the probe asks for")
	}
	d := t.TempDir()
	home = filepath.Join(d, "home")
	bin := filepath.Join(d, "bin")
	for _, p := range []string{home, bin} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range map[string]string{
		"id":         `echo 0`,
		"unshare":    `while [ "${1#-}" != "$1" ] || [ "$1" = private ]; do shift; done; exec "$@"`,
		"nsenter":    `while [ "$1" != -- ]; do shift; done; shift; exec "$@"`,
		"mountpoint": `exit 0`,
		"mount":      `exit 0`,
		"sshfs":      `exec cat >/dev/null`,
		"claude":     claude,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	tg := fakeSSH(t, `HOME="`+home+`" PATH="`+bin+`:$PATH" exec sh -c "$last"`)
	return Config{Target: tg, Account: "work", Dir: t.TempDir()}, home
}

// runCaptured is Run with stdin, and what it printed on stdout and stderr.
func runCaptured(t *testing.T, cfg Config, stdin string) (out, errOut string, code int) {
	t.Helper()
	out, errOut, code, err := tryRun(t, cfg, stdin)
	if err != nil {
		t.Fatalf("%v\nstdout: %s\nstderr: %s", err, out, errOut)
	}
	return out, errOut, code
}

func tryRun(t *testing.T, cfg Config, stdin string) (out, errOut string, code int, err error) {
	t.Helper()
	return captured(t, stdin, func() (int, error) { return Run(cfg) })
}

// captured is f with stdin as this process's, and what it printed.
func captured(t *testing.T, stdin string, f func() (int, error)) (out, errOut string, code int, err error) {
	t.Helper()
	d := t.TempDir()
	file := func(name, content string) *os.File {
		p := filepath.Join(d, name)
		os.WriteFile(p, []byte(content), 0o600)
		f, err := os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	in0, out0, err0 := os.Stdin, os.Stdout, os.Stderr
	defer func() { os.Stdin, os.Stdout, os.Stderr = in0, out0, err0 }()
	os.Stdin, os.Stdout, os.Stderr = file("in", stdin), file("out", ""), file("err", "")
	code, err = f()
	read := func(f *os.File) string {
		f.Seek(0, io.SeekStart)
		b, _ := io.ReadAll(f)
		return string(b)
	}
	return read(os.Stdout), read(os.Stderr), code, err
}

// checkClean fails the test unless the session's directory on the server is
// removed.
func checkClean(t *testing.T, home string) {
	t.Helper()
	var left []string
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if left, _ = filepath.Glob(filepath.Join(home, ".cache/rcc/run/*")); len(left) == 0 {
			return
		}
	}
	t.Errorf("left on the server: %q", left)
}

// A whole session, all of rcc's own parts real: the scripts, the daemon, the
// shim and the agent.
func TestSessionEndToEnd(t *testing.T) {
	cfg, home := fakeServer(t, `
read -r line; echo "stdin: $line"
echo "config: ${CLAUDE_CONFIG_DIR#"$HOME"}"
echo "last argument: $(for a; do :; done; echo "$a")"
"$CLAUDE_CODE_SHELL_PREFIX" 'echo "bash: $PWD"; echo to-stderr >&2; exit 4'; echo "code $?"
exit 3`)
	cfg.ClaudeArgs = []string{"-p", "it's me"}
	out, errOut, code := runCaptured(t, cfg, "hello\n")
	dir, _ := filepath.EvalSymlinks(cfg.Dir)
	want := "stdin: hello\nconfig: /.local/share/rcc/accounts/work\nlast argument: it's me\nbash: " + dir + "\ncode 4\n"
	if out != want || code != 3 || errOut != "to-stderr\n" {
		t.Errorf("code %d\nstdout: %s\nwant: %s\nstderr: %s", code, out, want, errOut)
	}
	checkClean(t, home)
}

// A directory that cannot be mounted ends the session with the reason: the
// project directory, or one of claude's --add-dir.
func TestMountFailureEndsSession(t *testing.T) {
	for _, extra := range []bool{false, true} {
		cfg, home := fakeServer(t, `echo claude ran`)
		bad := cfg.Dir
		if extra {
			bad = t.TempDir()
			cfg.ClaudeArgs = []string{"--add-dir", bad}
		}
		if real, err := filepath.EvalSymlinks(bad); err == nil {
			bad = real
		}
		bin := filepath.Join(filepath.Dir(home), "bin")
		os.WriteFile(filepath.Join(bin, "sshfs"), []byte(`#!/bin/sh
for d; do :; done
[ "$d" != "`+bad+`" ] || { echo "fuse: device not found" >&2; exit 1; }
exec cat >/dev/null
`), 0o755)
		os.WriteFile(filepath.Join(bin, "mountpoint"), []byte("#!/bin/sh\n[ \"$2\" != \""+bad+"\" ]\n"), 0o755)
		out, _, code, err := tryRun(t, cfg, "")
		if err == nil || code != 1 || out != "" || err.Error() != "mounting "+bad+" on the server failed:\nfuse: device not found" {
			t.Errorf("extra %v: code %d, stdout %q, err %v", extra, code, out, err)
		}
		checkClean(t, home)
	}
}

// Claude's Bash runs on the user's computer, its skills are on the server. A
// Bash command that fails over a skill's path says so on stderr, after its own
// output; hooks and MCP servers, which are not Claude's to correct, do not.
func TestFailureNamesServerPath(t *testing.T) {
	const claude = `
skill="$HOME/.claude/skills/s1"; mkdir -p "$skill"; echo text > "$skill/SKILL.md"
bash() { "$CLAUDE_CODE_SHELL_PREFIX" "eval '$1' < /dev/null && pwd -P >| $HOME/cwd" 2>&1; echo "code $?"; }
bash 'echo out; cat ~/.claude/skills/s1/SKILL.md 2>/dev/null'
bash 'cat ~/.claude/skills/s1/SKILL.md 2>/dev/null; true'
bash 'cat ~/.claude/here ~/.claude/none 2>/dev/null'
"$CLAUDE_CODE_SHELL_PREFIX" 'cat ~/.claude/skills/s1/SKILL.md 2>/dev/null' 2>&1; echo "hook $?"
`
	cfg, home := fakeServer(t, claude)
	t.Setenv("HOME", t.TempDir()) // the user's computer
	os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
	for _, h := range []string{home, os.Getenv("HOME")} {
		os.MkdirAll(filepath.Join(h, ".claude"), 0o755)
		os.WriteFile(filepath.Join(h, ".claude", "here"), nil, 0o644)
	}
	out, _, _ := runCaptured(t, cfg, "")
	want := "out\nrcc: this command ran on the user's computer; " + home + "/.claude/skills/s1/SKILL.md is on the server: open it with Read\ncode 1\n" +
		"code 0\ncode 1\nhook 1\n"
	if out != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
}

// The account commands and doctor, their scripts included.
func TestAccountCommandsEndToEnd(t *testing.T) {
	cfg, home := fakeServer(t, `
[ "$*" = "auth status --json" ] && [ -n "$CLAUDE_CODE_OAUTH_TOKEN" ] &&
  { echo '{"loggedIn":true,"authMethod":"oauth_token","email":"me@example.com"}'; exit; }
echo "$* as ${CLAUDE_CONFIG_DIR##*/}"`)
	run := func(stdin, action string) string {
		t.Helper()
		out, errOut, code, err := captured(t, stdin, func() (int, error) { return Account(cfg, action, nil) })
		if code != 0 || err != nil {
			t.Fatalf("%s: code %d, %v\n%s", action, code, err, errOut)
		}
		return out
	}
	if out := run("", "status"); out != "auth status as work\n" {
		t.Errorf("status: %q", out)
	}
	if out := run("tok-1\n", "token"); out != "token saved\n" {
		t.Errorf("token: %q", out)
	}
	if out := run("", "accounts"); !regexp.MustCompile(`(?m)^work +yes +oauth_token +me@example\.com +- +- +yes$`).MatchString(out) {
		t.Errorf("accounts:\n%s", out)
	}
	if out := run("", "token-clear"); out != "token removed\n" {
		t.Errorf("token --clear: %q", out)
	}
	settings := filepath.Join(home, ".local/share/rcc/accounts/work/settings.json")
	os.WriteFile(settings, []byte(`{"statusLine":{"type":"command","command":"`+home+`/.claude/none.sh"}}`), 0o644)
	var doc strings.Builder
	if code, err := Doctor(cfg, &doc); code != 0 || err != nil || !strings.Contains(doc.String(), "none.sh is a path on the server") {
		t.Errorf("doctor: %d %v\n%s", code, err, doc.String())
	}
}
