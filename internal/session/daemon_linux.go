//go:build linux

package session

import (
	"bytes"
	_ "embed"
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hashicorp/yamux"
	"golang.org/x/sys/unix"

	"remote-cc/internal/proto"
	"remote-cc/internal/resume"
)

const daemonChildEnv = "RCC_DAEMON_CHILD"

// mountScript runs in a private mount namespace (unshare -m): it binds the
// history profile over the account's projects/ and history.jsonl, shows the
// account's config dir at ~/.claude, then becomes sshfs on stdio, mounting
// the project directory (see mount.sh for its arguments).
//
//go:embed mount.sh
var mountScript string

// sshfs' directory cache matters for speed: a listing brings every entry's
// attributes in one round trip, and without it each file costs its own round
// trip to the computer. Files also change there (commands and git run
// there), so it is kept short (5s), and "not found" is never cached (git
// creating a worktree and Claude checking it right after).
const sshfsOptions = "slave,dir_cache=yes,dcache_timeout=5,attr_timeout=1,entry_timeout=1,negative_timeout=0"

// daemonConfig describes one session on the server.
type daemonConfig struct {
	Run     string // the session's directory: sockets, token, launch.sh
	Root    string // project directory to mount ("" = no mount, for tests)
	Prof    string // history profile directory, "" = the account's own
	Cfg     string // the account's config directory (CLAUDE_CONFIG_DIR)
	HomeCfg string // the ~/.claude to cover with Cfg, "" = leave it (mount.sh)
	DefCfg  string // the default config dir (mount.sh)
	Shared  string // lib/account.sh's shared_dir (mount.sh)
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
		Extra: lines(os.Getenv("EXTRA")), Log: log.New(os.Stderr, "", log.LstdFlags)}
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

	mu         sync.Mutex
	token      string
	link       *resume.Conn
	mux        *yamux.Session
	muxReady   chan struct{}
	attaches   int
	detachedAt time.Time // zero while connected
	term       *os.File  // pseudo-terminal master, once Claude Code runs

	mounted   chan struct{} // closed when the project directory (and Extra) is mounted
	mountErr  chan string   // why the mount failed
	fsPid     int
	fsStopped chan struct{}
	rootUp    chan struct{} // closed when the project directory is mounted
	extraLeft int           // Extra directories not mounted yet
	extraPids []int         // their sshfs

	claude     *exec.Cmd
	claudeDone chan struct{}
	forwards   []net.Listener // Open.Ports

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
	d := &daemon{cfg: cfg, logf: cfg.Log.Printf, muxReady: make(chan struct{}), mounted: make(chan struct{}),
		mountErr: make(chan string, 1+len(cfg.Extra)), fsStopped: make(chan struct{}), claudeDone: make(chan struct{}),
		finished: make(chan struct{}), rootUp: make(chan struct{}), extraLeft: len(cfg.Extra)}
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
		close(d.rootUp)
		close(d.mounted)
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
				d.files(st)
			case kindExtra:
				d.extra(st)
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

// files runs sshfs on the stream, in a private mount namespace.
func (d *daemon) files(st *yamux.Stream) {
	if d.cfg.Root == "" {
		st.Close()
		return
	}
	opts := fmt.Sprintf("%s,uid=%d,gid=%d", sshfsOptions, os.Getuid(), os.Getgid())
	cmd := exec.Command("unshare", "-m", "--propagation", "private", "sh", "-c", mountScript, "sh",
		d.cfg.Root, opts, d.cfg.Prof, d.cfg.Cfg, d.cfg.HomeCfg, d.cfg.DefCfg, d.cfg.Shared, filepath.Join(d.cfg.Run, "ide"),
		filepath.Join(d.cfg.Run, "notes.md"), "/etc/claude-code")
	var errBuf limitedBuffer
	cmd.Stderr = io.MultiWriter(&errBuf, d.cfg.Log.Writer())
	inR, inW, err1 := os.Pipe()
	outR, outW, err2 := os.Pipe()
	if err := errors.Join(err1, err2); err != nil {
		d.mountErr <- err.Error()
		return
	}
	cmd.Stdin, cmd.Stdout = inR, outW
	if err := cmd.Start(); err != nil {
		d.mountErr <- err.Error()
		return
	}
	inR.Close()
	outW.Close()
	d.mu.Lock()
	d.fsPid = cmd.Process.Pid
	d.mu.Unlock()
	os.WriteFile(filepath.Join(d.cfg.Run, "pid"), []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600)
	go func() { io.Copy(inW, st); inW.Close() }()
	go func() { io.Copy(st, outR); outR.Close() }()
	exited := make(chan struct{})
	go func() {
		err := cmd.Wait()
		d.logf("sshfs exited: %v", err)
		close(exited)
		close(d.fsStopped)
		st.Close()
	}()
	// Mounted once the mount point answers inside the namespace.
	deadline := time.Now().Add(60 * time.Second)
	for {
		check := exec.Command("nsenter", "-t", strconv.Itoa(cmd.Process.Pid), "-m", "--", "mountpoint", "-q", d.cfg.Root)
		if check.Run() == nil {
			close(d.rootUp)
			d.mountedOne()
			return
		}
		select {
		case <-exited:
			d.mountErr <- "the file mount on the server failed:\n" + strings.TrimSpace(errBuf.String())
			return
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			d.mountErr <- "timed out waiting for sshfs on the server"
			return
		}
	}
}

// lines splits s into its non-empty lines (EXTRA: one path per line).
func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// mountedOne counts a mount that is up: the project directory, or one of
// Extra. Claude Code starts once all are.
func (d *daemon) mountedOne() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.extraLeft == 0 {
		close(d.mounted)
	} else {
		d.extraLeft--
	}
}

// extra mounts one more directory (a kindExtra stream: its path, then
// SFTP) at the same path, inside the session's mount namespace.
func (d *daemon) extra(st *yamux.Stream) {
	dir, err := readLine(st, 4096)
	if err != nil || !slices.Contains(d.cfg.Extra, dir) {
		st.Close()
		return
	}
	select {
	case <-d.rootUp:
	case <-d.finished:
		st.Close()
		return
	}
	d.mu.Lock()
	ns := d.fsPid
	d.mu.Unlock()
	// Its missing parents are created here, and removed when the session ends.
	first := dir
	for {
		parent := filepath.Dir(first)
		if _, err := os.Stat(parent); err == nil || parent == first {
			break
		}
		first = parent
	}
	if _, err := os.Stat(dir); err != nil {
		f, err := os.OpenFile(filepath.Join(d.cfg.Run, "created-extra"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			fmt.Fprintf(f, "%s\t%s\n", dir, first)
			f.Close()
		}
	}
	opts := fmt.Sprintf("%s,uid=%d,gid=%d", sshfsOptions, os.Getuid(), os.Getgid())
	cmd := exec.Command("nsenter", "-t", strconv.Itoa(ns), "-m", "--", "sh", "-c",
		`mkdir -p "$1" && exec sshfs -f -o "$2" ":$1" "$1"`, "sh", dir, opts)
	var errBuf limitedBuffer
	cmd.Stderr = io.MultiWriter(&errBuf, d.cfg.Log.Writer())
	inR, inW, err1 := os.Pipe()
	outR, outW, err2 := os.Pipe()
	if err := errors.Join(err1, err2); err != nil {
		d.mountErr <- err.Error()
		return
	}
	cmd.Stdin, cmd.Stdout = inR, outW
	if err := cmd.Start(); err != nil {
		d.mountErr <- err.Error()
		return
	}
	inR.Close()
	outW.Close()
	d.mu.Lock()
	d.extraPids = append(d.extraPids, cmd.Process.Pid)
	d.mu.Unlock()
	go func() { io.Copy(inW, st); inW.Close() }()
	go func() { io.Copy(st, outR); outR.Close() }()
	exited := make(chan struct{})
	go func() {
		err := cmd.Wait()
		d.logf("sshfs for %s exited: %v", dir, err)
		close(exited)
		st.Close()
	}()
	deadline := time.Now().Add(60 * time.Second)
	for {
		check := exec.Command("nsenter", "-t", strconv.Itoa(ns), "-m", "--", "mountpoint", "-q", dir)
		if check.Run() == nil {
			d.mountedOne()
			return
		}
		select {
		case <-exited:
			d.mountErr <- "mounting " + dir + " on the server failed:\n" + strings.TrimSpace(errBuf.String())
			return
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			d.mountErr <- "timed out waiting for sshfs on the server (" + dir + ")"
			return
		}
	}
}

// terminal starts Claude Code on the stream: in a pseudo-terminal, or with
// pipes for its stdin, stdout and stderr (Open.Pipe).
func (d *daemon) terminal(st *yamux.Stream) {
	pc := proto.NewConn(st)
	f, err := pc.Read()
	var open Open
	if err != nil || f.Type != tOpen || json.Unmarshal(f.Payload, &open) != nil {
		st.Close()
		return
	}
	// fail tells rcc why the session could not start, waits until it has
	// read that, and ends the session.
	fail := func(msg, reason string) {
		pc.Write(tError, []byte(msg))
		d.waitClosed(st)
		d.end(reason)
	}
	select {
	case <-d.mounted:
	case msg := <-d.mountErr:
		fail(msg, "mount failed")
		return
	}
	ports, warnings := d.forward(open.Ports)
	for _, w := range warnings {
		t := tStderr
		if !open.Pipe {
			t, w = tData, strings.ReplaceAll(w, "\n", "\r\n")
		}
		pc.Write(t, []byte(w))
	}
	d.writeFiles(open, ports)
	env := map[string]string{}
	for k, v := range open.Env {
		env[k] = remapPorts(v, ports)
	}
	if v, err := strconv.Atoi(env[SSEPortEnv]); err == nil && ports[v] != 0 {
		env[SSEPortEnv] = strconv.Itoa(ports[v])
	}
	cmd := exec.Command(d.cfg.Launch[0], d.cfg.Launch[1:]...)
	cmd.Env = terminalEnv(os.Environ(), env, open.Pipe)
	var (
		out   func() // waits for what Claude Code printed last
		input func(proto.Frame)
	)
	if open.Pipe {
		out, input, err = d.startPipes(cmd, pc, open.NoStdin)
	} else {
		out, input, err = d.startPTY(cmd, pc, open.Size)
	}
	if err != nil {
		fail("starting Claude Code: "+err.Error(), "launch failed")
		return
	}
	d.mu.Lock()
	d.claude = cmd
	d.mu.Unlock()

	closed := make(chan struct{})
	go func() { // rcc → Claude Code
		defer close(closed)
		for {
			f, err := pc.Read()
			if err != nil {
				return
			}
			switch f.Type {
			case tHangup:
				syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
			case tSignal:
				var s proto.Signal
				if json.Unmarshal(f.Payload, &s) == nil {
					if sig, ok := signalNamed(s.Name); ok {
						d.logf("signal %s from rcc", s.Name)
						syscall.Kill(-cmd.Process.Pid, sig)
					}
				}
			case tRedraw:
				go d.redraw()
			default:
				input(f)
			}
		}
	}()

	cmd.Wait()
	close(d.claudeDone)
	code := exitCode(cmd.ProcessState)
	d.logf("Claude Code exited: %d", code)
	out()
	pc.WriteJSON(tExit, Exit{Code: code})
	// rcc closes the stream once it has the exit code; it may first have
	// to reconnect, within the grace period.
	select {
	case <-closed:
	case <-d.finished:
	}
	d.end("Claude Code exited")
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

// writeFiles writes open's Files into RUN and the editors' lock files into
// RUN/ide, the session's own (mount.sh shows it at the account's ide
// directory), with the ports changed as forward chose (ports).
func (d *daemon) writeFiles(open Open, ports map[int]int) {
	for name, b := range open.Files {
		if name == "" || strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, ".") {
			continue
		}
		os.WriteFile(filepath.Join(d.cfg.Run, name), []byte(remapPorts(string(b), ports)), 0o600)
	}
	dir := filepath.Join(d.cfg.Run, "ide")
	for p, b := range open.IDE {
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

// startPTY starts cmd in a new pseudo-terminal of size, its output going to
// pc. out waits briefly for the last of it (background children may keep
// the terminal open); input takes rcc's keys and window sizes.
func (d *daemon) startPTY(cmd *exec.Cmd, pc *proto.Conn, size Size) (out func(), input func(proto.Frame), err error) {
	master, slave, err := openPTY()
	if err != nil {
		return nil, nil, fmt.Errorf("pseudo-terminal: %w", err)
	}
	setSize(master, size)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		slave.Close()
		master.Close()
		return nil, nil, err
	}
	slave.Close()
	d.mu.Lock()
	d.term = master
	d.mu.Unlock()
	output := make(chan struct{})
	go func() { // pseudo-terminal → rcc
		defer close(output)
		buf := make([]byte, 32<<10)
		for {
			n, err := master.Read(buf)
			if n > 0 {
				if pc.Write(tData, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	out = func() {
		select {
		case <-output:
		case <-time.After(500 * time.Millisecond):
		}
	}
	input = func(f proto.Frame) {
		switch f.Type {
		case tData:
			master.Write(f.Payload)
		case tResize:
			var s Size
			if json.Unmarshal(f.Payload, &s) == nil {
				setSize(master, s)
			}
		}
	}
	return out, input, nil
}

// startPipes starts cmd with pipes: its stdout goes to pc as tData, its
// stderr as tStderr, and rcc's tData and tStdinEOF feed its stdin (or
// stdin is /dev/null, noStdin). out waits until both outputs are drained:
// everything Claude Code wrote, however long it takes to send, but not
// for a background child that holds a pipe open without writing.
func (d *daemon) startPipes(cmd *exec.Cmd, pc *proto.Conn, noStdin bool) (out func(), input func(proto.Frame), err error) {
	var stdin *proto.Input
	if !noStdin {
		w, err := cmd.StdinPipe()
		if err != nil {
			return nil, nil, err
		}
		stdin = proto.NewInput(w)
	}
	var readers [2]*os.File
	var writers [2]*os.File
	for i := range readers {
		if readers[i], writers[i], err = os.Pipe(); err != nil {
			return nil, nil, err
		}
	}
	cmd.Stdout, cmd.Stderr = writers[0], writers[1]
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	for _, w := range writers {
		w.Close()
	}
	if err != nil {
		for _, r := range readers {
			r.Close()
		}
		return nil, nil, err
	}
	var exited atomic.Bool
	drained := make([]chan struct{}, 2)
	for i, t := range []proto.FrameType{tData, tStderr} {
		drained[i] = make(chan struct{})
		go func(r *os.File, t proto.FrameType, done chan struct{}) {
			defer close(done)
			defer r.Close()
			buf := make([]byte, 32<<10)
			for {
				if exited.Load() {
					// Claude Code is gone: what is left is in the
					// pipe already, or a background child's.
					r.SetReadDeadline(time.Now().Add(time.Second))
				}
				n, err := r.Read(buf)
				if n > 0 {
					if pc.Write(t, buf[:n]) != nil {
						return
					}
				}
				if err != nil {
					return
				}
			}
		}(readers[i], t, drained[i])
	}
	out = func() {
		exited.Store(true)
		for _, r := range readers {
			r.SetReadDeadline(time.Now().Add(time.Second))
		}
		for _, c := range drained {
			<-c
		}
	}
	input = func(f proto.Frame) {
		switch {
		case f.Type == tStdoutGone:
			readers[0].Close()
		case stdin == nil:
		case f.Type == tData:
			stdin.Write(f.Payload)
		case f.Type == tStdinEOF:
			stdin.Close()
		}
	}
	return out, input, nil
}

// signalNamed maps proto.Signal names to signals.
func signalNamed(name string) (syscall.Signal, bool) {
	s, ok := map[string]syscall.Signal{"INT": syscall.SIGINT, "TERM": syscall.SIGTERM, "HUP": syscall.SIGHUP,
		"QUIT": syscall.SIGQUIT, "KILL": syscall.SIGKILL}[name]
	return s, ok
}

// waitClosed waits until rcc closes the stream (it has read the message).
func (d *daemon) waitClosed(st *yamux.Stream) {
	done := make(chan struct{})
	go func() { io.Copy(io.Discard, st); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Minute):
	case <-d.finished:
	}
}

// redraw makes Claude Code repaint (rcc's status line took a line of the
// screen): a size change sends it SIGWINCH. Only the height changes, one
// row for a moment: Ink erases its last frame by counting lines, and a
// different width wraps them differently, leaving a copy of the frame on
// the screen.
func (d *daemon) redraw() {
	d.mu.Lock()
	m := d.term
	d.mu.Unlock()
	if m == nil {
		return
	}
	ws, err := unix.IoctlGetWinsize(int(m.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Row < 2 {
		return
	}
	setSize(m, Size{Rows: ws.Row - 1, Cols: ws.Col})
	time.Sleep(150 * time.Millisecond)
	// Unless rcc sent a new size meanwhile.
	if now, err := unix.IoctlGetWinsize(int(m.Fd()), unix.TIOCGWINSZ); err == nil && now.Row == ws.Row-1 && now.Col == ws.Col {
		setSize(m, Size{Rows: ws.Row, Cols: ws.Col})
	}
}

// end stops everything and removes the session's directory.
func (d *daemon) end(reason string) {
	d.ending.Do(func() {
		d.logf("ending: %s", reason)
		d.sessL.Close()
		d.cmdL.Close()
		d.mu.Lock()
		claude, fsPid, link, mux, extraPids := d.claude, d.fsPid, d.link, d.mux, d.extraPids
		for _, l := range d.forwards {
			l.Close()
		}
		d.mu.Unlock()
		if claude != nil {
			select {
			case <-d.claudeDone:
			default:
				syscall.Kill(-claude.Process.Pid, syscall.SIGHUP)
				select {
				case <-d.claudeDone:
				case <-time.After(5 * time.Second):
					syscall.Kill(-claude.Process.Pid, syscall.SIGKILL)
				}
			}
		}
		if mux != nil {
			mux.Close()
		}
		if link != nil {
			link.Close()
		}
		for _, p := range extraPids { // their mounts go with the namespace
			syscall.Kill(p, syscall.SIGTERM)
		}
		if fsPid != 0 {
			syscall.Kill(fsPid, syscall.SIGTERM) // sshfs; its namespace goes with it
			select {
			case <-d.fsStopped:
			case <-time.After(3 * time.Second):
				syscall.Kill(fsPid, syscall.SIGKILL)
			}
		}
		removeRun(d.cfg.Run, d.cfg.Root)
		close(d.finished)
	})
}

// removeRun removes the directories created for the mount points (recorded
// in RUN/created and RUN/created-extra) and RUN itself.
func removeRun(run, root string) {
	if b, err := os.ReadFile(filepath.Join(run, "created")); err == nil && root != "" {
		removeUpTo(root, strings.TrimSpace(string(b)))
	}
	if b, err := os.ReadFile(filepath.Join(run, "created-extra")); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if dir, first, ok := strings.Cut(l, "\t"); ok {
				removeUpTo(dir, first)
			}
		}
	}
	os.RemoveAll(run)
}

// removeUpTo removes the empty directory dir and its parents up to first.
func removeUpTo(dir, first string) {
	for p := dir; ; p = filepath.Dir(p) {
		if os.Remove(p) != nil || p == first || p == "/" {
			break
		}
	}
}

// terminalEnv is Claude Code's environment: the daemon's own (base) with
// what rcc passes on (from; only the variables passable allows: the
// terminal's, as ssh -t would pass them, and those that configure Claude
// Code). In a pseudo-terminal TERM defaults to xterm-256color; with pipes
// (pipe) there is no terminal, and TERM only if rcc had one.
func terminalEnv(base []string, from map[string]string, pipe bool) []string {
	var env []string
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if slices.Contains(TerminalEnv, k) || k == daemonChildEnv {
			continue
		}
		if _, over := from[k]; over && passable(k) {
			continue
		}
		env = append(env, kv)
	}
	keys := make([]string, 0, len(from))
	for k, v := range from {
		if v != "" && passable(k) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		env = append(env, k+"="+from[k])
	}
	if from["TERM"] == "" && !pipe {
		env = append(env, "TERM=xterm-256color")
	}
	return env
}

func exitCode(ps *os.ProcessState) int {
	if ps == nil {
		return 1
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}

func openPTY() (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	if err = unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err == nil {
		var n uint32
		if n, err = unix.IoctlGetUint32(int(master.Fd()), unix.TIOCGPTN); err == nil {
			slave, err = os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|syscall.O_NOCTTY, 0)
		}
	}
	if err != nil {
		master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}

func setSize(f *os.File, s Size) {
	if s.Rows == 0 || s.Cols == 0 {
		s = Size{Rows: 24, Cols: 80}
	}
	unix.IoctlSetWinsize(int(f.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: s.Rows, Col: s.Cols})
}

// limitedBuffer keeps the first 8 KiB written (sshfs' error messages).
type limitedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if room := 8<<10 - l.b.Len(); room > 0 {
		l.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
