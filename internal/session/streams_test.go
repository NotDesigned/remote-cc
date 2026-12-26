package session

import (
	"bufio"
	"fmt"
	"io"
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

// A server here that listens on ::1 only, as Node's does for "localhost" on
// many a Mac, is reached too.
func TestForwardToIPv6Loopback(t *testing.T) {
	l, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 here: %v", err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }() // echo
		}
	}()
	port := l.Addr().(*net.TCPAddr).Port
	a, b := net.Pipe()
	here, _ := yamux.Client(a, muxConfig())
	daemon, _ := yamux.Server(b, muxConfig())
	defer here.Close()
	defer daemon.Close()
	daemonStreams(here, []int{port}, t.Logf)
	st, err := daemon.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(st, "%c%d\nping\n", kindForward, port)
	if line, err := bufio.NewReader(st).ReadString('\n'); line != "ping\n" {
		t.Errorf("%q, %v", line, err)
	}
}
