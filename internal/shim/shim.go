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
	return exchange(c, start(proto.Start{
		Cmd:        rw.Cmd,
		Cwd:        cwd,
		Env:        forwardEnv(os.Environ(), rw.Cmd),
		CaptureCwd: rw.CwdFile != "",
	}), rw.CwdFile)
}

// dialAgent opens a connection to the agent on A (one per command).
func dialAgent() (*proto.Conn, io.Closer, error) {
	addr := os.Getenv(EnvSock)
	if addr == "" {
		return nil, nil, fmt.Errorf("%s is not set; start Claude Code through rcc", EnvSock)
	}
	nc, err := dial(addr)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot reach rcc on the local machine (%s): %v", addr, err)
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

// exchange sends st, relays stdin, signals and output, and returns the exit
// code. cwdFile, if set, receives the command's final directory.
func exchange(c *proto.Conn, st proto.Start, cwdFile string) int {
	if err := c.WriteJSON(proto.TStart, st); err != nil {
		return fail("send: %v", err)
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
			return fail("connection to local machine lost: %v", err)
		}
		switch f.Type {
		case proto.TStdout:
			os.Stdout.Write(f.Payload)
		case proto.TStderr:
			os.Stderr.Write(f.Payload)
		case proto.TError:
			return fail("%s", f.Payload)
		case proto.TExit:
			var ex proto.Exit
			if err := json.Unmarshal(f.Payload, &ex); err != nil {
				return fail("bad exit frame: %v", err)
			}
			if cwdFile != "" && ex.Cwd != "" {
				// Same semantics as `pwd -P >| FILE`.
				os.WriteFile(cwdFile, []byte(ex.Cwd+"\n"), 0o600)
			}
			return ex.Code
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
