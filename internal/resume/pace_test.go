package resume

import (
	"bytes"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// slowLink is a connection that takes 2 MiB at once, as ssh does, carries
// perSec bytes a second and delivers them after delay.
type slowLink struct {
	net.Conn
	perSec atomic.Int64
	delay  time.Duration
	taken  chan []byte
	room   chan struct{} // one for each KiB it still takes
}

func newSlowLink(c net.Conn, perSec int, delay time.Duration) *slowLink {
	l := &slowLink{Conn: c, delay: delay, taken: make(chan []byte, 1<<16), room: make(chan struct{}, 2<<10)}
	l.perSec.Store(int64(perSec))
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
			free = free.Add(time.Duration(len(p)) * time.Second / time.Duration(l.perSec.Load()))
			time.Sleep(time.Until(free))
			for range (len(p) + 1023) >> 10 {
				<-l.room
			}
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
		part := p[off:min(off+32<<10, len(p))]
		for range (len(part) + 1023) >> 10 {
			l.room <- struct{}{}
		}
		l.taken <- bytes.Clone(part)
	}
	return len(p), nil
}

// overSlowLink connects two Conns by it.
func overSlowLink(t *testing.T, perSec int, delay time.Duration) (a, b *Conn, setRate func(perSec int64)) {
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
	there, back := newSlowLink(x, perSec, delay), newSlowLink(y, perSec, delay)
	go func() { _, err := a.Attach(there); errs <- err }()
	go func() { _, err := b.Attach(back); errs <- err }()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	return a, b, there.perSec.Store
}

// A key typed while a command prints more than the link carries does not wait
// behind all that is buffered, also not once a fast link has become slow.
func TestKeyBehindOutput(t *testing.T) {
	t.Run("slow", func(t *testing.T) { keyBehindOutput(t, 2<<20) })
	t.Run("slow since a while", func(t *testing.T) { keyBehindOutput(t, 60<<20) })
}

func keyBehindOutput(t *testing.T, before int) {
	t.Parallel()
	a, b, setRate := overSlowLink(t, before, 10*time.Millisecond)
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
	limit := time.Second
	if before != 2<<20 {
		limit = 1500 * time.Millisecond // half as fast; 2 s if all that ssh takes were under way
		setRate(1 << 20)
		time.Sleep(4 * time.Second)
	}
	for range 5 {
		start := time.Now()
		a.Write([]byte("k"))
		if d := (<-arrived).Sub(start); d > limit {
			t.Errorf("the key took %v", d.Round(time.Millisecond))
		}
	}
}

// A long round trip is no queue: the link is still used.
func TestLongLinkIsUsed(t *testing.T) {
	a, b, _ := overSlowLink(t, 8<<20, 150*time.Millisecond)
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
