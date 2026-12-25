// Package remote runs scripts on servers over the system ssh client: one
// multiplexed connection where available (not on Windows), a probe session
// held open for the next script (FactsHeld), scripts wrapped so any login
// shell runs them, and sudo elevation for host scripts.
package remote

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/term"

	"remote-cc/internal/procjob"
)

// Prog is the name rcc was invoked as (e.g. "remote-cc"), used in hints so
// they can be pasted as-is; "rcc" may be another program on the user's PATH.
var Prog = "rcc"

// Target is an ssh destination plus options.
type Target struct {
	SSH     string   // ssh binary, default "ssh"
	Args    []string // ssh options placed before the destination
	Dest    string   // [user@]host or an ssh config alias
	Verbose bool
}

// sshBin is the ssh binary to run.
func (t Target) sshBin() string {
	if t.SSH == "" {
		return "ssh"
	}
	return t.SSH
}

// Conn is a (possibly multiplexed) series of ssh invocations to one Target.
type Conn struct {
	T   Target
	tmp string // private temp dir; also holds the control socket
	ctl string // ControlPath, "" without multiplexing
	// unproven: a shared connection was up at Open, and nothing has come
	// over it since: it may be dead (proveMaster).
	unproven bool
}

// Open prepares a Conn. Close it to end the multiplexed master connection.
func Open(t Target) (*Conn, error) {
	t.SSH = t.sshBin()
	tmp, err := os.MkdirTemp("", "rcc-")
	if err != nil {
		return nil, err
	}
	procjob.RemoveDirOnExit(tmp)
	c := &Conn{T: t, tmp: tmp}
	if runtime.GOOS != "windows" { // Windows OpenSSH has no multiplexing
		c.ctl, c.unproven = controlPath(t)
		if c.ctl == "" { // no usable shared path: this run's own connection
			c.ctl = filepath.Join(tmp, "c")
		}
	}
	return c, nil
}

// Close removes the private temp directory. The shared connection stays up
// for MasterPersist.
func (c *Conn) Close() {
	os.RemoveAll(c.tmp)
}

// Logf prints when verbose.
func (c *Conn) Logf(f string, a ...any) {
	if c.T.Verbose {
		fmt.Fprintf(os.Stderr, "rcc: "+f+"\n", a...)
	}
}

// args are the arguments of an ssh call, up to the destination.
func (c *Conn) args(tty bool, opts []string) []string {
	c.proveMaster()
	args := append([]string{}, c.T.Args...)
	if c.ctl != "" {
		args = append(args, "-o", "ControlMaster=auto", "-o", "ControlPath="+c.ctl,
			"-o", fmt.Sprintf("ControlPersist=%d", int(MasterPersist.Seconds())))
	}
	// A dropped network is noticed within about 50s. Not sooner: on a lossy
	// link TCP stalls for 15 s and more while it retransmits, and then
	// carries on, and the session's connection rides the shared one.
	// Sessions notice a quiet connection themselves and try a new one
	// alongside (see internal/session, internal/resume).
	args = append(args, "-o", "ServerAliveInterval=10", "-o", "ServerAliveCountMax=4")
	if tty {
		args = append(args, "-t")
	} else {
		args = append(args, "-T")
	}
	return append(args, opts...)
}

// Script returns an ssh command that runs a POSIX sh script on the server.
func (c *Conn) Script(tty bool, opts []string, script string) *exec.Cmd {
	return exec.Command(c.T.SSH, append(c.args(tty, opts), c.T.Dest, wrap(script))...)
}

// Raw returns an ssh command that sends command as is (for forced commands).
func (c *Conn) Raw(command string) *exec.Cmd {
	return exec.Command(c.T.SSH, append(c.args(false, nil), c.T.Dest, command)...)
}

// Facts runs a script and parses its key=value output.
func (c *Conn) Facts(script string) (map[string]string, error) {
	cmd := c.Script(false, nil, script)
	var errBuf bytes.Buffer
	// Auth prompts and host key questions reach the user; a copy is kept to
	// explain known failures.
	cmd.Stderr = io.MultiWriter(os.Stderr, &errBuf)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("ssh %s failed: %w%s", c.T.Dest, err, hint(errBuf.String()))
	}
	return ParseFacts(out), nil
}

// hint explains ssh errors that have a known remote-cc cause.
func hint(sshErr string) string {
	// Through the gateway (ProxyJump), a container that is down shows as the
	// forwarded connection closing before any ssh banner ("UNKNOWN port 65535").
	if strings.Contains(sshErr, "stdio forwarding failed") || strings.Contains(sshErr, "open failed: connect failed") ||
		strings.Contains(sshErr, "Connection closed by UNKNOWN port 65535") {
		return "\n     The server's gateway could not reach your container: it is probably stopped or missing." +
			"\n     The server's admin can start it: " + Prog + " server update <docker host>" +
			"\n     (or on that host: docker start rcc-<user>)"
	}
	return ""
}

// Elevated runs params+body (a scripts.Host script) as root: as is when the
// login user is root, else via sudo, asking here for a sudo password if one
// is needed (hidden, passed on stdin, never on a command line).
func (c *Conn) Elevated(params, body string) (map[string]string, error) {
	out, err := c.ElevatedOutput(params, body)
	return ParseFacts(out), err
}

// ElevatedOutput is Elevated returning the raw output.
func (c *Conn) ElevatedOutput(params, body string) ([]byte, error) {
	return c.ElevatedInput(params, body, "")
}

// ElevatedInput is ElevatedOutput with input on the script's stdin, for
// secrets that must not appear in a command line. lib/root.sh takes the
// password line itself (sudo gets it through SUDO_ASKPASS, so a wrong one
// never makes sudo read input), and the script sees just input.
func (c *Conn) ElevatedInput(params, body, input string) ([]byte, error) {
	inner := params + body
	run := func(password string) ([]byte, error) {
		// The script (it carries compose files, and itself again for
		// sudo) goes as the first stdin line, not on the command line:
		// Windows limits a command line to 32767 characters.
		script := params + Vars("SELF_B64", Base64(inner), "HAVE_PASS", Bool(password != "")) + body
		cmd := exec.Command(c.T.SSH, append(c.args(false, nil), c.T.Dest, stdinLoader)...)
		cmd.Stderr = os.Stderr
		stdin := gzipBase64(script) + "\n"
		if password != "" {
			stdin += password + "\n"
		}
		cmd.Stdin = strings.NewReader(stdin + input)
		return cmd.Output()
	}
	out, err := run("")
	if bytes.Contains(out, []byte("rcc-needs-sudo-password")) {
		pw, perr := ReadPassword(fmt.Sprintf("[sudo] password for %s: ", c.T.Dest))
		if perr != nil {
			return nil, perr
		}
		out, err = run(pw)
		if bytes.Contains(out, []byte("rcc-wrong-sudo-password")) {
			return nil, fmt.Errorf("wrong sudo password for %s (nothing was run)", c.T.Dest)
		}
	}
	return out, err
}

// Hostname asks ssh which host name a destination really uses.
func Hostname(t Target) string {
	out, err := exec.Command(t.sshBin(), append(append([]string{}, t.Args...), "-G", t.Dest)...).Output()
	if err == nil {
		for _, l := range strings.Split(string(out), "\n") {
			if v, ok := strings.CutPrefix(l, "hostname "); ok {
				return strings.TrimSpace(v)
			}
		}
	}
	if i := strings.LastIndexByte(t.Dest, '@'); i >= 0 {
		return t.Dest[i+1:]
	}
	return t.Dest
}

// ExitCode extracts a process exit code; non-exit errors are returned.
func ExitCode(err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	return 1, err
}

// ReadPassword reads a secret from the terminal without echo, or one line
// from stdin when it is not a terminal.
func ReadPassword(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("a password is needed, but none was given")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// RandHex returns n random bytes as hex.
func RandHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
