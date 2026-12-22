// Package shim is the B-side half of the command channel. Claude Code runs it
// via CLAUDE_CODE_SHELL_PREFIX; it forwards the command to the rcc agent on A
// and behaves like the command ran locally (streams, exit code, cwd).
package shim

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"remote-cc/internal/proto"
)

const (
	EnvSock  = "RCC_SOCK"  // "unix:/path", "/path" or "tcp:host:port"
	EnvToken = "RCC_TOKEN" // the session's token, which the agent requires of every command
)

// Run executes cmdStr on A and returns the exit code to use.
func Run(cmdStr string) int {
	c, nc, code := connect()
	if c == nil {
		return code
	}
	defer nc.Close()

	rw := Rewrite(cmdStr)
	cwd, _ := os.Getwd()
	env := forwardEnv(os.Environ(), rw.Cmd)
	for k, v := range addedEnv(os.Environ(), parentEnviron()) {
		env[k] = v
	}
	st := start(proto.Start{Cmd: rw.Cmd, Cwd: cwd, Env: env, CaptureCwd: rw.CwdFile != "", RmGuard: sendRmGuard(rw.RmGuard)})
	// Only Claude's Bash tracks the working directory: hooks, statusLine and
	// MCP servers are not Claude's to correct.
	var named []serverPath
	if st.CaptureCwd {
		named = serverPaths(rw.User, os.Getenv("HOME"), os.Getenv("CLAUDE_CONFIG_DIR"))
		for _, p := range named {
			st.ServerPaths = append(st.ServerPaths, p.There)
		}
	}
	ex := exchange(c, st, rw.CwdFile)
	if st.RmGuard != nil {
		settleRmGuard(st.RmGuard.ID, ex.RmGuardSettled)
	}
	for _, p := range named {
		if slices.Contains(ex.Missing, p.There) {
			fmt.Fprintf(os.Stderr, "rcc: this command ran on the user's computer; %s is on the server: open it with Read\n", p.Path)
			break
		}
	}
	return ex.Code
}

// dialAgent opens a connection to the agent on A (one per command).
func dialAgent() (*proto.Conn, io.Closer, error) {
	addr := os.Getenv(EnvSock)
	if addr == "" {
		return nil, nil, fmt.Errorf("%s is not set; start Claude Code through rcc", EnvSock)
	}
	nc, err := dial(addr)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot reach rcc on the user's computer (%s): %v", addr, err)
	}
	return proto.NewConn(nc), nc, nil
}

// connect is dialAgent for a command that has no other way to run: a
// failure is reported, and code is the exit code to end with.
func connect() (c *proto.Conn, nc io.Closer, code int) {
	c, nc, err := dialAgent()
	if err != nil {
		return nil, nil, fail("%v", err)
	}
	return c, nc, 0
}

// start completes st with what every command carries: the protocol version
// and the session's token.
func start(st proto.Start) proto.Start {
	st.Version, st.Token = proto.Version, os.Getenv(EnvToken)
	return st
}

// forwardSignals relays SIGINT, SIGTERM and SIGHUP to the command until stop
// is called.
func forwardSignals(c *proto.Conn) (stop func()) {
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for s := range sigs {
			c.WriteJSON(proto.TSignal, proto.Signal{Name: sigName(s)})
		}
	}()
	return func() { signal.Stop(sigs) }
}

// exchange sends st, relays stdin, signals and output, and returns how the
// command ended. cwdFile, if set, receives the command's final directory.
func exchange(c *proto.Conn, st proto.Start, cwdFile string) proto.Exit {
	failed := func(format string, args ...any) proto.Exit { return proto.Exit{Code: fail(format, args...)} }
	if err := c.WriteJSON(proto.TStart, st); err != nil {
		return failed("send: %v", err)
	}
	// Signals stay caught until the shim exits: one arriving after the
	// command ended must not change the exit code.
	forwardSignals(c)

	go func() {
		io.Copy(proto.ChunkWriter{C: c, T: proto.TStdin}, os.Stdin)
		c.Write(proto.TStdinEOF, nil)
	}()

	for {
		f, err := c.Read()
		if err != nil {
			return failed("the connection to the user's computer was lost: %v", err)
		}
		switch f.Type {
		case proto.TStdout:
			os.Stdout.Write(f.Payload)
		case proto.TStderr:
			os.Stderr.Write(f.Payload)
		case proto.TError:
			return failed("%s", f.Payload)
		case proto.TExit:
			var ex proto.Exit
			if err := json.Unmarshal(f.Payload, &ex); err != nil {
				return failed("bad exit frame: %v", err)
			}
			if cwdFile != "" && ex.Cwd != "" {
				// Same semantics as `pwd -P >| FILE`.
				os.WriteFile(cwdFile, []byte(ex.Cwd+"\n"), 0o600)
			}
			return ex
		}
	}
}

func dial(addr string) (net.Conn, error) {
	switch {
	case strings.HasPrefix(addr, "tcp:"):
		return net.Dial("tcp", strings.TrimPrefix(addr, "tcp:"))
	default:
		return net.Dial("unix", strings.TrimPrefix(addr, "unix:"))
	}
}

var refVarRe = regexp.MustCompile(`\$\{?(__[A-Za-z0-9_]+)`)

// secretEnv are the server account's credentials. Claude Code passes them on
// to its shell commands, but A's commands have no use for them, and an rcb
// account's token must never reach a machine outside its node.
var secretEnv = map[string]bool{
	"CLAUDE_CODE_OAUTH_TOKEN": true, "CLAUDE_CODE_OAUTH_REFRESH_TOKEN": true,
	"ANTHROPIC_API_KEY": true, "ANTHROPIC_AUTH_TOKEN": true,
}

// forwardEnv picks the variables Claude Code sets for its shell commands.
// B's general environment (PATH, HOME, …) is deliberately not forwarded:
// commands must see A's own environment.
func forwardEnv(environ []string, cmd string) map[string]string {
	referenced := map[string]bool{}
	for _, m := range refVarRe.FindAllStringSubmatch(cmd, -1) {
		referenced[m[1]] = true
	}
	keep := map[string]bool{
		"TERM": true, "COLORTERM": true, "NO_COLOR": true, "FORCE_COLOR": true,
		"COLUMNS": true, "LINES": true, "GIT_EDITOR": true,
	}
	out := map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		switch {
		case k == "CLAUDE_CODE_SHELL_PREFIX" || strings.HasPrefix(k, "RCC_") || secretEnv[k]:
		case keep[k], referenced[k],
			strings.HasPrefix(k, "CLAUDE"), strings.HasPrefix(k, "__CLAUDE"):
			out[k] = v
		}
	}
	return out
}

// serverOnly are variables of the server's that commands on A never get,
// even when they are new to the parent (see addedEnv).
var serverOnly = map[string]bool{"PATH": true, "HOME": true, "PWD": true, "OLDPWD": true, "SHLVL": true, "_": true,
	"USER": true, "LOGNAME": true, "SHELL": true, "TMPDIR": true, "HOSTNAME": true}

// addedEnv is what environ (this process's) adds to or changes in parent's
// (the parent's environment as it started). Claude Code starts an MCP server
// (stdio) through CLAUDE_CODE_SHELL_PREFIX, itself as the parent: this is
// then the server's env from its configuration, which it needs on A. Under
// a shell (Bash, hooks) it is next to nothing. Credentials and the server's
// general variables stay out, as in forwardEnv.
func addedEnv(environ, parent []string) map[string]string {
	if parent == nil {
		return nil
	}
	before := map[string]string{}
	for _, kv := range parent {
		k, v, _ := strings.Cut(kv, "=")
		before[k] = v
	}
	out := map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		if old, ok := before[k]; ok && old == v {
			continue
		}
		if k == "" || serverOnly[k] || secretEnv[k] || k == "CLAUDE_CODE_SHELL_PREFIX" ||
			strings.HasPrefix(k, "RCC_") || strings.HasPrefix(k, "LD_") {
			continue
		}
		out[k] = v
	}
	return out
}

// parentEnviron is the parent process's environment as it started, or nil.
func parentEnviron() []string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", os.Getppid()))
	if err != nil || len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
}

func sigName(s os.Signal) string {
	switch s {
	case syscall.SIGINT:
		return "INT"
	case syscall.SIGHUP:
		return "HUP"
	default:
		return "TERM"
	}
}

func fail(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "rcc-shim: "+format+"\n", args...)
	return 126
}
