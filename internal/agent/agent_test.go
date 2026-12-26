package agent

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"remote-cc/internal/pathmap"
	"remote-cc/internal/procjob"
	"remote-cc/internal/proto"
	"remote-cc/internal/shim"
)

// These tests run the agent the way rcc does (same shell lookup, job object
// on Windows) and talk to it the way the shim does. CI runs them on Linux,
// macOS and Windows (Git Bash).

func startAgent(t *testing.T) string {
	t.Helper()
	if err := procjob.KillOnExit(); err != nil {
		t.Logf("KillOnExit: %v", err)
	}
	a, err := New(Options{Token: "tok", TempDir: t.TempDir()})
	if err != nil {
		t.Skipf("no shell: %v", err)
	}
	t.Logf("shell: %s", a.Shell())
	if err := a.Check(t.TempDir()); err != nil {
		t.Fatalf("shell check: %v", err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go a.Serve(l)
	return l.Addr().String()
}

type result struct {
	out, errOut string
	exit        proto.Exit
	failure     string
}

func call(t *testing.T, addr string, st proto.Start) result {
	t.Helper()
	return exchange(t, addr, st, true)
}

// exchange sends st (and, with eof, the end of stdin) and collects the
// answer. Without eof the agent has nothing left unread when it closes:
// for commands it refuses before reading stdin, whose unread end-of-stdin
// frame would make the close a reset that can drop the answer.
func exchange(t *testing.T, addr string, st proto.Start, eof bool) result {
	t.Helper()
	nc, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	c := proto.NewConn(nc)
	st.Version, st.Token = proto.Version, "tok"
	if err := c.WriteJSON(proto.TStart, st); err != nil {
		t.Fatal(err)
	}
	if eof {
		c.Write(proto.TStdinEOF, nil)
	}
	var r result
	var out, errOut strings.Builder
	for {
		f, err := c.Read()
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		switch f.Type {
		case proto.TStdout:
			out.Write(f.Payload)
		case proto.TStderr:
			errOut.Write(f.Payload)
		case proto.TError:
			r.failure = string(f.Payload)
			r.out, r.errOut = out.String(), errOut.String()
			return r
		case proto.TExit:
			json.Unmarshal(f.Payload, &r.exit)
			r.out, r.errOut = out.String(), errOut.String()
			return r
		}
	}
}

// claudeCmd wraps cmd the way Claude Code 2.1.3xx hands it to the shell
// prefix, then rewrites it the way the shim does.
func claudeCmd(cmd string) shim.Rewritten {
	full := `source /root/.claude/shell-snapshots/snapshot-bash-1-x.sh 2>/dev/null || true && { \builtin shopt -u extglob || \builtin setopt NO_EXTENDED_GLOB NO_BARE_GLOB_QUAL NO_BRACE_CCL NO_MAGIC_EQUAL_SUBST; } >/dev/null 2>&1 || true && { \builtin unalias -- 'which'; \builtin unset -f -- 'which'; } >/dev/null 2>&1 || true && eval '` +
		strings.ReplaceAll(cmd, `'`, `'\''`) + `' < /dev/null && pwd -P >| /tmp/claude-ab12-cwd`
	return shim.Rewrite(full)
}

func remoteDir(t *testing.T) (local, remote string) {
	d := t.TempDir()
	if l, err := filepath.EvalSymlinks(d); err == nil {
		d = l
	}
	return d, pathmap.ToRemote(runtime.GOOS, d)
}

// A shell that hangs is reported, and does not stay behind.
func TestCheckHangingShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in shell is a script")
	}
	defer func(d time.Duration) { checkTimeout = d }(checkTimeout)
	checkTimeout = 500 * time.Millisecond
	dir := t.TempDir()
	sh := filepath.Join(dir, "sh")
	os.WriteFile(sh, []byte("#!/bin/sh\n(sleep 2; echo alive > "+dir+"/late)\n"), 0o755)
	a, _ := New(Options{Shell: sh})
	if err := a.Check(dir); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("%v", err)
	}
	if appears(filepath.Join(dir, "late"), 3*time.Second) {
		t.Error("the shell's child went on")
	}
}

func TestClaudeStyleCommand(t *testing.T) {
	addr := startAgent(t)
	local, rdir := remoteDir(t)
	os.Mkdir(filepath.Join(local, "sub"), 0o755)

	rw := claudeCmd(`echo hello; echo 中文输出; cd sub && echo err >&2`)
	r := call(t, addr, proto.Start{Cmd: rw.Cmd, Cwd: rdir, CaptureCwd: true})
	if r.failure != "" || r.exit.Code != 0 {
		t.Fatalf("failure=%q exit=%+v stdout=%q stderr=%q", r.failure, r.exit, r.out, r.errOut)
	}
	if !strings.Contains(r.out, "hello") || !strings.Contains(r.out, "中文输出") || !strings.Contains(r.errOut, "err") {
		t.Fatalf("stdout=%q stderr=%q", r.out, r.errOut)
	}
	if r.exit.Cwd != rdir+"/sub" {
		t.Fatalf("cwd %q, want %q", r.exit.Cwd, rdir+"/sub")
	}

	r = call(t, addr, proto.Start{Cmd: claudeCmd(`echo before; exit 3`).Cmd, Cwd: rdir, CaptureCwd: true})
	if r.exit.Code != 3 || !strings.Contains(r.out, "before") {
		t.Fatalf("exit=%+v stdout=%q stderr=%q", r.exit, r.out, r.errOut)
	}
}

// A command's background job outlives it, as it would in a terminal: a dev
// server started with & keeps running after the command that started it.
func TestBackgroundJobOutlivesCommand(t *testing.T) {
	addr := startAgent(t)
	local, rdir := remoteDir(t)
	r := call(t, addr, proto.Start{Cmd: `(sleep 1.5; echo alive > late) >/dev/null 2>&1 &`, Cwd: rdir})
	if r.failure != "" || r.exit.Code != 0 {
		t.Fatalf("failure=%q exit=%+v stderr=%q", r.failure, r.exit, r.errOut)
	}
	if !appears(filepath.Join(local, "late"), 10*time.Second) {
		t.Fatal("the background job was killed when its command ended")
	}
}

// So does one that prints: nobody reads that any more, but it is no reason for
// the job to end. The command itself does not wait for it, however much or
// often it prints.
func TestBackgroundJobGoesOnPrinting(t *testing.T) {
	addr := startAgent(t)
	for name, job := range map[string]string{
		"now and then": `for i in 1 2 3 4 5 6 7 8; do sleep 0.5; echo tick $i; echo tick $i >&2; done`,
		"all the time": `i=0; while [ $i -lt 200000 ]; do echo $i and some more to fill the pipe; i=$((i+1)); done; sleep 3`,
	} {
		t.Run(name, func(t *testing.T) {
			local, rdir := remoteDir(t)
			start := time.Now()
			r := call(t, addr, proto.Start{Cmd: `echo first; (` + job + `; echo done > late) &`, Cwd: rdir})
			if r.failure != "" || r.exit.Code != 0 || !strings.HasPrefix(r.out, "first\n") {
				t.Fatalf("failure=%q exit=%+v stderr=%q", r.failure, r.exit, r.errOut)
			}
			if _, err := os.Stat(filepath.Join(local, "late")); err == nil {
				t.Errorf("the command waited %v for its background job", time.Since(start))
			}
			if !appears(filepath.Join(local, "late"), 30*time.Second) {
				t.Fatal("the background job ended when it printed after its command")
			}
		})
	}
}

// What a command printed arrives whole, also when the link is stalled as the
// command ends.
func TestOutputWholeOnStalledLink(t *testing.T) {
	a, err := New(Options{Token: "tok", TempDir: t.TempDir()})
	if err != nil {
		t.Skipf("no shell: %v", err)
	}
	_, rdir := remoteDir(t)
	here, there := net.Pipe() // no buffer: what is not read is not sent
	defer there.Close()
	go a.handle(here)
	c := proto.NewConn(there)
	c.WriteJSON(proto.TStart, proto.Start{Version: proto.Version, Token: "tok", Cwd: rdir,
		Cmd: `i=0; while [ $i -lt 600 ]; do echo "line $i of a build log that is somewhat longer than a pipe's buffer"; i=$((i+1)); done; echo "FAILED: 3 tests"`})
	time.Sleep(4 * time.Second)
	var out strings.Builder
	for {
		f, err := c.Read()
		if err != nil {
			t.Fatal(err)
		}
		if f.Type == proto.TExit {
			break
		}
		out.Write(f.Payload)
	}
	if n := strings.Count(out.String(), "\n"); n != 601 || !strings.HasSuffix(out.String(), "FAILED: 3 tests\n") {
		t.Errorf("%d lines of 601, the end: %q", n, out.String()[max(0, out.Len()-80):])
	}
}

// A command told to end takes with it a child that ignores that.
func TestSignalledCommandLeavesNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no signals: the whole tree ends")
	}
	addr := startAgent(t)
	local, rdir := remoteDir(t)
	nc, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	c := proto.NewConn(nc)
	c.WriteJSON(proto.TStart, proto.Start{Version: proto.Version, Token: "tok", Cwd: rdir,
		Cmd: `sh -c 'trap "" TERM; echo up > up; sleep 1; sleep 1; echo alive > late' >/dev/null 2>&1 & wait`})
	if !appears(filepath.Join(local, "up"), 10*time.Second) {
		t.Fatal("the command did not start")
	}
	c.WriteJSON(proto.TSignal, proto.Signal{Name: "TERM"})
	if appears(filepath.Join(local, "late"), 5*time.Second) {
		t.Fatal("a child outlived the signalled command")
	}
}

// When the shim goes away (Claude Code killed it), its command ends, also
// one that does not read the input still waiting for it.
func TestCommandEndsWithShim(t *testing.T) {
	for name, stdin := range map[string]int{"no input": 0, "unread input": 1 << 20} {
		t.Run(name, func(t *testing.T) {
			addr := startAgent(t)
			local, rdir := remoteDir(t)
			nc, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer nc.Close()
			c := proto.NewConn(nc)
			c.WriteJSON(proto.TStart, proto.Start{Version: proto.Version, Token: "tok", Cwd: rdir,
				Cmd: `echo up > up; sleep 2; echo alive > late`})
			if !appears(filepath.Join(local, "up"), 10*time.Second) {
				t.Fatal("the command did not start")
			}
			if stdin > 0 {
				proto.ChunkWriter{C: c, T: proto.TStdin}.Write(make([]byte, stdin))
			}
			nc.Close()
			if appears(filepath.Join(local, "late"), 4*time.Second) {
				t.Fatal("the command went on without its shim")
			}
		})
	}
}

// The same with output waiting that the shim will not read any more.
func TestCommandEndsWithShimOutputWaiting(t *testing.T) {
	a, err := New(Options{Token: "tok", TempDir: t.TempDir()})
	if err != nil {
		t.Skipf("no shell: %v", err)
	}
	_, rdir := remoteDir(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	nc, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	here, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { a.handle(here); close(done) }()
	proto.NewConn(nc).WriteJSON(proto.TStart, proto.Start{Version: proto.Version, Token: "tok", Cwd: rdir, Cmd: `cat /dev/zero`})
	time.Sleep(time.Second)
	nc.(*net.TCPConn).CloseWrite()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("still sending to a shim that is gone")
	}
}

// appears reports whether path exists within d.
func appears(path string, d time.Duration) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	return false
}

func TestForwardedGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	addr := startAgent(t)
	local, rdir := remoteDir(t)
	git := func(args ...string) result {
		return call(t, addr, proto.Start{Cwd: rdir, Argv: append([]string{"git"}, args...),
			Env: map[string]string{"GIT_TERMINAL_PROMPT": "0"}})
	}
	ok := func(r result) {
		t.Helper()
		if r.failure != "" || r.exit.Code != 0 {
			t.Fatalf("failure=%q exit=%+v stdout=%q stderr=%q", r.failure, r.exit, r.out, r.errOut)
		}
	}
	ok(git("init", "-q"))
	ok(git("-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"))

	// Claude Code's style: hardening -c options, B-form absolute paths.
	wt := rdir + "/.claude/worktrees/w1"
	ok(git("-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=", "worktree", "add", "-q", "-b", "worktree-w1", wt, "HEAD"))
	if fi, err := os.Stat(filepath.Join(local, ".claude", "worktrees", "w1")); err != nil || !fi.IsDir() {
		t.Fatalf("worktree not created locally: %v", err)
	}
	r := git("worktree", "list", "--porcelain")
	ok(r)
	if !strings.Contains(r.out, "worktree "+wt+"\n") {
		t.Fatalf("worktree list in B's path form, want %q:\n%s", wt, r.out)
	}
	r = git("rev-parse", "--show-toplevel")
	ok(r)
	if top := strings.TrimSpace(r.out); !strings.HasPrefix(top, "/") || strings.Contains(top, ":") {
		t.Fatalf("toplevel %q is not in B's form", top)
	}
	if r := git("rev-parse", "--verify", "no-such-ref"); r.exit.Code == 0 {
		t.Fatal("git exit code lost")
	}
}

func TestForwardedRg(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("no rg")
	}
	addr := startAgent(t)
	local, rdir := remoteDir(t)
	os.MkdirAll(filepath.Join(local, "sub", "deep"), 0o755)
	os.WriteFile(filepath.Join(local, "sub", "deep", "a.go"), []byte("package a\nfunc Hello() {}\n"), 0o644)
	os.WriteFile(filepath.Join(local, "b.txt"), []byte("nothing\n"), 0o644)
	// A config that would change the output Claude Code parses.
	cfg := filepath.Join(t.TempDir(), "rgrc")
	os.WriteFile(cfg, []byte("--vimgrep\n"), 0o644)
	t.Setenv("RIPGREP_CONFIG_PATH", cfg)
	rg := func(dir string, paths []int, args ...string) result {
		return call(t, addr, proto.Start{Cwd: dir, Argv: append([]string{"rg"}, args...), Paths: paths})
	}

	// Grep in Claude Code's relative form: cwd is the search directory.
	r := rg(rdir, []int{7}, "--hidden", "--glob", "!.svn", "--max-columns", "500", "-l", "Hello", ".")
	if r.failure != "" || r.exit.Code != 0 || r.out != "./sub/deep/a.go\n" {
		t.Fatalf("failure=%q exit=%+v stdout=%q stderr=%q", r.failure, r.exit, r.out, r.errOut)
	}
	// Absolute targets come back in B's form, with / between parts.
	r = rg("/", []int{4}, "--files", "--null", "--glob", "*.go", rdir)
	if want := rdir + "/sub/deep/a.go\x00"; r.exit.Code != 0 || r.out != want {
		t.Fatalf("exit=%+v stdout=%q, want %q (stderr %q)", r.exit, r.out, want, r.errOut)
	}
	r = rg(rdir, []int{2}, "--json", "Hello", rdir+"/sub")
	if r.exit.Code != 0 || !strings.Contains(r.out, `"text":"`+rdir+`/sub/deep/a.go"`) {
		t.Fatalf("exit=%+v stdout=%q", r.exit, r.out)
	}
	// No match: exit code 1, as rg's.
	if r = rg(rdir, []int{2}, "-l", "nomatch", "."); r.exit.Code != 1 || r.out != "" {
		t.Fatalf("exit=%+v stdout=%q", r.exit, r.out)
	}

	// No rg here: the agent says so, and the shim searches on the server.
	// (Without the end of stdin: the agent refuses before reading it, see
	// exchange.)
	t.Setenv("PATH", "")
	r = exchange(t, addr, proto.Start{Cwd: rdir, Argv: []string{"rg", "-l", "Hello", "."}, Paths: []int{2}}, false)
	if r.failure != "rcc: "+proto.RgMissing {
		t.Fatalf("failure=%q exit=%+v", r.failure, r.exit)
	}
}

// Argv runs git or rg only. A missing git answers like a shell would (exit
// 127), so Claude Code sees git's own failure; a missing rg is an error,
// on which the shim searches on the server instead.
func TestArgvOnlyGitAndRg(t *testing.T) {
	addr := startAgent(t)
	_, rdir := remoteDir(t)
	if r := exchange(t, addr, proto.Start{Cwd: rdir, Argv: []string{"sh", "-c", "echo hi"}}, false); r.failure != `rcc: cannot run "sh" directly` || r.out != "" {
		t.Fatalf("failure=%q exit=%+v stdout=%q", r.failure, r.exit, r.out)
	}
	t.Setenv("PATH", "")
	r := exchange(t, addr, proto.Start{Cwd: rdir, Argv: []string{"git", "status"}}, false)
	if r.failure != "" || r.exit.Code != 127 || !strings.HasPrefix(r.errOut, "git: not installed on the user's computer") {
		t.Fatalf("failure=%q exit=%+v stderr=%q", r.failure, r.exit, r.errOut)
	}
}

func TestRgLocalArgs(t *testing.T) {
	got := rgLocalArgs([]string{"--glob", "/c/x", "/d/pat", "/c/Users/p", "/e"}, []int{3, 4})
	want := []string{"--glob", "/c/x", "/d/pat", "C:/Users/p", "E:/"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("%q", got)
	}
}

func TestRgJSONPathsOnWindows(t *testing.T) {
	var out strings.Builder
	d := &driveWriter{w: &out, json: true}
	d.Write([]byte(`{"type":"match","data":{"path":{"text":"C:\\Users\\x\\sub\\a.go"},"lines":{"text":"s := \"a\\\\b\"\n"}}}` + "\n"))
	d.Write([]byte(`{"type":"begin","data":{"path":{"text":".\\sub\\b.go"}}}` + "\n"))
	d.Flush()
	want := `{"type":"match","data":{"path":{"text":"/c/Users/x/sub/a.go"},"lines":{"text":"s := \"a\\\\b\"\n"}}}` + "\n" +
		`{"type":"begin","data":{"path":{"text":"./sub/b.go"}}}` + "\n"
	if out.String() != want {
		t.Fatalf("%s", out.String())
	}
}

// A command that fails says which of the server's paths it names are not on
// this computer; one that succeeds says nothing.
// The shim sends Claude Code's rm check until the agent says it needs none.
func TestRmGuardAnswer(t *testing.T) {
	a := &Agent{opt: Options{TempDir: t.TempDir()}}
	g := &proto.RmGuard{ID: "0123456789abcdef", Home: "/root"}
	if dir, settled := a.rmGuard(g); runtime.GOOS == "windows" {
		if !settled || dir != "" {
			t.Fatalf("Windows never uses it: %q %v", dir, settled)
		}
		return
	} else if settled || dir != "" {
		t.Fatalf("without the script: %q %v", dir, settled)
	}
	g.Script = "#!/bin/sh\nown=/x\nleft=/root\n"
	dir, settled := a.rmGuard(g)
	if !settled || dir == "" {
		t.Fatalf("with the script: %q %v", dir, settled)
	}
	// A cleaned temporary directory: asked for again, not forgotten.
	os.RemoveAll(filepath.Join(a.opt.TempDir, "rm-guard"))
	g.Script = ""
	if dir, settled := a.rmGuard(g); settled || dir != "" {
		t.Fatalf("after the directory was cleaned: %q %v", dir, settled)
	}
}

func TestMissingServerPaths(t *testing.T) {
	addr := startAgent(t)
	local, rdir := remoteDir(t)
	os.MkdirAll(filepath.Join(local, "home", ".claude"), 0o755)
	os.WriteFile(filepath.Join(local, "here"), nil, 0o644)
	t.Setenv("HOME", filepath.Join(local, "home"))
	t.Setenv("USERPROFILE", filepath.Join(local, "home"))
	paths := []string{rdir + "/here", rdir + "/gone", "~/.claude", "~/.claude/skills"}
	r := call(t, addr, proto.Start{Cmd: "exit 3", Cwd: rdir, ServerPaths: paths})
	if want := []string{rdir + "/gone", "~/.claude/skills"}; r.exit.Code != 3 || !reflect.DeepEqual(r.exit.Missing, want) {
		t.Errorf("%+v, want missing %q", r.exit, want)
	}
	if r := call(t, addr, proto.Start{Cmd: "true", Cwd: rdir, ServerPaths: paths}); r.exit.Code != 0 || r.exit.Missing != nil {
		t.Errorf("a command that succeeded: %+v", r.exit)
	}
}
