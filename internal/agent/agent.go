// Package agent is the A-side executor: it accepts connections from rcc-shim
// (relayed from B by the session daemon, see internal/proto) and runs each
// requested command locally.
package agent

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"remote-cc/internal/pathmap"
	"remote-cc/internal/procjob"
	"remote-cc/internal/proto"
)

type Options struct {
	Token string
	// Shell is the bash-compatible shell used to run commands. Empty means
	// auto-detect (see findShell).
	Shell string
	// Logger receives one line per command; nil disables logging.
	Logger *log.Logger
	// TempDir holds per-command temp files; empty means the system default.
	// rcc passes its private dir, which is removed even if rcc is killed.
	TempDir string
}

type Agent struct {
	opt   Options
	shell string
}

func New(opt Options) (*Agent, error) {
	sh := opt.Shell
	if sh == "" {
		var err error
		if sh, err = findShell(); err != nil {
			return nil, err
		}
	}
	return &Agent{opt: opt, shell: sh}, nil
}

func (a *Agent) Shell() string { return a.shell }

// Check runs a trivial command the way Claude's commands will run, so that a
// broken shell is reported before Claude starts instead of as silent failures.
func (a *Agent) Check(dir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, a.shell, "-c", wrapScript("echo rcc-shell-ok"))
	cmd.Dir = dir
	cmd.WaitDelay = time.Second // a child may hold its output open
	setProcessGroup(cmd)
	cmd.Cancel = func() error { signalGroup(cmd, "KILL"); return nil }
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return fmt.Errorf("%s did not answer within %v", a.shell, checkTimeout)
	}
	if strings.Contains(string(out), "rcc-shell-ok") {
		return nil
	}
	msg := strings.TrimSpace(strings.ReplaceAll(string(out), "\x00", "")) // UTF-16 noise
	if msg == "" {
		msg = "(no output)"
	}
	return fmt.Errorf("%s -c 'echo rcc-shell-ok' failed (%v): %s", a.shell, err, msg)
}

// checkTimeout is how long Check waits for the shell.
var checkTimeout = 20 * time.Second

// Serve accepts connections until l is closed.
func (a *Agent) Serve(l net.Listener) error {
	for {
		c, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go a.handle(c)
	}
}

func (a *Agent) logf(format string, args ...any) {
	if a.opt.Logger != nil {
		a.opt.Logger.Printf(format, args...)
	}
}

func (a *Agent) handle(nc net.Conn) {
	defer nc.Close()
	c := proto.NewConn(nc)

	nc.SetReadDeadline(time.Now().Add(15 * time.Second))
	f, err := c.Read()
	if err != nil || f.Type != proto.TStart {
		return
	}
	nc.SetReadDeadline(time.Time{})

	var st proto.Start
	if err := json.Unmarshal(f.Payload, &st); err != nil {
		c.Write(proto.TError, []byte("rcc: bad start frame"))
		return
	}
	if subtle.ConstantTimeCompare([]byte(st.Token), []byte(a.opt.Token)) != 1 {
		c.Write(proto.TError, []byte("rcc: bad token"))
		return
	}
	if st.Version != proto.Version {
		c.Write(proto.TError, []byte(fmt.Sprintf("rcc: protocol version mismatch (shim %d, agent %d); update rcc on both machines", st.Version, proto.Version)))
		return
	}

	dir := pathmap.ToLocal(runtime.GOOS, st.Cwd)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		c.Write(proto.TError, []byte(fmt.Sprintf("rcc: working directory %q does not exist on the user's computer", dir)))
		return
	}

	exit, err := a.run(c, nc, &st, dir)
	if err != nil {
		c.Write(proto.TError, []byte("rcc: "+err.Error()))
		return
	}
	c.WriteJSON(proto.TExit, exit)
}

// run runs st in dir. c is the shim's connection, which hangUp closes.
func (a *Agent) run(c *proto.Conn, hangUp io.Closer, st *proto.Start, dir string) (*proto.Exit, error) {
	var cmd *exec.Cmd
	var err error
	switch {
	case len(st.Argv) == 0:
		cmd = exec.Command(a.shell, "-c", wrapScript(st.Cmd))
	case st.Argv[0] == "rg":
		if cmd, err = rgCommand(st.Argv[1:], st.Paths); err != nil {
			// The shim then searches on the server instead.
			return nil, errors.New(proto.RgMissing)
		}
	case st.Argv[0] == "git":
		if cmd, err = gitCommand(st.Argv[1:]); err != nil {
			c.Write(proto.TStderr, []byte("git: not installed on the user's computer (rcc runs Claude Code's git commands there)\n"))
			return &proto.Exit{Code: 127}, nil
		}
	default:
		return nil, fmt.Errorf("cannot run %q directly", st.Argv[0])
	}
	var stdout io.Writer = proto.ChunkWriter{C: c, T: proto.TStdout}
	var flush func() error
	if len(st.Argv) > 0 {
		st.Cmd = strings.Join(st.Argv, " ") // for the log
		if runtime.GOOS == "windows" {
			// The output's C:/… paths go back to the server's /c/… form.
			dw := &driveWriter{w: stdout, json: st.Argv[0] == "rg"}
			stdout, flush = dw, dw.Flush
		}
	}
	cmd.Dir = dir
	// RCC_NESTED: a claude the command runs is the local one (cli.asClaude).
	cmd.Env = append(mergeEnv(os.Environ(), st.Env), "RCC_NESTED=1")
	setProcessGroup(cmd)

	var cwdFile string
	if st.CaptureCwd {
		tf, err := os.CreateTemp(a.opt.TempDir, "rcc-cwd-")
		if err != nil {
			return nil, err
		}
		tf.Close()
		cwdFile = tf.Name()
		defer os.Remove(cwdFile)
		cmd.Env = append(cmd.Env, "RCC_CWD_FILE="+filepath.ToSlash(cwdFile))
	}

	guard, guardSettled := a.rmGuard(st.RmGuard)
	if guard != "" {
		cmd.Env = append(cmd.Env, "RCC_RM_GUARD="+guard)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out := newOutput()
	defer close(out.over)
	outW, err := out.pipe(stdout)
	if err != nil {
		return nil, err
	}
	defer outW.Close()
	errW, err := out.pipe(proto.ChunkWriter{C: c, T: proto.TStderr})
	if err != nil {
		return nil, err
	}
	defer errW.Close()
	cmd.Stdout, cmd.Stderr = outW, errW
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	outW.Close()
	errW.Close()
	// The command leads its own session/process group (pgid == pid).
	procjob.TrackGroup(cmd.Process.Pid)
	a.logf("run pid=%d cwd=%s cmd=%s", cmd.Process.Pid, dir, summarize(st.Cmd))

	// Once the command has ended, its process group is whatever it left in
	// the background: signals and the shim's end are no longer for it.
	var ended, signalled atomic.Bool
	// Pump frames from the shim: stdin, signals, and disconnects.
	go func() {
		in := proto.NewInput(stdin)
		defer in.Close()
		for {
			f, err := c.Read()
			if err != nil {
				// Shim went away (killed, or ssh dropped): take the job down.
				if !ended.Load() {
					signalGroup(cmd, "KILL")
				}
				hangUp.Close() // nor does it read: output waiting for it must not wait on
				return
			}
			switch f.Type {
			case proto.TStdin:
				in.Write(f.Payload)
			case proto.TStdinEOF:
				in.Close()
			case proto.TSignal:
				var s proto.Signal
				if json.Unmarshal(f.Payload, &s) == nil && !ended.Load() {
					signalled.Store(true)
					a.logf("signal %s -> pid=%d", s.Name, cmd.Process.Pid)
					signalGroup(cmd, s.Name)
				}
			}
		}
	}()

	var werr error
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		werr = cmd.Wait()
		if signalled.Load() && runtime.GOOS != "windows" { // there the signal ended the whole tree
			signalGroup(cmd, "KILL") // told to end: also what ignored that
		}
		ended.Store(true)
	}()
	out.send(exited)
	<-exited // a command may close its output and go on
	if flush != nil {
		flush()
	}
	ex := exitInfo(cmd.ProcessState)
	if werr != nil && cmd.ProcessState == nil {
		return nil, werr
	}
	if cwdFile != "" {
		if b, err := os.ReadFile(cwdFile); err == nil {
			ex.Cwd = strings.TrimSpace(string(b))
		}
	}
	ex.RmGuardSettled = guardSettled
	if ex.Code != 0 {
		ex.Missing = missing(st.ServerPaths)
	}
	a.logf("exit pid=%d code=%d %s", cmd.Process.Pid, ex.Code, time.Since(start).Round(time.Millisecond))
	return ex, nil
}

// missing are the paths (proto.Start.ServerPaths) that commands here cannot
// reach: not there, or in a directory of another user.
func missing(paths []string) []string {
	home, _ := os.UserHomeDir()
	var out []string
	for _, p := range paths {
		local := pathmap.ToLocal(runtime.GOOS, p)
		if rest, ok := strings.CutPrefix(p, "~"); ok {
			local = filepath.Join(home, filepath.FromSlash(rest))
		}
		if _, err := os.Stat(local); err != nil {
			out = append(out, p)
		}
	}
	return out
}

func mergeEnv(base []string, over map[string]string) []string {
	if len(over) == 0 {
		return base
	}
	out := make([]string, 0, len(base)+len(over))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := over[k]; !ok {
			out = append(out, kv)
		}
	}
	for k, v := range over {
		out = append(out, k+"="+v)
	}
	return out
}

// secretRe finds what looks like a secret in a command line, so the log keeps
// only what comes before it: a value after token=, SECRET_KEY=, --password or
// Bearer; a key by its well-known prefix.
var secretRe = regexp.MustCompile(`(?i)(` +
	`(?:token|secret|passw(?:or)?d|api[_-]?key|authorization)[\w-]*["']?\s*[=:]\s*["']?(?:bearer\s+)?|bearer\s+|` +
	`--?(?:password|passwd|token|secret|api-key)\s+["']?|` +
	`\b(?:sk-ant-|rcc[a-z]_|gh[pousr]_|github_pat_|glpat-|xox[abprs]-))[^\s"'⏎]+`)

// Each in a pass of its own, because what they skip may hold another secret:
// urlPassRe finds the password in https://user:password@host, curlUserRe the
// one in curl -u user:password.
var (
	urlPassRe  = regexp.MustCompile(`(://[^\s/:@]*:)[^\s/@]+@`)
	curlUserRe = regexp.MustCompile(`(\bcurl\s(?:[^|;&]*?\s)?(?:-u|--user)[\s=]*["']?[^\s:"']+:)[^\s"'⏎]+`)
)

func summarize(s string) string {
	// Show just the user's command, not Claude's setup preamble.
	if i := strings.LastIndex(s, "eval "); i >= 0 {
		s = s[i+5:]
	}
	s = strings.ReplaceAll(s, "\n", "⏎")
	s = secretRe.ReplaceAllString(s, "${1}…")
	s = curlUserRe.ReplaceAllString(s, "${1}…")
	s = urlPassRe.ReplaceAllString(s, "${1}…@")
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

// findShell locates a bash-compatible shell. $RCC_SHELL wins.
func findShell() (string, error) {
	if s := os.Getenv("RCC_SHELL"); s != "" {
		return s, nil
	}
	if runtime.GOOS == "windows" {
		return findGitBash()
	}
	if p, err := exec.LookPath("bash"); err == nil {
		return p, nil
	}
	if p, err := exec.LookPath("sh"); err == nil {
		return p, nil
	}
	return "", errors.New("no bash or sh found; set RCC_SHELL")
}

// findGitBash avoids C:\Windows\System32\bash.exe, which is the WSL launcher
// and would run commands inside a different filesystem.
func findGitBash() (string, error) {
	// Standard installs first: the git found in PATH may belong to Anaconda,
	// MSYS2 or Cygwin, whose bash behaves differently or not at all here.
	var cands []string
	for _, env := range []string{"ProgramW6432", "ProgramFiles", "ProgramFiles(x86)"} {
		if v := os.Getenv(env); v != "" {
			cands = append(cands, filepath.Join(v, "Git", "bin", "bash.exe"))
		}
	}
	if v := os.Getenv("LOCALAPPDATA"); v != "" {
		cands = append(cands, filepath.Join(v, "Programs", "Git", "bin", "bash.exe"))
	}
	if g, err := exec.LookPath("git"); err == nil {
		// ...\Git\cmd\git.exe -> ...\Git\bin\bash.exe (a portable Git for Windows)
		root := filepath.Dir(filepath.Dir(g))
		if _, err := os.Stat(filepath.Join(root, "cmd", "git.exe")); err == nil {
			cands = append(cands, filepath.Join(root, "bin", "bash.exe"))
		}
	}
	for _, c := range cands {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c, nil
		}
	}
	return "", errors.New("Git Bash not found; install Git for Windows or set RCC_SHELL to a bash.exe")
}
