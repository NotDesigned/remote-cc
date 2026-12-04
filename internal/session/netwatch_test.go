package session

import (
	"sync"
	"testing"
	"time"
)

// A change of the addresses is reported once. A failed listing is not a
// change; the next one is compared with the last good listing. When the
// very first listing fails, the next good one only starts the comparison.
func TestWatchAddrs(t *testing.T) {
	type listing struct {
		s  string
		ok bool
	}
	fail := listing{"", false}
	for _, c := range []struct {
		seq     []listing
		changes int
	}{
		{[]listing{{"a", true}, {"a", true}, fail, {"a", true}, {"b", true}, {"b", true}}, 1},
		{[]listing{{"a", true}, fail, {"b", true}, {"b", true}}, 1},
		{[]listing{fail, {"a", true}, {"a", true}}, 0},
		{[]listing{fail, {"a", true}, {"b", true}}, 1},
	} {
		var mu sync.Mutex
		i := 0
		addrs := func() (string, bool) {
			mu.Lock()
			defer mu.Unlock()
			r := c.seq[min(i, len(c.seq)-1)] // the last one repeats
			i++
			return r.s, r.ok
		}
		changes := make(chan struct{}, 10)
		stop := make(chan struct{})
		go watchAddrs(stop, time.Millisecond, addrs, func() { changes <- struct{}{} })
		// changed runs before the next listing: once that one is taken,
		// every change in seq has been reported.
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			mu.Lock()
			n := i
			mu.Unlock()
			if n > len(c.seq) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("watchAddrs stopped listing")
			}
		}
		close(stop)
		if n := len(changes); n != c.changes {
			t.Errorf("%v: %d changes, want %d", c.seq, n, c.changes)
		}
	}
	if s, ok := networkAddrs(); !ok || s == "x" {
		t.Fatalf("networkAddrs: %q %v", s, ok)
	}
}
