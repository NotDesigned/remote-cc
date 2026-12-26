//go:build linux

package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hashicorp/yamux"

	"remote-cc/internal/resume"
)

const daemonChildEnv = "RCC_DAEMON_CHILD"

// daemonConfig describes one session on the server.
type daemonConfig struct {
	Run     string // the session's directory: sockets, token, launch.sh
	Root    string // project directory to mount ("" = no mount, for tests)
	Prof    string // history profile directory, "" = the account's own
	Cfg     string // the account's config directory (CLAUDE_CONFIG_DIR)
	HomeCfg string // the ~/.claude to cover with Cfg, "" = leave it (mount.sh)
	DefCfg  string // the default config dir (mount.sh)
	Shared  string // lib/account.sh's shared_dir (mount.sh)
	Managed string // where Claude Code reads the managed CLAUDE.md (default /etc/claude-code)
	// Extra are more directories to mount (--add-dir), each over a stream
	// of its own (kindExtra), in the same namespace once Root is mounted.
	Extra []string
	Grace time.Duration
	// Launch is the command started in the pseudo-terminal once the mount
	// is up; default: sh RUN/launch.sh.
	Launch []string
	// ForwardHosts are where forwarded ports listen (default the loopback,
	// 127.0.0.1 and ::1).
	ForwardHosts []string
	Log          *log.Logger
}

// Daemon is `rcc-shim __rcc-daemon RUN`. It returns once the daemon listens
// (the daemon itself runs on, detached), with RUN's parameters from the
// environment: R, PROF, CFG, HOMECFG, DEFCFG, SHARED.
func Daemon(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: rcc-shim __rcc-daemon RUN")
		return 2
	}
	run := args[0]
	if os.Getenv(daemonChildEnv) == "" {
		return spawnDaemon(run)
	}
	cfg := daemonConfig{Run: run, Root: os.Getenv("R"), Prof: os.Getenv("PROF"), Cfg: os.Getenv("CFG"),
		HomeCfg: os.Getenv("HOMECFG"), DefCfg: os.Getenv("DEFCFG"), Shared: os.Getenv("SHARED"), Grace: DefaultGrace,
		Extra: strings.FieldsFunc(os.Getenv("EXTRA"), func(r rune) bool { return r == '\n' }), Log: log.New(os.Stderr, "", log.LstdFlags)}
	ready := os.NewFile(3, "ready")
	d, err := newDaemon(cfg)
	if err != nil {
		fmt.Fprintf(ready, "%v\n", err)
		return 1
	}
	fmt.Fprintln(ready, "ok")
	ready.Close()
	d.serve()
	return 0
}

// spawnDaemon starts the daemon in its own session (so ssh's hangup does
// not reach it) and waits until it listens.
func spawnDaemon(run string) int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "rcc-shim:", err)
		return 1
	}
	logf, err := os.OpenFile(filepath.Join(run, "daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "rcc-shim:", err)
		return 1
	}
	defer logf.Close()
	r, w, err := os.Pipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, "rcc-shim:", err)
		return 1
	}
	cmd := exec.Command(exe, "__rcc-daemon", run)
	cmd.Env = append(os.Environ(), daemonChildEnv+"=1")
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "rcc-shim:", err)
		return 1
	}
	w.Close()
	cmd.Process.Release()
	msg, _ := io.ReadAll(io.LimitReader(r, 4096))
	if s := strings.TrimSpace(string(msg)); s != "ok" {
		if s == "" {
			s = "the session daemon did not start (see " + filepath.Join(run, "daemon.log") + ")"
		}
		fmt.Fprintln(os.Stderr, "rcc:", s)
		return 1
	}
	return 0
}

type daemon struct {
	cfg  daemonConfig
	logf func(string, ...any)

	sessL, cmdL net.Listener

	root   *mount   // the project directory; its sshfs holds the mount namespace
	extras []*mount // Extra, inside that namespace

	mu         sync.Mutex
	token      string
	link       *resume.Conn
	mux        *yamux.Session
	muxReady   chan struct{}
	attaches   int
	detachedAt time.Time // zero while connected
	claude     *exec.Cmd
	claudeDone chan struct{}
	forwards   []net.Listener // Open.Ports
	stopping   bool           // end has begun: start starts nothing more

	ending   sync.Once
	finished chan struct{}
}

func newDaemon(cfg daemonConfig) (*daemon, error) {
	if cfg.Grace == 0 {
		cfg.Grace = DefaultGrace
	}
	if cfg.Log == nil {
		cfg.Log = log.New(io.Discard, "", 0)
	}
	if len(cfg.Launch) == 0 {
		cfg.Launch = []string{"sh", filepath.Join(cfg.Run, "launch.sh")}
	}
	if len(cfg.ForwardHosts) == 0 {
		cfg.ForwardHosts = []string{"127.0.0.1", "::1"}
	}
	if cfg.Managed == "" {
		cfg.Managed = "/etc/claude-code"
	}
	d := &daemon{cfg: cfg, logf: cfg.Log.Printf, root: newMount(cfg.Root), muxReady: make(chan struct{}),
		claudeDone: make(chan struct{}), finished: make(chan struct{})}
	for _, dir := range cfg.Extra {
		d.extras = append(d.extras, newMount(dir))
	}
	listen := func(name string) (net.Listener, error) {
		p := filepath.Join(cfg.Run, name)
		os.Remove(p)
		l, err := net.Listen("unix", p)
		if err == nil {
			os.Chmod(p, 0o600)
		}
		return l, err
	}
	var err error
	if d.sessL, err = listen("session.sock"); err != nil {
		return nil, err
	}
	if d.cmdL, err = listen("s"); err != nil {
		d.sessL.Close()
		return nil, err
	}
	os.WriteFile(filepath.Join(cfg.Run, "daemon.pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	if cfg.Root == "" {
		close(d.root.ready)
	}
	return d, nil
}

func (d *daemon) serve() {
	// Handled, not ignored: an ignored SIGHUP would be inherited by Claude
	// Code, and hanging it up would then do nothing.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP)
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		select {
		case <-term:
			d.end("terminated")
		case <-d.finished:
		}
	}()
	go d.acceptCommands()
	go d.supervise()
	go func() {
		for {
			c, err := d.sessL.Accept()
			if err != nil {
				return
			}
			go d.transport(c)
		}
	}()
	<-d.finished
}

// transport takes a new connection from rcc: hello, then resume the stream.
func (d *daemon) transport(c net.Conn) {
	c.SetDeadline(time.Now().Add(20 * time.Second))
	line, err := readLine(c, 256)
	c.SetDeadline(time.Time{})
	tok, ok := strings.CutPrefix(line, helloPrefix)
	if err != nil || !ok || tok == "" {
		c.Close()
		return
	}
	d.mu.Lock()
	if d.token == "" {
		d.token = tok
		os.WriteFile(filepath.Join(d.cfg.Run, "token"), []byte(tok+"\n"), 0o600)
	}
	if tok != d.token {
		d.mu.Unlock()
		io.WriteString(c, "error wrong session token\n")
		c.Close()
		return
	}
	if d.link == nil {
		d.link = resume.New(resume.Options{})
	}
	link := d.link
	d.mu.Unlock()
	if _, err := io.WriteString(c, "ok\n"); err != nil {
		c.Close()
		return
	}
	done, err := link.Attach(c)
	if err != nil {
		d.logf("attach: %v", err)
		return
	}
	// The multiplexer starts with the first attach that succeeds (not the
	// first connection: that one may drop before the stream resumed).
	d.mu.Lock()
	var newMux *yamux.Session
	if d.mux == nil {
		mux, err := yamux.Server(&wholeFrames{ReadWriteCloser: link}, muxConfig())
		if err != nil {
			d.mu.Unlock()
			d.end("yamux: " + err.Error())
			return
		}
		d.mux, newMux = mux, mux
	}
	d.attaches++
	n := d.attaches
	d.detachedAt = time.Time{}
	d.mu.Unlock()
	if newMux != nil {
		close(d.muxReady)
		go d.acceptStreams(newMux)
	}
	// No redraw here: the stream resumed where it was, so the screen is
	// as Claude Code left it (rcc asks for one if it printed on it).
	d.logf("connected (%d)", n)
	<-done
	d.mu.Lock()
	if !link.Attached() {
		d.detachedAt = time.Now()
		d.logf("connection lost; waiting up to %v", d.cfg.Grace)
	}
	d.mu.Unlock()
}

// supervise ends the session when rcc stays away for the grace period (or
// never connects).
func (d *daemon) supervise() {
	start := time.Now()
	for {
		select {
		case <-d.finished:
			return
		case <-time.After(time.Second):
		}
		d.mu.Lock()
		never := d.attaches == 0 && time.Since(start) > time.Minute
		away := !d.detachedAt.IsZero() && time.Since(d.detachedAt) > d.cfg.Grace
		d.mu.Unlock()
		if never {
			d.end("rcc never connected")
		}
		if away {
			d.end(fmt.Sprintf("no connection for %v", d.cfg.Grace))
		}
	}
}

func (d *daemon) acceptStreams(mux *yamux.Session) {
	for {
		st, err := mux.AcceptStream()
		if err != nil {
			return
		}
		go func() {
			var k [1]byte
			if _, err := io.ReadFull(st, k[:]); err != nil {
				st.Close()
				return
			}
			switch k[0] {
			case kindFiles:
				d.mountRoot(st)
			case kindExtra:
				d.mountExtra(st)
			case kindTerminal:
				d.terminal(st)
			default:
				st.Close()
			}
		}()
	}
}

// acceptCommands relays each rcc-shim connection to rcc as a new stream.
func (d *daemon) acceptCommands() {
	for {
		c, err := d.cmdL.Accept()
		if err != nil {
			return
		}
		go func() {
			select {
			case <-d.muxReady:
			case <-d.finished:
				c.Close()
				return
			}
			st, err := d.mux.OpenStream()
			if err != nil {
				c.Close()
				return
			}
			splice(c, st)
		}()
	}
}

// forward listens on the server's loopback for each of ports and relays
// the connections to rcc (kindForward). It returns the port it listens on
// for each: the same one, or another when that is taken (another session
// forwards it too); and warnings for Claude Code's stderr.
func (d *daemon) forward(ports []int) (on map[int]int, warnings []string) {
	on = map[int]int{}
	for _, p := range ports {
		q := p
		for i, host := range d.cfg.ForwardHosts {
			l, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(q)))
			if err != nil && i == 0 {
				d.logf("forward %s port %d: %v; another port", host, p, err)
				l, err = net.Listen("tcp", net.JoinHostPort(host, "0"))
			}
			if err != nil {
				d.logf("forward %s port %d: %v", host, q, err)
				if i == 0 {
					warnings = append(warnings, fmt.Sprintf("rcc: no port on the server for port %d here: %v\n", p, err))
					break
				}
				continue
			}
			if i == 0 {
				q = l.Addr().(*net.TCPAddr).Port
				on[p] = q
			}
			d.mu.Lock()
			d.forwards = append(d.forwards, l)
			d.mu.Unlock()
			go d.relay(l, p)
		}
	}
	return on, warnings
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

// writeFiles writes files into RUN and the editors' lock files into RUN/ide,
// the session's own (mount.sh shows it at the account's ide directory), with
// the ports changed as forward chose (ports).
func (d *daemon) writeFiles(files map[string][]byte, ide map[int]json.RawMessage, ports map[int]int) {
	for name, b := range files {
		if name == "" || strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, ".") {
			continue
		}
		os.WriteFile(filepath.Join(d.cfg.Run, name), []byte(remapPorts(string(b), ports)), 0o600)
	}
	dir := filepath.Join(d.cfg.Run, "ide")
	for p, b := range ide {
		if q := ports[p]; q != 0 {
			os.MkdirAll(dir, 0o700)
			os.WriteFile(filepath.Join(dir, strconv.Itoa(q)+".lock"), b, 0o600)
		}
	}
}

// relay hands each connection to l to rcc, for port.
func (d *daemon) relay(l net.Listener, port int) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			select {
			case <-d.muxReady:
			case <-d.finished:
				c.Close()
				return
			}
			st, err := d.mux.OpenStream()
			if err == nil {
				_, err = fmt.Fprintf(st, "%c%d\n", kindForward, port)
			}
			if err != nil {
				c.Close()
				return
			}
			splice(c, st)
		}()
	}
}

// hangUpWait is how long Claude Code has to end after rcc's terminal was
// closed. It gives its SessionEnd hooks up to 60 s.
var hangUpWait = 70 * time.Second

// hangUp ends Claude Code: by itself, or by force after wait.
func (d *daemon) hangUp(claude *exec.Cmd, wait time.Duration) {
	select {
	case <-d.claudeDone:
		return
	default:
	}
	syscall.Kill(-claude.Process.Pid, syscall.SIGHUP)
	select {
	case <-d.claudeDone:
	case <-time.After(wait):
		d.logf("Claude Code did not end within %v; killing it", wait)
		syscall.Kill(-claude.Process.Pid, syscall.SIGKILL)
	}
}

// end stops everything and removes the session's directory.
func (d *daemon) end(reason string) {
	d.ending.Do(func() {
		d.logf("ending: %s", reason)
		d.sessL.Close()
		d.cmdL.Close()
		d.mu.Lock()
		d.stopping = true
		claude, link, mux := d.claude, d.link, d.mux
		for _, l := range d.forwards {
			l.Close()
		}
		d.mu.Unlock()
		if claude != nil {
			d.hangUp(claude, 5*time.Second)
		}
		if mux != nil {
			mux.Close()
		}
		if link != nil {
			link.Close()
		}
		for _, m := range d.extras { // their mounts go with the namespace
			m.signal(syscall.SIGTERM)
		}
		d.root.signal(syscall.SIGTERM) // its namespace goes with it
		if d.root.cmd != nil {
			select {
			case <-d.root.exited:
			case <-time.After(3 * time.Second):
				d.root.signal(syscall.SIGKILL)
			}
		}
		os.RemoveAll(d.cfg.Run)
		close(d.finished)
	})
}

// start starts cmd and records it in *as, unless the session is ending: end
// stops what is recorded, and nothing may start behind its back.
func (d *daemon) start(cmd *exec.Cmd, as **exec.Cmd) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopping {
		return errors.New("the session is ending")
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	*as = cmd
	return nil
}
