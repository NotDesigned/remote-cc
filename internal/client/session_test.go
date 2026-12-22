//go:build !windows

package client

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"remote-cc/internal/netexec"
	"remote-cc/internal/rcb"
	"remote-cc/internal/remote"
)

// fakeSSH is an ssh stand-in: script sees the arguments, and $last is the
// remote command.
func fakeSSH(t *testing.T, script string) remote.Target {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	p := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nfor last; do :; done\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return remote.Target{SSH: p, Dest: "test"}
}

// within fails the test unless f returns within d.
func returnsWithin(t *testing.T, d time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("still running after %v", d)
	}
}

// A copy that cannot be written here ends with an error, although the
// server still has more to send.
func TestMirrorHistoryLocalFailure(t *testing.T) {
	conn, err := remote.Open(fakeSSH(t, `exec sh -c "$last"`))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	server, here := t.TempDir(), t.TempDir()
	src := filepath.Join(server, "projects", projectSlug("/p"))
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "a.jsonl"), make([]byte, 4<<20), 0o644)
	os.WriteFile(filepath.Join(here, "projects"), nil, 0o644) // not a directory
	t.Setenv("CLAUDE_CONFIG_DIR", here)
	s := &session{conn: conn, ccfg: server, cwd: "/p", localCwd: "/p"}
	returnsWithin(t, 10*time.Second, func() {
		if err := s.mirrorHistory(); err == nil {
			t.Error("no error")
		}
	})
}

// Waiting for a container that a server update replaces ends when rcc is
// asked to end.
func TestReprobeEndsOnHangup(t *testing.T) {
	tg := fakeSSH(t, `exit 255`)
	conn, err := remote.Open(tg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s := &session{cfg: Config{Target: tg}, conn: conn, hangup: make(chan struct{})}
	close(s.hangup)
	returnsWithin(t, 10*time.Second, func() {
		if err := s.reprobe(time.Now().Add(time.Minute)); err == nil {
			t.Error("no error")
		}
	})
}

// A run started again on the profile's new exit gets all of stdin, also what
// the first attempt had read, and loses nothing to that attempt's reader.
func TestRCBRunAgainKeepsStdin(t *testing.T) {
	l, _ := fakeRCB(t, "198.51.100.1")
	p := &rcb.Profile{ID: "p-1", Name: "Work", Node: &rcb.Node{ID: "n", Name: "LA"},
		Exit: &rcb.Exit{IP: "203.0.113.7", TimeZone: "UTC"}}
	r, w := io.Pipe()
	s := &session{cfg: Config{RCB: p, RCBLink: l}, stdin: r}
	var got []byte
	attempt := 0
	returnsWithin(t, 10*time.Second, func() {
		_, err := s.rcbRun(func(string) (int, error) {
			attempt++
			in := s.input()
			if attempt == 1 {
				read := make(chan struct{})
				go func() { // like the session's: still reading when the attempt is over
					buf := make([]byte, 64)
					in.Read(buf)
					close(read)
					in.Read(buf)
				}()
				io.WriteString(w, "first ")
				<-read
				return netexec.ExitMismatch, nil
			}
			go func() {
				io.WriteString(w, "second ")
				io.WriteString(w, "third")
				w.Close()
			}()
			var err error
			got, err = io.ReadAll(in)
			return 0, err
		})
		if err != nil {
			t.Error(err)
		}
	})
	if string(got) != "first second third" {
		t.Errorf("the second attempt read %q", got)
	}
}

// Too much input was read to keep: the run is not started again without it.
func TestRCBRunAgainTooMuchStdin(t *testing.T) {
	l, _ := fakeRCB(t, "198.51.100.1")
	p := &rcb.Profile{ID: "p-1", Name: "Work", Node: &rcb.Node{ID: "n", Name: "LA"},
		Exit: &rcb.Exit{IP: "203.0.113.7", TimeZone: "UTC"}}
	s := &session{cfg: Config{RCB: p, RCBLink: l}, stdin: strings.NewReader(strings.Repeat("x", rerunKeep+1))}
	attempts := 0
	code, err := s.rcbRun(func(string) (int, error) {
		attempts++
		n, _ := io.Copy(io.Discard, s.input())
		if n != rerunKeep+1 {
			t.Errorf("read %d bytes", n)
		}
		return netexec.ExitMismatch, nil
	})
	if attempts != 1 || code != netexec.ExitMismatch || !errors.Is(err, errInputGone) {
		t.Errorf("%d attempts, code %d, err %v", attempts, code, err)
	}
}

// A session starts over ssh's stdin: its script carries the profile's grant,
// which must not show in this computer's process list, also on a new ssh
// connection (the probe's was used). What the script says as it fails is
// read whole, although it may come after the end of its stdout.
func TestStartPipe(t *testing.T) {
	args := filepath.Join(t.TempDir(), "args")
	conn, err := remote.Open(fakeSSH(t, `printf '%s\n' "$*" >> "`+args+`"; exec sh -c "$last"`))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	logFile, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	s := &session{conn: conn, logFile: logFile}
	script := "RCB_GRANT=g1\nexec >&-; sleep 0.3; echo " + updatingMark + " >&2; exit 75"
	var p startPipe
	rw, err := p.open(s, script)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(rw); len(b) != 0 {
		t.Errorf("stdout %q", b)
	}
	rw.Close()
	if msg := p.message(); !updating(msg) {
		t.Errorf("message %q", msg)
	}
	b, _ := os.ReadFile(args)
	if len(b) == 0 || strings.Contains(string(b), "g1") || strings.Contains(string(b), remote.Base64(script)[:20]) {
		t.Errorf("ssh arguments: %s", b)
	}
}
