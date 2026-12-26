package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"remote-cc/internal/proto"
	"remote-cc/internal/resume"
)

// ClientConfig is what Run needs from rcc.
type ClientConfig struct {
	Token string
	// Connect returns a new connection to the daemon: the first one starts
	// the session on the server, later ones reach the running daemon.
	Connect func(first bool) (io.ReadWriteCloser, error)
	// Files serves the project directory to sshfs over rw.
	Files func(rw io.ReadWriteCloser) error
	// Commands serves the commands rcc-shim sends (one connection each).
	Commands func(l net.Listener) error

	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Terminal       Terminal // nil: not a terminal (no raw mode, fixed size)
	Env            map[string]string
	// Pipe runs Claude Code without a pseudo-terminal: Stdin, Stdout and
	// Stderr are its own, byte for byte, and the end of Stdin reaches it
	// (unless NoStdin: its stdin is then /dev/null and Stdin is not read).
	// Terminal must be nil.
	Pipe, NoStdin bool
	// Signals (pipe mode) carries the names of signals for Claude Code
	// ("INT", "TERM", "HUP"). One that comes while the connection is down
	// gives up reconnecting.
	Signals <-chan string
	// Extra are more directories to mount, besides the project directory
	// (the daemon's EXTRA): each is served by ExtraFiles.
	Extra      []string
	ExtraFiles func(dir string, rw io.ReadWriteCloser) error
	// Ports are forwarded from the server's loopback to this computer's
	// (Open.Ports), with the editors' lock files IDE (Open.IDE). RunFiles
	// (name → contents) are written into the session's directory on the
	// server before Claude Code starts.
	Ports    []int
	IDE      map[int]json.RawMessage
	RunFiles map[string][]byte

	// Hangup ends Claude Code (SIGHUP to it on the server).
	Hangup <-chan struct{}
	// Grace is the daemon's grace period (default DefaultGrace): reconnect
	// gives up a minute after it. It is not sent to the daemon, which keeps
	// its own default, so rcc leaves it at DefaultGrace.
	Grace time.Duration
	Logf  func(string, ...any)
	// Backoff is the wait before each reconnect attempt; default none for
	// the first, then 1s, 2s, 4s, 8s, then 10s.
	Backoff func(attempt int) time.Duration
	// Reconnecting is called when the shared ssh connection may no longer do
	// for the next attempt, with the reason. At the start of an outage: why
	// the connection was lost (resume.ErrSilent: nothing was heard for too
	// long, so the shared one is most likely dead too); an outage that starts
	// while an attempt alongside is under way skips the call. Else ErrQuiet:
	// the shared one must be kept from carrying new connections, but not
	// ended, as what it carries may yet go on. That is before each attempt
	// alongside a quiet connection, and after an attempt that got through
	// but was not answered: the network went away again, and with it the ssh
	// connection just made.
	Reconnecting func(reason error)
	// QuietAfter: once nothing was heard for this long, a new connection is
	// tried alongside the quiet one, and takes over once the daemon answers
	// on it (default 15s; negative: never). The quiet one is given up only
	// much later (resume.DefaultDeadAfter): on a lossy link TCP stalls for
	// that long and then carries on.
	QuietAfter time.Duration
	// NetworkEvery is how often this computer's network addresses are
	// checked for a change (default 2s; negative: never).
	NetworkEvery time.Duration
}

// ErrQuiet: nothing was heard for a while (ClientConfig.QuietAfter).
var ErrQuiet = errors.New("nothing heard for a while")

// errLostWhileEnding: the connection was lost after a hangup was asked for.
var errLostWhileEnding = errors.New("connection lost while ending the session")

// DefaultQuietAfter is ClientConfig.QuietAfter's default: three pings
// missed. A lossy link stalls TCP about this long now and then; whichever of
// the old connection and a new one gets through first carries on.
const DefaultQuietAfter = 15 * time.Second

// quietShowAfter: a quiet connection shows on the status line once it has
// been quiet this long more (and neither it nor a new one is through).
var quietShowAfter = 5 * time.Second

// answerWait is how long a new connection has to answer the hello, and then
// the resume handshake: a frozen server may accept it and say nothing.
var answerWait = 20 * time.Second

// StartError: the first connection did not reach a session daemon (the
// server-side start failed; its stderr says why).
type StartError struct{ Err error }

func (e *StartError) Error() string { return e.Err.Error() }
func (e *StartError) Unwrap() error { return e.Err }

// Terminal is this side's terminal.
type Terminal interface {
	MakeRaw() (restore func(), err error)
	Size() (Size, bool)
	// WatchSize calls changed when the window size changes, until stop is
	// closed.
	WatchSize(stop <-chan struct{}, changed func(Size))
}

func (cfg *ClientConfig) setDefaults() {
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if cfg.Grace == 0 {
		cfg.Grace = DefaultGrace
	}
	if cfg.Backoff == nil {
		cfg.Backoff = func(n int) time.Duration {
			if n == 0 {
				return 0
			}
			return min(time.Second<<min(n-1, 4), 10*time.Second)
		}
	}
	if cfg.NetworkEvery == 0 {
		cfg.NetworkEvery = 2 * time.Second
	}
	if cfg.QuietAfter == 0 {
		cfg.QuietAfter = DefaultQuietAfter
	}
}

// size is this terminal's size, or a plain one.
func (cfg *ClientConfig) size() Size {
	if cfg.Terminal != nil {
		if s, ok := cfg.Terminal.Size(); ok {
			return s
		}
	}
	return Size{Rows: 24, Cols: 80}
}

// Run runs the session until Claude Code exits and returns its exit code.
func Run(cfg ClientConfig) (int, error) {
	cfg.setDefaults()
	tr, err := cfg.Connect(true)
	if err != nil {
		return 1, err
	}
	link := resume.New(resume.Options{AnswerWait: answerWait})
	defer link.Close()
	done, err := attachHello(link, tr, cfg.Token)
	if err != nil {
		return 1, &StartError{err}
	}
	// A new network (Wi-Fi switch, VPN) probably took the connection
	// with it: check it now rather than after the silence timeout.
	netChanged := make(chan struct{}, 1)
	ended := make(chan struct{})
	defer close(ended)
	go watchNetwork(ended, cfg.NetworkEvery, func() {
		cfg.Logf("network changed")
		link.Probe()
		select {
		case netChanged <- struct{}{}:
		default:
		}
	})
	status := &statusLine{out: cfg.Stderr, plain: cfg.Pipe, width: func() int {
		if cfg.Terminal != nil {
			if s, ok := cfg.Terminal.Size(); ok {
				return int(s.Cols)
			}
		}
		return 0
	}}
	stdout := status.writer(cfg.Stdout)
	mux, err := yamux.Client(&wholeFrames{ReadWriteCloser: link}, muxConfig())
	if err != nil {
		return 1, err
	}
	defer mux.Close()

	ts, err := openStreams(mux, cfg)
	if err != nil {
		return 1, err
	}
	pc := proto.NewConn(ts)
	// Not waited for here: files take a while on a slow link, and if it goes
	// down meanwhile, only the loop below brings it back.
	opened := make(chan struct{})
	go func() {
		defer close(opened)
		openTerminal(pc, cfg)
	}()
	out := newOutbox(pc, opened, ended)
	go cfg.Commands(daemonStreams(mux, cfg.Ports, cfg.Logf))

	if cfg.Terminal != nil && !cfg.Pipe {
		if restore, err := cfg.Terminal.MakeRaw(); err == nil {
			defer restore()
		}
		go cfg.Terminal.WatchSize(ended, func(s Size) { out.sendJSON(tResize, s) })
	}

	gate := newCtrlC()
	switch {
	case !cfg.Pipe:
		go forwardKeys(cfg.Stdin, out, gate)
	case !cfg.NoStdin:
		go func() {
			<-opened
			forwardStdin(cfg.Stdin, pc)
		}()
	}
	results := make(chan result, 1)
	go func() { results <- readTerminal(pc, stdout, cfg.Stderr, cfg.Pipe) }()

	// redrawAfterStatus ends the status line. If it was shown, it took a
	// line of the screen: Claude Code draws its interface again.
	redrawAfterStatus := func() {
		if status.end() {
			out.send(tRedraw, nil)
		}
	}
	// A new connection tried alongside a quiet one (see QuietAfter).
	var (
		early     chan attachResult
		nextEarly time.Time
		quietC    <-chan time.Time
		quiet     bool // the status line is on for it
	)
	// quietOver ends the status of a quiet connection that is through
	// again, or replaced.
	quietOver := func() {
		if quiet {
			quiet = false
			redrawAfterStatus()
		}
	}
	if cfg.QuietAfter > 0 {
		t := time.NewTicker(min(cfg.QuietAfter/4, time.Second))
		defer t.Stop()
		quietC = t.C
	}
	hangup := cfg.Hangup
	for {
		select {
		case <-quietC:
			q := link.Silence()
			if q < cfg.QuietAfter {
				quietOver()
			}
			if early != nil || time.Now().Before(nextEarly) {
				break
			}
			if q >= cfg.QuietAfter {
				if !quiet {
					quiet = true
					status.begin(quietShowAfter)
					status.set("nothing heard from the server for a while; trying a new connection … (typing is kept)")
				}
				cfg.Logf("nothing heard for %v; trying a new connection alongside", q.Round(100*time.Millisecond))
				if cfg.Reconnecting != nil {
					cfg.Reconnecting(ErrQuiet)
				}
				early = make(chan attachResult, 1)
				go func(ch chan<- attachResult) { ch <- dialAttach(cfg, link, true) }(early)
			}
		case r := <-early:
			early = nil
			if r.err != nil {
				cfg.Logf("new connection alongside: %v", r.err)
				nextEarly = time.Now().Add(5 * time.Second)
				break
			}
			cfg.Logf("switched to the new connection")
			done = r.done
			quietOver()
		case r := <-results:
			// Tell the daemon (it waits for this), and let it arrive.
			ts.Close()
			if r.err != nil || r.code > 128 { // killed by a signal
				status.leave()
			}
			waitFlushed(link, done, 3*time.Second)
			return r.code, r.err
		case <-hangup:
			hangup = nil
			out.send(tHangup, nil)
		case name := <-cfg.Signals:
			cfg.Logf("signal %s for Claude Code", name)
			out.sendJSON(tSignal, proto.Signal{Name: name})
		case <-done:
			gate.lost()
			cfg.Logf("connection lost: %v", link.LastError())
			next, err := reconnect(cfg, link, status, gate.abort, hangup, netChanged, early)
			early, quiet = nil, false
			if err != nil {
				status.leave()
				return 1, err
			}
			done = next
			redrawAfterStatus()
			gate.reconnected()
		}
	}
}

// ctrlC is the Ctrl-C gate: Ctrl-C while disconnected asks reconnect to
// give up (on abort); otherwise it reaches Claude Code. The check and the
// request happen under mu, and the main loop clears both under mu once
// reconnected: a Ctrl-C racing the reconnect can neither end the next
// disconnect at once nor stop the keyboard from reaching Claude Code.
type ctrlC struct {
	mu           sync.Mutex
	disconnected bool
	abort        chan struct{}
}

func newCtrlC() *ctrlC { return &ctrlC{abort: make(chan struct{}, 1)} }

// swallow reports whether keyboard input p is a request to give up (a
// Ctrl-C while disconnected), and passes the request on; such input does
// not go to Claude Code.
func (g *ctrlC) swallow(p []byte) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	giveUp := g.disconnected && isCtrlC(p)
	if giveUp {
		select {
		case g.abort <- struct{}{}:
		default:
		}
	}
	return giveUp
}

// extCtrlC is Ctrl-C as a terminal sends it once Claude Code has turned on
// extended keys: CSI 99;5u (kitty's protocol) or CSI 27;5;99~ (xterm's
// modifyOtherKeys). In the first, the key's code may be followed by others: a
// layout without a c has that of the c key of a US keyboard as the third. 5 is
// Ctrl alone, the rest with Caps Lock and Num Lock. :3 would be the release.
var extCtrlC = regexp.MustCompile(`\x1b\[(?:(?:99(?::\d*)*|(?:[2-9]\d\d|\d{4,}):\d*:99);(?:5|69|133|197)(?::[12])?(?:;[\d:]*)?u|27;(?:5|69|133|197);99~)`)

func isCtrlC(p []byte) bool { return bytes.IndexByte(p, 3) >= 0 || extCtrlC.Match(p) }

// lost: the connection is down, before reconnecting.
func (g *ctrlC) lost() {
	g.mu.Lock()
	g.disconnected = true
	g.mu.Unlock()
}

// reconnected: the connection is back. A Ctrl-C that lost the race to the
// reconnect is dropped.
func (g *ctrlC) reconnected() {
	g.mu.Lock()
	g.disconnected = false
	select {
	case <-g.abort:
	default:
	}
	g.mu.Unlock()
}

// forwardKeys sends the keyboard to Claude Code, but for a Ctrl-C during an
// outage (see ctrlC).
func forwardKeys(stdin io.Reader, out *outbox, g *ctrlC) {
	buf := make([]byte, 32<<10)
	for {
		n, err := stdin.Read(buf)
		if n > 0 && !g.swallow(buf[:n]) && !out.send(tData, buf[:n]) {
			return
		}
		if err != nil {
			return
		}
	}
}

type result struct {
	code int
	err  error
}

// openStreams opens the session's streams: the files of the project directory
// and of each of Extra, served from here on, and the terminal, returned.
func openStreams(mux *yamux.Session, cfg ClientConfig) (terminal *yamux.Stream, err error) {
	open := func(start string) (*yamux.Stream, error) {
		st, err := mux.OpenStream()
		if err == nil {
			_, err = io.WriteString(st, start)
		}
		return st, err
	}
	files, err := open(string(kindFiles))
	if err != nil {
		return nil, err
	}
	go cfg.Files(files)
	for _, dir := range cfg.Extra {
		st, err := open(string(kindExtra) + dir + "\n")
		if err != nil {
			return nil, err
		}
		go cfg.ExtraFiles(dir, st)
	}
	return open(string(kindTerminal))
}

// openTerminal sends what the daemon needs to start Claude Code. A failure
// also ends the reading of pc, which tells of it.
func openTerminal(pc *proto.Conn, cfg ClientConfig) {
	for name, b := range cfg.RunFiles {
		pc.Write(tFile, []byte(name))
		proto.ChunkWriter{C: pc, T: tData}.Write(b)
	}
	pc.WriteJSON(tOpen, Open{Size: cfg.size(), Env: cfg.Env, Pipe: cfg.Pipe, NoStdin: cfg.NoStdin,
		Ports: cfg.Ports, IDE: cfg.IDE})
}

// daemonStreams sorts the streams the daemon opens: connections to a
// forwarded port go to that port here (only one of ports); the rest, the
// commands, are what the returned listener accepts.
func daemonStreams(mux *yamux.Session, ports []int, logf func(string, ...any)) net.Listener {
	l := &streamListener{mux: mux, conns: make(chan net.Conn)}
	go func() {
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
				if k[0] != kindForward {
					select {
					case l.conns <- &peeked{Stream: st, first: k[0]}:
					case <-mux.CloseChan():
						st.Close()
					}
					return
				}
				forwardHere(st, ports, logf)
			}()
		}
	}()
	return l
}

// forwardHere connects a kindForward stream to its port on this computer.
func forwardHere(st *yamux.Stream, ports []int, logf func(string, ...any)) {
	line, err := readLine(st, 16)
	port, perr := strconv.Atoi(line)
	if err != nil || perr != nil || !slices.Contains(ports, port) {
		st.Close()
		return
	}
	c, err := DialLoopback(port, 10*time.Second)
	if err != nil {
		logf("forward to port %d here: %v", port, err)
		st.Close()
		return
	}
	splice(st, c)
}

// DialLoopback connects to port on this computer: a program that listens on
// "localhost" may have got 127.0.0.1 or ::1.
func DialLoopback(port int, timeout time.Duration) (net.Conn, error) {
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), timeout)
	if err != nil {
		if c, err6 := net.DialTimeout("tcp", net.JoinHostPort("::1", strconv.Itoa(port)), timeout); err6 == nil {
			return c, nil
		}
	}
	return c, err
}

// streamListener hands out the command streams daemonStreams sorted out.
type streamListener struct {
	mux   *yamux.Session
	conns chan net.Conn
}

func (l *streamListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.mux.CloseChan():
		return nil, net.ErrClosed
	}
}

func (l *streamListener) Close() error   { return l.mux.Close() }
func (l *streamListener) Addr() net.Addr { return l.mux.Addr() }

// peeked is a stream whose first byte was read to sort it.
type peeked struct {
	*yamux.Stream
	first byte
	done  bool
}

func (p *peeked) Read(b []byte) (int, error) {
	if !p.done && len(b) > 0 {
		p.done = true
		b[0] = p.first
		return 1, nil
	}
	return p.Stream.Read(b)
}

// forwardStdin (pipe mode) sends stdin to Claude Code as it is, and its
// end.
func forwardStdin(stdin io.Reader, pc *proto.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := stdin.Read(buf)
		if n > 0 && pc.Write(tData, buf[:n]) != nil {
			return
		}
		if err != nil {
			pc.Write(tStdinEOF, nil)
			return
		}
	}
}

// readTerminal copies Claude Code's terminal (or, with pipes, its stdout)
// to out and its stderr to errOut until the session ends, and tells how it
// ended. With pipes, a stdout that can no longer be written is closed for
// Claude Code too (tStdoutGone).
func readTerminal(pc *proto.Conn, out, errOut io.Writer, pipe bool) result {
	gone := false
	for {
		f, err := pc.Read()
		if err != nil {
			return result{1, fmt.Errorf("the session ended unexpectedly: %w", err)}
		}
		switch f.Type {
		case tData:
			if gone {
				break
			}
			if _, err := out.Write(f.Payload); err != nil && pipe {
				gone = true
				pc.Write(tStdoutGone, nil)
			}
		case tStderr:
			errOut.Write(f.Payload)
		case tExit:
			var e Exit
			json.Unmarshal(f.Payload, &e)
			return result{e.Code, nil}
		case tError:
			return result{1, errors.New(string(f.Payload))}
		}
	}
}

type attachResult struct {
	done <-chan struct{}
	err  error
}

// dialAttach connects anew and resumes link on the new connection. With
// confirmed, the current connection is kept until the daemon has answered
// the hello on the new one (it may yet carry on); otherwise the resume
// handshake follows the hello at once, a round trip sooner.
func dialAttach(cfg ClientConfig, link *resume.Conn, confirmed bool) attachResult {
	tr, err := cfg.Connect(false)
	if err != nil {
		return attachResult{err: err}
	}
	if confirmed {
		h, err := sayHello(tr, cfg.Token, answerWait)
		if err != nil {
			return attachResult{err: err}
		}
		done, err := link.Attach(h)
		return attachResult{done, err}
	}
	done, err := attachHello(link, tr, cfg.Token)
	return attachResult{done, err}
}

// reconnect attaches new connections until one resumes the stream. The
// first attempt goes at once (or is the one already under way, pending),
// and a network change skips the wait before the next. The status line
// tells how it goes once the outage lasts.
func reconnect(cfg ClientConfig, link *resume.Conn, status *statusLine, abort, hangup, netChanged <-chan struct{}, pending <-chan attachResult) (<-chan struct{}, error) {
	start := time.Now()
	giveUp := start.Add(cfg.Grace + time.Minute)
	const hint = " … (typing is kept; Ctrl-C ends the session)"
	status.begin(statusShowAfter)
	if pending == nil {
		status.set("connection lost; reconnecting" + hint)
	} // else the status (if shown) still tells of the attempt under way
	gaveUp := func() (<-chan struct{}, error) {
		status.final("gave up reconnecting")
		return nil, fmt.Errorf("gave up reconnecting; the session on the server ends by itself within %v", cfg.Grace)
	}
	signalled := func(name string) (<-chan struct{}, error) {
		status.final("SIG" + name + " while reconnecting; giving up")
		return nil, fmt.Errorf("SIG%s while reconnecting; the session on the server ends by itself within %v", name, cfg.Grace)
	}
	if cfg.Reconnecting != nil && pending == nil {
		cfg.Reconnecting(link.LastError())
	}
	for attempt := 0; ; attempt++ {
		if wait := cfg.Backoff(attempt); wait > 0 && pending == nil {
			select {
			case <-abort:
				return gaveUp()
			case <-hangup:
				return nil, errLostWhileEnding
			case name := <-cfg.Signals:
				return signalled(name)
			case <-netChanged:
			case <-time.After(wait):
			}
		}
		if attempt > 0 {
			status.set(fmt.Sprintf("connection lost %v ago; reconnecting (attempt %d)%s",
				time.Since(start).Round(time.Second), attempt+1, hint))
		}
		res := pending
		pending = nil
		if res == nil {
			ch := make(chan attachResult, 1)
			go func() { ch <- dialAttach(cfg, link, false) }()
			res = ch
		}
		var r attachResult
		select {
		case r = <-res:
		case <-abort: // the attempt goes on; Run's end closes link
			return gaveUp()
		case <-hangup:
			return nil, errLostWhileEnding
		case name := <-cfg.Signals:
			return signalled(name)
		}
		if r.err == nil {
			cfg.Logf("reconnected after %d attempt(s), %v", attempt+1, time.Since(start).Round(time.Millisecond))
			return r.done, nil
		}
		cfg.Logf("reconnect attempt %d: %v", attempt+1, r.err)
		if errors.Is(r.err, errEnded) {
			status.final(endedMessage)
			return nil, r.err
		}
		if cfg.Reconnecting != nil && errors.Is(r.err, resume.ErrSilent) {
			cfg.Reconnecting(ErrQuiet)
		}
		if time.Now().After(giveUp) {
			status.final("could not reconnect")
			return nil, fmt.Errorf("could not reconnect: %w", r.err)
		}
	}
}

// waitFlushed waits until the daemon has everything written so far, or has
// closed the connection (it ends the session once it has the close).
func waitFlushed(link *resume.Conn, done <-chan struct{}, limit time.Duration) {
	deadline := time.After(limit)
	for !link.Flushed() {
		link.RequestAck() // the daemon would otherwise ack only after its ack delay
		select {
		case <-done:
			return
		case <-deadline:
			return
		case <-time.After(25 * time.Millisecond):
		}
	}
}
