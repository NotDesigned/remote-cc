// Package session runs a Claude Code session so that it outlives the network
// connection it was started over.
//
// On the server a daemon (rcc-shim __rcc-daemon) holds everything a session
// needs: Claude Code in a pseudo-terminal, the sshfs mount of the project
// directory and the socket rcc-shim reaches for commands. It is detached from
// ssh, so a dropped connection does not end it. Here (internal/client), rcc
// reaches the daemon through `ssh … rcc-shim __rcc-dial`, which only splices
// ssh's stdio to the daemon's socket.
//
// Over that connection both sides run a resumable stream (internal/resume)
// and, on top of it, yamux streams:
//
//	T  terminal: Claude Code's pseudo-terminal ↔ this terminal, or its
//	   stdin, stdout and stderr as pipes when rcc runs without a terminal
//	   (opened here)
//	F  files: sshfs on the server ↔ the SFTP server here (opened here)
//	E  another directory to mount (--add-dir): sshfs ↔ SFTP (opened here)
//	P  a connection to a forwarded port: a program on the server ↔ the same
//	   port on this computer's loopback (opened by the daemon)
//	…  one stream per command rcc-shim runs (opened by the daemon)
//
// When the connection drops, rcc connects again and both sides resume where
// they were: commands keep running, file operations wait, the terminal
// output arrives. The daemon gives up after the grace period.
package session

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/yamux"

	"remote-cc/internal/proto"
	"remote-cc/internal/resume"
)

// Stream kinds: the first byte of a stream opened here.
const (
	kindTerminal = 'T'
	kindFiles    = 'F'
	kindExtra    = 'E' // followed by the directory's path and a newline
	// kindForward starts a stream the daemon opens for a connection to a
	// forwarded port: then the port and a newline. Command streams (the
	// other kind it opens) start with a proto frame, whose first byte is
	// proto.TStart.
	kindForward = 'P'
)

// Frames on the terminal stream (proto framing).
const (
	tData   proto.FrameType = 1 // raw bytes, both ways
	tOpen   proto.FrameType = 2 // JSON Open, here → daemon, first frame
	tResize proto.FrameType = 3 // JSON Size, here → daemon
	tHangup proto.FrameType = 4 // here → daemon: end Claude Code (SIGHUP)
	tExit   proto.FrameType = 5 // JSON Exit, daemon → here
	tError  proto.FrameType = 6 // message, daemon → here: the session could not start
	tRedraw proto.FrameType = 7 // here → daemon: have Claude Code draw its interface again
	// Pipe mode (Open.Pipe): tData carries stdin (here → daemon) and
	// stdout (daemon → here).
	tStderr   proto.FrameType = 8  // raw bytes, daemon → here
	tStdinEOF proto.FrameType = 9  // here → daemon: stdin ended
	tSignal   proto.FrameType = 10 // JSON proto.Signal, here → daemon: to Claude Code's process group
	// tStdoutGone: rcc's stdout was closed (its reader went away, as with
	// `claude -p … | head -1`); Claude Code's is closed too, and it gets
	// the same error writing to it as it would here.
	tStdoutGone proto.FrameType = 11
)

// Open starts Claude Code: its terminal's size, or pipes, and the
// environment it gets from here (see PassEnv).
type Open struct {
	Size
	Env map[string]string `json:"env,omitempty"`
	// Pipe: no pseudo-terminal; Claude Code's stdin, stdout and stderr are
	// pipes, as when a program runs claude with its output captured.
	Pipe bool `json:"pipe,omitempty"`
	// NoStdin (with Pipe): Claude Code's stdin is /dev/null (rcc's own stdin
	// is a terminal, or nothing).
	NoStdin bool `json:"noStdin,omitempty"`
	// Ports are forwarded: the daemon listens on the server's loopback,
	// at the same port if it is free, and each connection goes to this
	// computer's. A port taken there (another session forwards it) gets
	// another: the daemon then changes it in Env, Files and IDE (see
	// remapPorts).
	Ports []int `json:"ports,omitempty"`
	// IDE are the editors' lock files Claude Code finds its editor by
	// (port → contents), written into the session's own ide directory;
	// their ports are in Ports.
	IDE map[int]json.RawMessage `json:"ide,omitempty"`
	// Files are written into the session's directory (name → contents)
	// before Claude Code starts: the copies of files its arguments name.
	Files map[string][]byte `json:"files,omitempty"`
}

// loopbackRe finds a loopback address with its port (remapPorts).
var loopbackRe = regexp.MustCompile(`(127\.0\.0\.1|localhost|\[::1\]):([0-9]+)`)

// remapPorts changes the loopback ports in s that m maps.
func remapPorts(s string, m map[int]int) string {
	return loopbackRe.ReplaceAllStringFunc(s, func(hp string) string {
		sub := loopbackRe.FindStringSubmatch(hp)
		p, _ := strconv.Atoi(sub[2])
		if q, ok := m[p]; ok && q != p {
			return sub[1] + ":" + strconv.Itoa(q)
		}
		return hp
	})
}

type Size struct {
	Rows uint16 `json:"rows"`
	Cols uint16 `json:"cols"`
}

type Exit struct {
	Code int `json:"code"`
}

// TerminalEnv lists the variables passed from this terminal to Claude Code,
// as ssh -t would (TERM) plus what a SendEnv setup usually adds.
var TerminalEnv = []string{"TERM", "COLORTERM", "LANG", "LC_ALL", "LC_CTYPE", "LC_MESSAGES", "TERM_PROGRAM"}

// claudeNames are variables that configure Claude Code itself, passed on
// when rcc stands in for claude (the program that ran it set them for
// claude). Everything under claudePrefixes counts too, except noClaude.
var claudeNames = map[string]bool{
	"NO_COLOR": true, "FORCE_COLOR": true,
	"ANTHROPIC_MODEL": true, "ANTHROPIC_SMALL_FAST_MODEL": true, "ANTHROPIC_DEFAULT_OPUS_MODEL": true,
	"ANTHROPIC_DEFAULT_SONNET_MODEL": true, "ANTHROPIC_DEFAULT_HAIKU_MODEL": true,
	"MAX_THINKING_TOKENS": true, "MAX_MCP_OUTPUT_TOKENS": true, "MCP_TIMEOUT": true, "MCP_TOOL_TIMEOUT": true,
	"BASH_DEFAULT_TIMEOUT_MS": true, "BASH_MAX_TIMEOUT_MS": true, "BASH_MAX_OUTPUT_LENGTH": true,
	"SLASH_COMMAND_TOOL_CHAR_BUDGET": true, "ENABLE_IDE_INTEGRATION": true,
}

var claudePrefixes = []string{"CLAUDE_CODE_", "CLAUDE_AGENT_SDK_", "DISABLE_"}

// noClaude are variables under claudePrefixes that must not reach the
// server's Claude Code: rcc's own setup, credentials (AuthEnv), another
// provider's switches (they need its credentials there), and paths or
// ports on this computer.
var noClaude = map[string]bool{
	"CLAUDE_CODE_SHELL_PREFIX": true, "CLAUDE_CODE_OAUTH_TOKEN": true, "CLAUDE_CODE_OAUTH_REFRESH_TOKEN": true,
	"CLAUDE_CODE_USE_BEDROCK": true, "CLAUDE_CODE_USE_VERTEX": true, "CLAUDE_CODE_USE_FOUNDRY": true,
	"CLAUDE_CODE_SKIP_BEDROCK_AUTH": true, "CLAUDE_CODE_SKIP_VERTEX_AUTH": true, "CLAUDE_CODE_SKIP_FOUNDRY_AUTH": true,
	"CLAUDE_CODE_GIT_BASH_PATH": true, "CLAUDE_CODE_TMPDIR": true, "CLAUDE_CODE_SSE_PORT": true,
	"CLAUDE_CODE_CLIENT_CERT": true, "CLAUDE_CODE_CLIENT_KEY": true, "CLAUDE_CODE_CLIENT_KEY_PASSPHRASE": true,
	"CLAUDE_CODE_ENTRYPOINT_PATH": true,
}

// AuthEnv are the credentials and API endpoint a program may set for
// claude. They are passed on only when asked (RCC_FORWARD_AUTH=1), never
// for a remote-claude-browser profile: the container's Claude account is
// the session's identity.
var AuthEnv = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDE_CODE_OAUTH_TOKEN"}

// ClaudeVar reports whether k configures Claude Code and may be passed on
// (not counting AuthEnv).
func ClaudeVar(k string) bool {
	if claudeNames[k] {
		return true
	}
	if noClaude[k] {
		return false
	}
	for _, p := range claudePrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// PassEnv picks from environ what Claude Code on the server gets from
// here: the terminal's variables, with claude the variables that configure
// Claude Code (ClaudeVar), and with auth the credentials (AuthEnv).
func PassEnv(environ []string, claude, auth bool) map[string]string {
	keep := map[string]bool{}
	for _, k := range TerminalEnv {
		keep[k] = true
	}
	if auth {
		for _, k := range AuthEnv {
			keep[k] = true
		}
	}
	env := map[string]string{}
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if ok && v != "" && (keep[k] || (claude && ClaudeVar(k))) {
			env[k] = v
		}
	}
	return env
}

// SSEPortEnv is the port of the editor whose terminal runs claude. rcc
// passes it on only when it forwards that port (not as a ClaudeVar).
const SSEPortEnv = "CLAUDE_CODE_SSE_PORT"

// passable: the daemon takes these from rcc (whatever rcc sends, it never
// takes the rest).
func passable(k string) bool {
	if slices.Contains(TerminalEnv, k) || slices.Contains(AuthEnv, k) || k == SSEPortEnv {
		return true
	}
	return ClaudeVar(k)
}

// DefaultGrace is how long the daemon keeps a session without a connection.
const DefaultGrace = 10 * time.Minute

const helloPrefix = "rcc-session 1 "

// hello is the line rcc starts each connection to the daemon with.
func hello(token string) string { return helloPrefix + token + "\n" }

func muxConfig() *yamux.Config {
	c := yamux.DefaultConfig()
	// The resumable stream underneath never fails while the network is
	// away, it only waits; yamux must wait with it.
	c.EnableKeepAlive = false
	c.ConnectionWriteTimeout = 365 * 24 * time.Hour
	c.StreamOpenTimeout = 0
	c.StreamCloseTimeout = 10 * time.Minute
	// A stream may have this much in flight: 1 MiB capped a stream at about
	// 3.5 MiB/s at 50 ms round trip (a window update reaches the sender
	// only after half the window was read); 4 MiB reaches ssh's own speed.
	c.MaxStreamWindowSize = 4 << 20
	c.LogOutput = io.Discard
	return c
}

// wholeFrames hands yamux's frames to the stream underneath in one Write
// each. yamux writes a data frame's 12-byte header and its body in two
// calls; sent apart, the lone header is a small packet that the next one
// may wait a round trip behind (Nagle), which doubled the latency of every
// keystroke and file request. Only yamux's send loop writes, so there is
// no concurrency here.
type wholeFrames struct {
	io.ReadWriteCloser
	hdr []byte // a data frame's header, held until its body comes
}

const (
	yamuxHeaderSize = 12
	yamuxTypeData   = 0
)

func (w *wholeFrames) Write(p []byte) (int, error) {
	if w.hdr == nil && len(p) == yamuxHeaderSize && p[1] == yamuxTypeData && binary.BigEndian.Uint32(p[8:]) > 0 {
		w.hdr = append([]byte(nil), p...)
		return len(p), nil
	}
	if w.hdr != nil {
		b := make([]byte, 0, len(w.hdr)+len(p))
		b = append(append(b, w.hdr...), p...)
		w.hdr = nil
		if _, err := w.ReadWriteCloser.Write(b); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	return w.ReadWriteCloser.Write(p)
}

// attachHello says hello on a new connection and resumes link on it. The
// resume handshake follows the hello without waiting for the answer, a
// round trip less to start and to reconnect: the daemon (and __rcc-dial)
// read the hello line byte by byte, so what follows waits in the
// connection for the daemon's resume handshake. A refusal fails the attach.
func attachHello(link *resume.Conn, tr io.ReadWriteCloser, token string) (<-chan struct{}, error) {
	if _, err := io.WriteString(tr, hello(token)); err != nil {
		tr.Close()
		return nil, err
	}
	return link.Attach(&helloReply{ReadWriteCloser: tr})
}

// sayHello says hello on a new connection and waits up to limit for the
// answer: the connection is through to the daemon. The resume handshake is
// next on the returned connection.
func sayHello(tr io.ReadWriteCloser, token string, limit time.Duration) (io.ReadWriteCloser, error) {
	h := &helloReply{ReadWriteCloser: tr}
	t := time.AfterFunc(limit, func() { tr.Close() })
	_, err := io.WriteString(tr, hello(token))
	if err == nil {
		err = h.answer()
	}
	t.Stop()
	if err != nil {
		tr.Close()
		return nil, err
	}
	return h, nil
}

// helloReply reads the answer to the hello before the stream.
type helloReply struct {
	io.ReadWriteCloser
	answered bool
	err      error
}

func (h *helloReply) Read(p []byte) (int, error) {
	if err := h.answer(); err != nil {
		return 0, err
	}
	return h.ReadWriteCloser.Read(p)
}

// answer reads the answer to the hello, the first time.
func (h *helloReply) answer() error {
	if !h.answered {
		h.answered = true
		line, err := readLine(h.ReadWriteCloser, 256)
		switch {
		case err != nil:
			h.err = fmt.Errorf("no answer from the session on the server: %w", err)
		case line != "ok":
			h.err = helloError(strings.TrimPrefix(line, "error "))
		}
	}
	return h.err
}

// readLine reads one line byte by byte, so nothing after it is consumed
// (the resumable stream starts right after).
func readLine(r io.Reader, max int) (string, error) {
	var b strings.Builder
	var c [1]byte
	for b.Len() < max {
		if _, err := io.ReadFull(r, c[:]); err != nil {
			return "", err
		}
		if c[0] == '\n' {
			return b.String(), nil
		}
		b.WriteByte(c[0])
	}
	return "", errors.New("line too long")
}

// splice copies both ways and closes both when either direction ends.
func splice(a, b io.ReadWriteCloser) {
	done := make(chan struct{}, 2)
	cp := func(dst io.Writer, src io.Reader) {
		io.Copy(dst, src)
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	a.Close()
	b.Close()
	<-done
}
