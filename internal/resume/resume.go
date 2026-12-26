// Package resume is a reliable byte stream between two endpoints that
// survives the loss and replacement of its transport.
//
// Each side keeps the bytes it wrote until the other side acknowledges them.
// When a new transport is attached, both sides first say how many bytes they
// have received; each then drops what the other already has and resends the
// rest. Every byte is delivered exactly once and in order, whatever happens to
// the transports in between: a command's output or a file write that was in
// flight when the network dropped arrives after the reconnect.
//
// On a transport, frames are: type (1 byte) | length (4 bytes, big endian) |
// payload. Both sides send a ping every PingEvery; a transport that has been
// silent for DeadAfter is closed, so a half-open connection is noticed even
// when the operating system does not report it. DeadAfter is long, because a
// lossy link can stall TCP for many seconds and then carry on: Silence lets
// the client try a new transport alongside a quiet one long before that.
package resume

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"
)

const (
	fResume byte = 1 // 8 bytes: total bytes received
	fData   byte = 2 // stream bytes
	fAck    byte = 3 // 8 bytes: total bytes received
	fPing   byte = 4 // empty, or 1 byte: please ack at once (a probe)
)

const (
	maxChunk = 32 << 10
	maxFrame = 1 << 20
	// ackDelay: data received is acknowledged with the next data going the
	// other way, or on its own this long after it arrived. A lone ack is a
	// small packet, and on links that hold small packets back (Nagle; ssh
	// does not disable it for non-terminal sessions, nor does a ProxyJump
	// gateway) the reply that follows it waits a round trip: an ack sent
	// right away made every keystroke's echo take two round trips.
	ackDelay = 200 * time.Millisecond
	ackBytes = 256 << 10
	tick     = 50 * time.Millisecond
)

// DefaultDeadAfter is Options.DeadAfter's default.
const DefaultDeadAfter = 45 * time.Second

// ErrClosed is returned by Read, Write and Attach after Close.
var ErrClosed = errors.New("resume: connection closed")

// ErrSilent ends a transport on which nothing was heard for too long (see
// LastError), also a new one (Attach): the network, or the ssh connection
// carrying it, is gone.
var ErrSilent = errors.New("resume: nothing heard from the other side")

// Options tune a Conn. Zero values mean the defaults.
type Options struct {
	PingEvery time.Duration // default 5s
	// DeadAfter: a transport on which nothing was heard this long is
	// closed (ErrSilent). Default 45s: a lossy link (5% loss, round trips
	// up to a second) stalls TCP for 15 s and more while it retransmits
	// with growing waits, and then carries on; the ssh connection carrying
	// it must not give up sooner (see remote.Conn).
	DeadAfter time.Duration
	// ProbeWait: after Probe, a sleep of this computer (noticed as the wall
	// clock running ahead of the monotonic one) or a stall of this process
	// (an overloaded computer), the transport is given this long to answer
	// a probe before it is closed (ErrSilent). Default 5s.
	ProbeWait time.Duration
	// AnswerWait is how long Attach waits for the other side (ErrSilent).
	// Default 20s.
	AnswerWait time.Duration
	// MaxUnacked is how many written bytes may wait for an acknowledgement
	// before Write blocks (also the receive buffer limit), and the most that
	// is under way on a fast link (see pace). Default 8 MiB.
	MaxUnacked int
}

// Conn is one end of a resumable stream. Read and Write may be used while no
// transport is attached: Write buffers (up to MaxUnacked), Read waits.
type Conn struct {
	opt  Options
	mu   sync.Mutex
	cond *sync.Cond

	buf     fifo // written bytes [acked, written)
	acked   uint64
	written uint64

	rbuf  fifo   // received, not yet read
	recvd uint64 // total received

	cur     *attachment
	closed  bool
	lastErr error // why the last transport ended

	clock func() time.Time // tests: a clock that jumps
}

func (c *Conn) now() time.Time {
	if c.clock != nil {
		return c.clock()
	}
	return time.Now()
}

// New returns a Conn with no transport attached.
func New(opt Options) *Conn {
	if opt.PingEvery == 0 {
		opt.PingEvery = 5 * time.Second
	}
	if opt.DeadAfter == 0 {
		opt.DeadAfter = DefaultDeadAfter
	}
	if opt.AnswerWait == 0 {
		opt.AnswerWait = 20 * time.Second
	}
	if opt.MaxUnacked == 0 {
		opt.MaxUnacked = 8 << 20
	}
	if opt.ProbeWait == 0 {
		opt.ProbeWait = 5 * time.Second
	}
	c := &Conn{opt: opt}
	c.cond = sync.NewCond(&c.mu)
	return c
}

type attachment struct {
	tr       io.ReadWriteCloser
	sentTo   uint64 // stream offset written on this transport so far
	pace     pace
	ackSent  uint64
	ackDue   time.Time // when a lone ack is due, if recvd > ackSent
	pingNow  bool      // send a probe ping at once
	ackNow   bool      // the other side asked for an ack
	probeAt  time.Time // a probe ping went out; nothing heard since
	holding  bool      // the reader holds a frame back (this side reads slowly)
	lastSend time.Time
	lastRecv time.Time
	stopped  bool
	done     chan struct{}
	wg       sync.WaitGroup
}

// stop ends the attachment (once); c.mu must be held.
func (c *Conn) stop(a *attachment, err error) {
	if a.stopped {
		return
	}
	a.stopped = true
	c.lastErr = err
	a.tr.Close()
	close(a.done)
	if c.cur == a {
		c.cur = nil
	}
	c.cond.Broadcast()
}

// Attach makes tr the transport, replacing (and closing) the current one.
// It returns once both sides have resumed, with a channel that is closed when
// this transport fails or is replaced. LastError tells why.
func (c *Conn) Attach(tr io.ReadWriteCloser) (done <-chan struct{}, err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		tr.Close()
		return nil, ErrClosed
	}
	old := c.cur
	if old != nil {
		c.stop(old, errors.New("resume: transport replaced"))
	}
	c.mu.Unlock()
	if old != nil {
		old.wg.Wait() // its reader no longer changes recvd
	}

	c.mu.Lock()
	recvd := c.recvd
	c.mu.Unlock()
	br := bufio.NewReaderSize(tr, 64<<10)
	peer, err := handshake(tr, br, recvd, c.opt.AnswerWait)
	if err != nil {
		tr.Close()
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		tr.Close()
		return nil, ErrClosed
	}
	if c.cur != nil || c.recvd != recvd { // a concurrent Attach won (and may be over)
		tr.Close()
		return nil, errors.New("resume: transport replaced")
	}
	if peer < c.acked || peer > c.written {
		tr.Close()
		return nil, fmt.Errorf("resume: peer has %d bytes, this side keeps [%d, %d]: not the same stream", peer, c.acked, c.written)
	}
	c.buf.drop(int(peer - c.acked))
	c.acked = peer
	now := c.now()
	// The ping it starts with measures the round trip (pace).
	a := &attachment{tr: tr, sentTo: peer, pace: pace{window: newWindow}, pingNow: true,
		ackSent: recvd, lastSend: now, lastRecv: now, done: make(chan struct{})}
	c.cur = a
	c.cond.Broadcast()
	a.wg.Add(3)
	go c.reader(a, br)
	go c.writer(a)
	go c.ticker(a)
	return a.done, nil
}

func handshake(tr io.ReadWriteCloser, br *bufio.Reader, recvd uint64, wait time.Duration) (uint64, error) {
	werr := make(chan error, 1)
	go func() { werr <- writeFrame(tr, fResume, u64(recvd)) }()
	type res struct {
		n   uint64
		err error
	}
	rres := make(chan res, 1)
	go func() {
		typ, p, err := readFrame(br, nil)
		if err == nil && (typ != fResume || len(p) != 8) {
			err = fmt.Errorf("resume: expected a resume frame, got type %d", typ)
		}
		if err != nil {
			rres <- res{err: err}
			return
		}
		rres <- res{n: binary.BigEndian.Uint64(p)}
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var r res
	select {
	case r = <-rres:
	case <-timer.C:
		tr.Close()
		return 0, fmt.Errorf("%w for %v after connecting", ErrSilent, wait)
	}
	if r.err != nil {
		return 0, r.err
	}
	select {
	case err := <-werr:
		if err != nil {
			return 0, err
		}
	case <-timer.C:
		tr.Close()
		return 0, fmt.Errorf("%w for %v after connecting", ErrSilent, wait)
	}
	return r.n, nil
}

func (c *Conn) reader(a *attachment, br *bufio.Reader) {
	defer a.wg.Done()
	// Each frame is read into the last one's array: a frame is copied to
	// rbuf or parsed before the next is read.
	var frame []byte
	for {
		typ, p, err := readFrame(br, frame)
		frame = p
		c.mu.Lock()
		if err != nil {
			c.stop(a, err)
			c.mu.Unlock()
			return
		}
		if a.stopped {
			c.mu.Unlock()
			return
		}
		a.lastRecv = c.now()
		switch typ {
		case fData:
			// Hold back while the reader of this Conn is far behind. The
			// other side's pings then wait unread behind this frame:
			// that is no silence (see ticker).
			a.holding = true
			for c.rbuf.len() >= c.opt.MaxUnacked && !a.stopped && !c.closed {
				c.cond.Wait()
			}
			a.holding = false
			a.lastRecv = c.now()
			if a.stopped || c.closed {
				c.mu.Unlock()
				return
			}
			if c.recvd == a.ackSent {
				a.ackDue = a.lastRecv.Add(ackDelay)
			}
			c.rbuf.append(p)
			c.recvd += uint64(len(p))
		case fAck:
			if len(p) == 8 {
				if n := binary.BigEndian.Uint64(p); n >= c.acked && n <= c.written {
					c.buf.drop(int(n - c.acked))
					c.acked = n
					a.pace.acked(n, a.lastRecv, c.opt.MaxUnacked)
				}
			}
		case fPing:
			if len(p) > 0 { // a probe: answer at once
				a.ackNow = true
			}
		default:
			c.stop(a, fmt.Errorf("resume: unknown frame type %d", typ))
			c.mu.Unlock()
			return
		}
		c.cond.Broadcast()
		c.mu.Unlock()
	}
}

func (c *Conn) writer(a *attachment) {
	defer a.wg.Done()
	bw := bufio.NewWriterSize(a.tr, 64<<10)
	// The data frame being sent, copied out of buf so that c.mu is not
	// held while writing; its array is reused, as bw copies or writes it
	// before writeFrame returns.
	var chunk []byte
	for {
		c.mu.Lock()
		var data []byte
		var ack bool
		var ackN uint64
		var ping, probe bool
		for {
			if a.stopped {
				c.mu.Unlock()
				return
			}
			now := c.now()
			if a.sentTo < c.written && a.sentTo-c.acked < a.pace.window {
				start := a.sentTo - c.acked
				end := min(start+maxChunk, uint64(c.buf.len()))
				chunk = append(chunk[:0], c.buf.bytes()[start:end]...)
				data = chunk
				a.sentTo += uint64(len(data))
				if a.pace.sent(a.sentTo, c.acked, now) {
					a.pingNow = true
				}
				c.cond.Broadcast() // room for Write
			}
			// Acks ride along with data, else wait (see ackDelay).
			if a.ackNow || c.recvd != a.ackSent && (data != nil || !now.Before(a.ackDue) || c.recvd-a.ackSent >= ackBytes) {
				ack, ackN = true, c.recvd
				a.ackSent, a.ackDue, a.ackNow = c.recvd, time.Time{}, false
			}
			if a.pingNow {
				ping, probe, a.pingNow = true, true, false
			} else if now.Sub(a.lastSend) >= c.opt.PingEvery {
				ping = true
			}
			if ping && a.pace.ping(a.sentTo, c.acked, now) {
				probe = true
			}
			if data != nil || ack || ping {
				a.lastSend = now
				break
			}
			c.cond.Wait()
		}
		c.mu.Unlock()

		var err error
		if data != nil {
			err = writeFrame(bw, fData, data)
		}
		if err == nil && ack {
			err = writeFrame(bw, fAck, u64(ackN))
		}
		if err == nil && ping {
			var p []byte
			if probe {
				p = []byte{1}
			}
			err = writeFrame(bw, fPing, p)
		}
		if err == nil {
			err = bw.Flush()
		}
		if err != nil {
			c.mu.Lock()
			c.stop(a, err)
			c.mu.Unlock()
			return
		}
	}
}

// ticker wakes the writer for acks and pings, and closes a silent transport.
func (c *Conn) ticker(a *attachment) {
	defer a.wg.Done()
	t := time.NewTicker(tick)
	defer t.Stop()
	last := c.now()
	for {
		select {
		case <-a.done:
			return
		case <-t.C:
		}
		now := c.now()
		gap := now.Sub(last)
		// The monotonic clock stops while the computer sleeps (Linux,
		// macOS, Windows), the wall clock does not: after a sleep, the
		// connection is probably gone, so find out now rather than after
		// DeadAfter.
		slept := now.Round(0).Sub(last.Round(0))-gap > time.Second
		// This ticker did not run for a while: the computer is overloaded
		// (or the process was stopped). What the other side sent may be
		// waiting unread, so the silence proves nothing; ask instead.
		stalled := gap > time.Second
		last = now
		c.mu.Lock()
		if slept || stalled {
			c.probe(a)
		}
		switch {
		case !a.probeAt.IsZero() && !a.lastRecv.Before(a.probeAt):
			a.probeAt = time.Time{} // answered
		case !a.probeAt.IsZero():
			// A probe is out: its answer decides.
			if now.Sub(a.probeAt) > c.opt.ProbeWait {
				c.stop(a, fmt.Errorf("%w for %v after a probe", ErrSilent, c.opt.ProbeWait))
			}
		case a.holding:
			// This side reads slowly; the other side's frames wait.
		case now.Sub(a.lastRecv) > c.opt.DeadAfter:
			c.stop(a, fmt.Errorf("%w for %v", ErrSilent, c.opt.DeadAfter))
		}
		c.cond.Broadcast()
		c.mu.Unlock()
	}
}

// probe sends a ping that the other side answers at once; c.mu is held.
func (c *Conn) probe(a *attachment) {
	a.pingNow = true
	if a.probeAt.IsZero() {
		a.probeAt = c.now()
	}
	c.cond.Broadcast()
}

// Probe checks the transport: if the other side does not answer within
// ProbeWait, the transport is closed (ErrSilent). For when the network may
// have changed.
func (c *Conn) Probe() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cur != nil {
		c.probe(c.cur)
	}
}

// Silence tells how long nothing has been heard on the current transport:
// zero when none is attached, and while this side reads slowly (the other
// side's frames wait unread).
func (c *Conn) Silence() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := c.cur
	if a == nil || a.holding {
		return 0
	}
	return max(c.now().Sub(a.lastRecv), 0)
}

// LastError tells why the last transport ended (ErrSilent: nothing heard).
func (c *Conn) LastError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}

// Read reads stream bytes, waiting (also across reconnects) until some arrive.
func (c *Conn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.rbuf.len() == 0 && !c.closed {
		c.cond.Wait()
	}
	if c.rbuf.len() == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.rbuf.bytes())
	c.rbuf.drop(n)
	c.cond.Broadcast()
	return n, nil
}

// Write queues p for the other side. It blocks while MaxUnacked bytes are
// waiting for an acknowledgement (e.g. while no transport is attached), or
// maxUnsent for their turn on the transport.
func (c *Conn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for len(p) > 0 {
		for !c.closed && (c.buf.len() >= c.opt.MaxUnacked || c.cur != nil && c.written-c.cur.sentTo >= maxUnsent) {
			c.cond.Wait()
		}
		if c.closed {
			return n, ErrClosed
		}
		k := min(c.opt.MaxUnacked-c.buf.len(), len(p))
		c.buf.append(p[:k])
		c.written += uint64(k)
		p, n = p[k:], n+k
		c.cond.Broadcast()
	}
	return n, nil
}

// Close ends the stream on this side and closes the transport.
func (c *Conn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.cur != nil {
		c.stop(c.cur, ErrClosed)
	}
	c.cond.Broadcast()
	return nil
}

// RequestAck asks the other side to acknowledge what it has received now,
// rather than after its ack delay (see Flushed).
func (c *Conn) RequestAck() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cur != nil {
		c.cur.pingNow = true
		c.cond.Broadcast()
	}
}

// Flushed reports whether everything written so far has been acknowledged.
func (c *Conn) Flushed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.acked == c.written
}

// Attached reports whether a transport is currently attached.
func (c *Conn) Attached() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cur != nil
}

func u64(n uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, n)
	return b
}

func writeFrame(w io.Writer, typ byte, p []byte) error {
	var h [5]byte
	h[0] = typ
	binary.BigEndian.PutUint32(h[1:], uint32(len(p)))
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	if len(p) > 0 {
		_, err := w.Write(p)
		return err
	}
	return nil
}

// readFrame reads a frame into buf's array if it is large enough (nil: a
// new one).
func readFrame(r io.Reader, buf []byte) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > maxFrame {
		return 0, nil, fmt.Errorf("resume: frame of %d bytes", n)
	}
	p := slices.Grow(buf[:0], int(n))[:n]
	if _, err := io.ReadFull(r, p); err != nil {
		return 0, nil, err
	}
	return h[0], p, nil
}
