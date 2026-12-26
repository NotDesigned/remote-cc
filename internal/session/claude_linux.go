//go:build linux

package session

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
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
)

// terminal starts Claude Code on the stream: in a pseudo-terminal, or with
// pipes for its stdin, stdout and stderr (Open.Pipe).
func (d *daemon) terminal(st *yamux.Stream) {
	pc := proto.NewConn(st)
	open, files, err := readOpen(pc)
	if err != nil {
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
	if err := d.mounted(); err != nil {
		fail(err.Error(), "mount failed")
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
	d.writeFiles(files, open.IDE, ports)
	env := map[string]string{}
	for k, v := range open.Env {
		env[k] = remapPorts(v, ports)
	}
	if v, err := strconv.Atoi(env[SSEPortEnv]); err == nil && ports[v] != 0 {
		env[SSEPortEnv] = strconv.Itoa(ports[v])
	}
	cmd := exec.Command(d.cfg.Launch[0], d.cfg.Launch[1:]...)
	cmd.Env = terminalEnv(os.Environ(), env, open.Pipe)
	run := d.startPTY
	if open.Pipe {
		run = d.startPipes
	}
	p, err := run(cmd, pc, open)
	if err != nil {
		fail("starting Claude Code: "+err.Error(), "launch failed")
		return
	}

	closed := make(chan struct{})
	go func() { // rcc → Claude Code
		defer close(closed)
		defer p.stdin.Close()
		for {
			f, err := pc.Read()
			if err != nil {
				return
			}
			switch f.Type {
			case tData:
				p.stdin.Write(f.Payload)
			case tStdinEOF:
				p.stdin.Close()
			case tResize:
				var s Size
				if p.term != nil && json.Unmarshal(f.Payload, &s) == nil {
					p.term.resize(s)
				}
			case tRedraw:
				if p.term != nil {
					p.term.redraw()
				}
			case tStdoutGone:
				if p.stdout != nil {
					p.stdout.Close()
				}
			case tHangup:
				go d.hangUp(cmd, hangUpWait)
			case tSignal:
				var s proto.Signal
				if json.Unmarshal(f.Payload, &s) == nil {
					if sig, ok := signals[s.Name]; ok {
						d.logf("signal %s from rcc", s.Name)
						syscall.Kill(-cmd.Process.Pid, sig)
					}
				}
			}
		}
	}()

	cmd.Wait()
	close(d.claudeDone)
	code := exitCode(cmd.ProcessState)
	d.logf("Claude Code exited: %d", code)
	p.drain()
	pc.WriteJSON(tExit, Exit{Code: code})
	// rcc closes the stream once it has the exit code; it may first have
	// to reconnect, within the grace period.
	select {
	case <-closed:
	case <-d.finished:
	}
	d.end("Claude Code exited")
}

// readOpen reads what rcc sends before anything else: the files for RUN, then
// Open.
func readOpen(pc *proto.Conn) (open Open, files map[string][]byte, err error) {
	files = map[string][]byte{}
	for name := ""; ; {
		f, err := pc.Read()
		if err != nil {
			return open, nil, err
		}
		switch f.Type {
		case tFile:
			name = string(f.Payload)
			files[name] = nil
		case tData:
			files[name] = append(files[name], f.Payload...)
		case tOpen:
			return open, files, json.Unmarshal(f.Payload, &open)
		default:
			return open, nil, fmt.Errorf("frame %d before the session is open", f.Type)
		}
	}
}

// program is Claude Code as rcc drives it: in a pseudo-terminal, or with pipes.
type program struct {
	stdin  *proto.Input
	term   *window  // the pseudo-terminal's
	stdout *os.File // pipes: where its stdout is read
	drain  func()   // waits for what it printed last
}

// startPTY starts cmd in a new pseudo-terminal, its output going to pc.
func (d *daemon) startPTY(cmd *exec.Cmd, pc *proto.Conn, open Open) (*program, error) {
	master, slave, err := openPTY()
	if err != nil {
		return nil, fmt.Errorf("pseudo-terminal: %w", err)
	}
	defer slave.Close()
	term := &window{master: master}
	term.resize(open.Size)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := d.start(cmd, &d.claude); err != nil {
		master.Close()
		return nil, err
	}
	output := make(chan struct{})
	go func() {
		defer close(output)
		relayOutput(pc, tData, master, nil)
	}()
	return &program{
		// The end of rcc's input is not the terminal's.
		stdin: proto.NewInput(struct {
			io.Writer
			io.Closer
		}{master, io.NopCloser(nil)}),
		term: term,
		drain: func() { // background children may keep the terminal open
			select {
			case <-output:
			case <-time.After(500 * time.Millisecond):
			}
		},
	}, nil
}

// startPipes starts cmd with pipes: its stdout goes to pc as tData, its
// stderr as tStderr (stdin is /dev/null with Open.NoStdin). drain waits until
// both are empty: everything Claude Code wrote, however long it takes to
// send, but not for a background child that holds a pipe open without writing.
func (d *daemon) startPipes(cmd *exec.Cmd, pc *proto.Conn, open Open) (*program, error) {
	var stdin io.WriteCloser = nullStdin{}
	if !open.NoStdin {
		var err error
		if stdin, err = cmd.StdinPipe(); err != nil {
			return nil, err
		}
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer outW.Close()
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		return nil, err
	}
	defer errW.Close()
	cmd.Stdout, cmd.Stderr = outW, errW
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := d.start(cmd, &d.claude); err != nil {
		outR.Close()
		errR.Close()
		return nil, err
	}
	var exited atomic.Bool
	drained := make(chan struct{}, 2)
	relay := func(t proto.FrameType, r *os.File) {
		relayOutput(pc, t, r, &exited)
		r.Close()
		drained <- struct{}{}
	}
	go relay(tData, outR)
	go relay(tStderr, errR)
	return &program{stdin: proto.NewInput(stdin), stdout: outR, drain: func() {
		exited.Store(true)
		outR.SetReadDeadline(time.Now().Add(time.Second))
		errR.SetReadDeadline(time.Now().Add(time.Second))
		<-drained
		<-drained
	}}, nil
}

// nullStdin is where input goes that Claude Code does not get.
type nullStdin struct{}

func (nullStdin) Write(p []byte) (int, error) { return len(p), nil }
func (nullStdin) Close() error                { return nil }

// relayOutput sends what r yields to pc as frames of type t. Once exited is
// set, Claude Code is gone: what is left is in the pipe already, or a
// background child's, which gets a second for each read.
func relayOutput(pc *proto.Conn, t proto.FrameType, r *os.File, exited *atomic.Bool) {
	buf := make([]byte, 32<<10)
	for {
		if exited != nil && exited.Load() {
			r.SetReadDeadline(time.Now().Add(time.Second))
		}
		n, err := r.Read(buf)
		if n > 0 && pc.Write(t, buf[:n]) != nil {
			return
		}
		if err != nil {
			return
		}
	}
}

// signals are proto.Signal's names.
var signals = map[string]syscall.Signal{"INT": syscall.SIGINT, "TERM": syscall.SIGTERM, "HUP": syscall.SIGHUP,
	"QUIT": syscall.SIGQUIT, "KILL": syscall.SIGKILL}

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

// window is the size of a pseudo-terminal: rcc's terminal's, but for the
// moment of a redraw.
type window struct {
	master *os.File
	mu     sync.Mutex
	size   Size
}

func (w *window) resize(s Size) {
	if s.Rows == 0 || s.Cols == 0 {
		s = Size{Rows: 24, Cols: 80}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.size = s
	w.set(s)
}

// redraw makes Claude Code repaint (rcc's status line took a line of the
// screen): a size change sends it SIGWINCH. Only the height changes, one
// row for a moment: Ink erases its last frame by counting lines, and a
// different width wraps them differently, leaving a copy of the frame on
// the screen. Another redraw or a new size may come in that moment.
func (w *window) redraw() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.size.Rows < 2 {
		return
	}
	w.set(Size{Rows: w.size.Rows - 1, Cols: w.size.Cols})
	time.AfterFunc(150*time.Millisecond, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.set(w.size)
	})
}

func (w *window) set(s Size) {
	unix.IoctlSetWinsize(int(w.master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: s.Rows, Col: s.Cols})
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

// passable: the daemon takes these from rcc (whatever rcc sends, it never
// takes the rest).
func passable(k string) bool {
	if slices.Contains(TerminalEnv, k) || slices.Contains(AuthEnv, k) || k == SSEPortEnv {
		return true
	}
	return ClaudeVar(k)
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
