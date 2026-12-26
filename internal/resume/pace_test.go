package resume

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"
)

// slowLink is a connection that takes 2 MiB at once, as ssh does, carries
// perSec bytes a second and delivers them after delay.
type slowLink struct {
	net.Conn
	perSec int
	delay  time.Duration
	taken  chan []byte // 32 KiB each at most
}

func newSlowLink(c net.Conn, perSec int, delay time.Duration) *slowLink {
	l := &slowLink{Conn: c, perSec: perSec, delay: delay, taken: make(chan []byte, 64)}
	type sent struct {
		p  []byte
		at time.Time
	}
	under := make(chan sent, 1<<16)
	go func() {
		free := time.Now()
		for p := range l.taken {
			if now := time.Now(); free.Before(now) {
				free = now
			}
			free = free.Add(time.Duration(len(p)) * time.Second / time.Duration(perSec))
			time.Sleep(time.Until(free))
			under <- sent{p, free.Add(delay)}
		}
	}()
	go func() {
		for s := range under {
			time.Sleep(time.Until(s.at))
			if _, err := c.Write(s.p); err != nil {
				return
			}
		}
	}()
	return l
}

func (l *slowLink) Write(p []byte) (int, error) {
	for off := 0; off < len(p); off += 32 << 10 {
		l.taken <- bytes.Clone(p[off:min(off+32<<10, len(p))])
	}
	return len(p), nil
}

// overSlowLink connects two Conns by it.
func overSlowLink(t *testing.T, perSec int, delay time.Duration) (a, b *Conn) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	x, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	y, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	a, b = New(Options{}), New(Options{})
	t.Cleanup(func() { a.Close(); b.Close() })
	errs := make(chan error, 2)
	go func() { _, err := a.Attach(newSlowLink(x, perSec, delay)); errs <- err }()
	go func() { _, err := b.Attach(newSlowLink(y, perSec, delay)); errs <- err }()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	return a, b
}

// A key typed while a command prints more than the link carries does not wait
// behind all that is buffered.
func TestKeyBehindOutput(t *testing.T) {
	a, b := overSlowLink(t, 2<<20, 10*time.Millisecond)
	go func() {
		for out := make([]byte, 64<<10); ; {
			if _, err := a.Write(out); err != nil {
				return
			}
		}
	}()
	arrived := make(chan time.Time, 10)
	go func() {
		for buf := make([]byte, 64<<10); ; {
			n, err := b.Read(buf)
			if err != nil {
				return
			}
			if bytes.IndexByte(buf[:n], 'k') >= 0 {
				arrived <- time.Now()
			}
		}
	}()
	time.Sleep(3 * time.Second)
	for range 5 {
		start := time.Now()
		a.Write([]byte("k"))
		if d := (<-arrived).Sub(start); d > time.Second {
			t.Errorf("the key took %v", d.Round(time.Millisecond))
		}
	}
}

// A long round trip is no queue: the link is still used.
func TestLongLinkIsUsed(t *testing.T) {
	a, b := overSlowLink(t, 8<<20, 150*time.Millisecond)
	const size = 16 << 20
	start := time.Now()
	go a.Write(make([]byte, size))
	if _, err := io.CopyN(io.Discard, b, size); err != nil {
		t.Fatal(err)
	}
	d := time.Since(start)
	t.Logf("%.1f MiB/s of 8", size/float64(1<<20)/d.Seconds())
	if d > 8*time.Second {
		t.Errorf("%v for what the link carries in 2s", d)
	}
}
