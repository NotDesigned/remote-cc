package session

import (
	"net"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

// A command that arrives as the session ends is dropped, whether or not the
// agent was about to take it.
func TestDaemonStreamsEndWithCommandWaiting(t *testing.T) {
	a, b := net.Pipe()
	here, err := yamux.Client(a, muxConfig())
	if err != nil {
		t.Fatal(err)
	}
	daemon, err := yamux.Server(b, muxConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer daemon.Close()
	l := daemonStreams(here, nil, t.Logf)
	st, err := daemon.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	st.Write([]byte{1})
	time.Sleep(100 * time.Millisecond) // it waits for Accept
	here.Close()
	time.Sleep(100 * time.Millisecond)
	if c, err := l.Accept(); err == nil {
		c.Close()
		if _, err := l.Accept(); err == nil {
			t.Error("Accept went on after the end")
		}
	}
}
