//go:build linux

package client

import (
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"remote-cc/internal/rcb"
	"remote-cc/internal/remote"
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
	tg := fakeSSH(t, `unset TMPDIR; HOME="`+home+`" PATH="`+bin+`:$PATH" exec sh -c "$last"`)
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
echo "config: ${CLAUDE_CONFIG_DIR#"$HOME"}, remote-cc $RCC_CLIENT_VERSION"
echo "last argument: $(for a; do :; done; echo "$a")"
"$CLAUDE_CODE_SHELL_PREFIX" 'echo "bash: $PWD"; echo to-stderr >&2; exit 4'; echo "code $?"
exit 3`)
	cfg.ClaudeArgs, cfg.Version = []string{"-p", "it's me"}, "v1.2.3"
	out, errOut, code := runCaptured(t, cfg, "hello\n")
	dir, _ := filepath.EvalSymlinks(cfg.Dir)
	want := "stdin: hello\nconfig: /.local/share/rcc/accounts/work, remote-cc 1.2.3\nlast argument: it's me\nbash: " + dir + "\ncode 4\n"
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

// Two sessions of one project, whose directories the server does not have. The
// end of the one that started first takes nothing from the other. With real
// mounts: this machine's own namespace is the computer, and the server's shows
// an empty directory where the project is; sshfs' stand-in mounts a tmpfs.
func TestSessionEndKeepsOthersMounts(t *testing.T) {
	const inside = "RCC_TEST_IN_NAMESPACE"
	if os.Getenv(inside) == "" {
		if err := exec.Command("unshare", "-rm", "true").Run(); err != nil {
			t.Skipf("no user namespaces here: %v", err)
		}
		cmd := exec.Command("unshare", "-rm", os.Args[0], "-test.run", "^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), inside+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	pc := t.TempDir()
	cfg, home := fakeServer(t, `
wait_for() { while [ ! -e "$HOME/$1" ]; do sleep 0.02; done; }
if [ "$1" = first ]; then : > "$HOME/first-runs"; wait_for second-runs; exit; fi
: > "$HOME/second-runs"; wait_for first-ended
cat "`+pc+`/me/proj/file" "`+pc+`/lib/file" > "$HOME/seen" 2>&1`)
	bin := filepath.Join(filepath.Dir(home), "bin")
	for _, name := range []string{"unshare", "nsenter", "mountpoint", "mount"} {
		os.Remove(filepath.Join(bin, name)) // the real ones
	}
	os.WriteFile(filepath.Join(bin, "sshfs"), []byte(`#!/bin/sh
for d; do :; done
mount -t tmpfs none "$d" && echo "$d" > "$d/file" && exec cat >/dev/null
`), 0o755)
	server := exec.Command("unshare", "-m", "sh", "-c", `mount -t tmpfs none "$1" && echo ready && exec sleep 300`, "sh", pc)
	ready, _ := server.StdoutPipe()
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { server.Process.Kill(); server.Wait() }()
	io.ReadFull(ready, make([]byte, 6))
	ssh := filepath.Join(t.TempDir(), "ssh")
	os.WriteFile(ssh, []byte(fmt.Sprintf("#!/bin/sh\nexec nsenter -t %d -m -- %s \"$@\"\n", server.Process.Pid, cfg.SSH)), 0o755)
	cfg.SSH, cfg.Dir, cfg.NoPrompt = ssh, filepath.Join(pc, "me", "proj"), true
	os.MkdirAll(cfg.Dir, 0o755)
	os.MkdirAll(filepath.Join(pc, "lib"), 0o755)

	run := func(name string) chan error {
		c, done := cfg, make(chan error, 1)
		c.ClaudeArgs = []string{name, "--add-dir", filepath.Join(pc, "lib")}
		go func() { _, err := Run(c); done <- err }()
		return done
	}
	poll := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("no " + what)
			}
		}
	}
	first := run("first")
	poll("first session", func() bool { _, err := os.Stat(filepath.Join(home, "first-runs")); return err == nil })
	second := run("second")
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	poll("end of the first", func() bool { left, _ := filepath.Glob(filepath.Join(home, ".cache/rcc/run/*")); return len(left) == 1 })
	os.WriteFile(filepath.Join(home, "first-ended"), nil, 0o644)
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	seen, _ := os.ReadFile(filepath.Join(home, "seen"))
	if want := pc + "/me/proj\n" + pc + "/lib\n"; string(seen) != want {
		t.Errorf("the second session saw:\n%s\nwant:\n%s", seen, want)
	}
	checkClean(t, home)
}

// Claude is told that the directories added with --add-dir are the user's, as
// the project is.
func TestPromptNamesAddedDirectories(t *testing.T) {
	cfg, _ := fakeServer(t, `printf '%s\n' "$2" | grep "project directory"`)
	dir, _ := filepath.EvalSymlinks(cfg.Dir)
	lib, _ := filepath.EvalSymlinks(t.TempDir())
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, dir + " is the user's project directory, mounted on the server at the same path: Read, Edit, Write, Glob and Grep inside it act on the user's files. Outside it, "},
		{[]string{"--add-dir", lib}, dir + " is the user's project directory, mounted on the server at the same path together with " + lib + ": Read, Edit, Write, Glob and Grep inside them act on the user's files. Outside them, "},
	} {
		cfg.ClaudeArgs = c.args
		if out, _, _ := runCaptured(t, cfg, ""); !strings.HasPrefix(out, "- "+c.want) {
			t.Errorf("%q: got\n%s\nwant\n%s", c.args, out, c.want)
		}
	}
}

// Files that claude's arguments name may be larger than one argument (128
// KiB on Linux) or one frame may be; remote-cc's prompt goes before the
// user's.
func TestLargeArgumentFiles(t *testing.T) {
	cfg, home := fakeServer(t, `
for a; do
  case $last in
  --append-system-prompt-file) head -n 1 "$a"; tail -c 9 "$a"; [ "$(wc -c < "$a")" -gt 200000 ] && echo large ;;
  --system-prompt-file) wc -c < "$a"; cksum < "$a" ;;
  esac
  last=$a
done`)
	long, huge := strings.Repeat("more\n", 40000), strings.Repeat("0123456789abcde\n", 100000)
	write(t, cfg.Dir+"/append.md", long+"the end\n")
	write(t, cfg.Dir+"/system.md", huge)
	sum, err := exec.Command("sh", "-c", `cksum < "$1"`, "sh", cfg.Dir+"/system.md").Output()
	if err != nil {
		t.Fatal(err)
	}
	cfg.ClaudeArgs = []string{"-p", "--append-system-prompt-file", "append.md", "--system-prompt-file", "system.md"}
	out, errOut, code := runCaptured(t, cfg, "")
	if want := "# remote-cc\n\nthe end\nlarge\n" + fmt.Sprintln(len(huge)) + string(sum); out != want || code != 0 {
		t.Errorf("code %d, got:\n%s\nwant:\n%s\nstderr: %s", code, out, want, errOut)
	}
	checkClean(t, home)
}

// Claude's Bash runs on the user's computer, its skills are on the server. A
// Bash command that fails over a skill's path says so on stderr, after its own
// output; hooks and MCP servers, which are not Claude's to correct, do not.
func TestFailureNamesServerPath(t *testing.T) {
	const claude = `
skill="$HOME/.claude/skills/s1"; mkdir -p "$skill"; echo text > "$skill/SKILL.md"
touch "$skill/setup"
bash() { "$CLAUDE_CODE_SHELL_PREFIX" "{ test -x \$HOME/.claude/skills/s1/setup || :; } && eval '$1' < /dev/null && pwd -P >| $HOME/cwd" 2>&1; echo "code $?"; }
bash 'echo out; cat ~/.claude/skills/s1/SKILL.md 2>/dev/null'
bash 'cat ~/.claude/skills/s1/SKILL.md 2>/dev/null; true'
bash 'cat ~/.claude/here ~/.claude/none 2>/dev/null'
bash 'cat /no/such/file 2>/dev/null'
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
		"code 0\ncode 1\ncode 1\nhook 1\n"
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

// Where the deployer requires an exit, nothing that needs the network starts
// without --rcb, and rcc says what to do instead; the rest works as before.
func TestExitRequired(t *testing.T) {
	cfg, home := fakeServer(t, `echo "claude ran: $*"`)
	// The probe's fact, after another one.
	os.WriteFile(filepath.Join(filepath.Dir(home), "bin", "hostname"), []byte("#!/bin/sh\necho cc; echo exit_required=1\n"), 0o755)
	account := func(action string) func() (int, error) {
		return func() (int, error) { return Account(cfg, action, nil) }
	}
	for name, c := range map[string]struct {
		run     func() (int, error)
		command string
	}{
		"session":     {func() (int, error) { return Run(cfg) }, "--rcb PROFILE test"},
		"login":       {account("login"), "account login --rcb PROFILE test"},
		"setup-token": {account("setup-token"), "account setup-token --rcb PROFILE test"},
	} {
		out, _, code, err := captured(t, "", c.run)
		if err == nil || code != 1 || out != "" {
			t.Errorf("%s: code %d, stdout %q, err %v", name, code, out, err)
			continue
		}
		for _, want := range []string{"requires an exit", "\n       " + remote.Prog + " " + c.command + "\n", " rcb login URL ", " rcb use PROFILE test "} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: no %q in: %v", name, want, err)
			}
		}
	}
	if out, _, code, err := captured(t, "", account("status")); err != nil || code != 0 || out != "claude ran: auth status\n" {
		t.Errorf("status: code %d, %q, %v", code, out, err)
	}
	var doc strings.Builder
	if code, err := Doctor(cfg, &doc); err != nil || code != 0 || !strings.Contains(doc.String(), "warning: this server requires an exit") {
		t.Errorf("doctor: %d %v\n%s", code, err, doc.String())
	}
	if err := (&session{cfg: Config{RCB: &rcb.Profile{ID: "p"}}, facts: map[string]string{"exit_required": "1"}}).needsExit(""); err != nil {
		t.Errorf("with --rcb: %v", err)
	}
}

// The grant for the profile's node reaches the account commands' claude, and
// never stands in the arguments of ssh, which every user of this computer can
// read.
func TestAccountGrantNotOnCommandLine(t *testing.T) {
	cfg, home := fakeServer(t, "")
	bin := filepath.Join(filepath.Dir(home), "bin")
	os.WriteFile(filepath.Join(bin, "unshare"), []byte("#!/bin/sh\necho \"grant $RCC_EGRESS_GRANT\"\n"), 0o755)
	args := filepath.Join(t.TempDir(), "args")
	ssh := filepath.Join(t.TempDir(), "ssh")
	os.WriteFile(ssh, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+args+"'\nexec '"+cfg.SSH+"' \"$@\"\n"), 0o755)
	cfg.SSH, cfg.Account = ssh, ""
	cfg.RCB = &rcb.Profile{ID: "p-1", Name: "Work", Email: "me@example.com", Node: &rcb.Node{ID: "n", Name: "LA"},
		Exit: &rcb.Exit{IP: "203.0.113.7", TimeZone: "UTC"}}
	cfg.RCBLink, _ = fakeRCB(t, "203.0.113.7")
	for i, action := range []string{"status", "logout", "setup-token", "login"} {
		out, errOut, code, err := captured(t, "", func() (int, error) { return Account(cfg, action, nil) })
		if want := fmt.Sprintf("grant g%d\n", i+1); out != want || code != 0 || err != nil {
			t.Errorf("%s: code %d, %v, stdout %q, want %q\n%s", action, code, err, out, want, errOut)
		}
	}
	b, _ := os.ReadFile(args)
	scripts := regexp.MustCompile(`printf %s ([A-Za-z0-9+/=]+) `).FindAllStringSubmatch(string(b), -1)
	if len(scripts) == 0 {
		t.Fatalf("no scripts in ssh's arguments: %.300s", b)
	}
	for _, m := range scripts {
		if script, _ := base64.StdEncoding.DecodeString(m[1]); regexp.MustCompile(`'g[0-9]'`).Match(script) {
			t.Errorf("a grant in ssh's arguments: %s", regexp.MustCompile(`(?m)^RCB_GRANT.*$`).Find(script))
		}
	}
	if left, _ := filepath.Glob(filepath.Join(home, ".cache/rcc/grant.*")); len(left) != 0 {
		t.Errorf("left on the server: %q", left)
	}
}

// bash355 is a Bash command as Claude Code 2.1.355 hands it over, with its
// config directory at ~/.claude on the server (home).
func bash355(t *testing.T, home, command string) string {
	t.Helper()
	b, err := os.ReadFile("../shim/testdata/bash-2.1.355")
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Replace(string(b), "'cat /etc/claude-code/managed-settings.json'", "'"+strings.ReplaceAll(command, "'", `'"'"'`)+"'", 1)
	return strings.ReplaceAll(s, "/root/.claude", home+"/.claude")
}

// Claude Code's rm check, a script on the server, works on the user's
// computer: for rm there, and for this user's home directory.
func TestRmGuard(t *testing.T) {
	cfg, home := fakeServer(t, `
for f in "$HOME"/cmd*; do "$CLAUDE_CODE_SHELL_PREFIX" "$(cat "$f")" 2>&1; echo "code $?"; done
ls "$(dirname "${RCC_SOCK#unix:}")" | grep rm-guard`)
	pc := filepath.Join(t.TempDir(), "it's me")
	t.Setenv("HOME", pc)
	os.MkdirAll(pc, 0o755)
	guard := filepath.Join(home, ".claude/rm-guard/fdb0a51bbfa1076ab253933f23a8d0b6")
	os.MkdirAll(guard, 0o755)
	os.WriteFile(filepath.Join(guard, "rm"), []byte(`#!/bin/sh
left=`+home+`
own=`+filepath.Dir(guard)+`
[ "$#:${1-}" != 1:-f ] || exit 0
[ "$2" != "$left" ] || { echo "refused; own rm: $([ "$0" = "$own/fdb0a51bbfa1076ab253933f23a8d0b6/rm" ] && echo yes)"; exit 1; }
exec /bin/rm "$@"
`), 0o755)
	os.WriteFile(filepath.Join(home, "cmd1"), []byte(bash355(t, home, "touch a; rm -f a && ls")), 0o644)
	os.WriteFile(filepath.Join(home, "cmd2"), []byte(bash355(t, home, `case $(command -v rm) in "`+home+`"*) echo server; esac; rm -rf ~`)), 0o644)
	out, _, _ := runCaptured(t, cfg, "")
	if want := "code 0\nrefused; own rm: yes\ncode 1\nrm-guard-fdb0a51bbfa1076ab253933f23a8d0b6\n"; out != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
	if _, err := os.Stat(pc); err != nil {
		t.Error("the home directory is gone")
	}
}

// TestBashWithClaude runs real Claude Code (RCC_TEST_CLAUDE) in a session:
// the server-path line and the rm check with the commands it really makes.
// Set TMPDIR to a directory outside /tmp, with a short name (a socket goes
// there): Claude Code has no rm check when its config directory is a
// temporary one.
func TestBashWithClaude(t *testing.T) {
	claude := os.Getenv("RCC_TEST_CLAUDE")
	if claude == "" {
		t.Skip("set RCC_TEST_CLAUDE")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	results := filepath.Join(t.TempDir(), "results")
	mock := exec.Command("python3", "-I", "../../test/mockapi.py", "--listen", addr, "--log", results,
		"--command", "cat /etc/claude-code/managed-settings.json",
		"--command", `ls ~/.claude/skills`,
		"--command", "touch a b; rm a; ls",
		"--command", `sh ./clean.sh`) // Claude Code does not see this rm, only its check does
	if err := mock.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mock.Process.Kill(); mock.Wait() })
	time.Sleep(500 * time.Millisecond)
	cfg, home := fakeServer(t, `export IS_SANDBOX=1 ANTHROPIC_BASE_URL=http://`+addr+` ANTHROPIC_API_KEY=sk-ant-test CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
exec "`+claude+`" "$@"`)
	os.MkdirAll(filepath.Join(home, ".claude/skills/s"), 0o755)
	pc := t.TempDir()
	t.Setenv("HOME", pc)
	os.WriteFile(filepath.Join(cfg.Dir, "clean.sh"), []byte("rm -rf \"$HOME\"\n"), 0o644)
	cfg.ClaudeArgs = []string{"-p", "go", "--dangerously-skip-permissions"}
	out, errOut, code := runCaptured(t, cfg, "")
	b, _ := os.ReadFile(results)
	res := strings.Split(strings.TrimSpace(string(b)), "\n")
	t.Logf("code %d\n%s\n%s\n%s", code, out, errOut, b)
	if len(res) != 4 {
		t.Fatalf("%d results", len(res))
	}
	for i, want := range []string{"No such file", home + "/.claude/skills is on the server", `b\nclean.sh"`, "this rm was refused"} {
		if !strings.Contains(res[i], want) || (i != 1 && strings.Contains(res[i], "on the server")) {
			t.Errorf("result %d: %s, want %q", i+1, res[i], want)
		}
	}
	if _, err := os.Stat(pc); err != nil {
		t.Error("the home directory is gone")
	}
}
