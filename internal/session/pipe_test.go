//go:build linux

package session

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"
)

// pipeRun runs launch in pipe mode with stdin and signals, and returns its
// stdout, stderr and exit code.
func pipeRun(t *testing.T, launch string, stdin io.Reader, noStdin bool, signals <-chan string, cut func(*harness)) (string, string, int) {
	t.Helper()
	h, _ := newHarness(t, launch, time.Minute)
	var stdout, stderr syncBuffer
	res := make(chan [2]any, 1)
	go func() {
		code, err := Run(ClientConfig{
			Token:    "tok",
			Connect:  h.connect,
			Files:    func(rw io.ReadWriteCloser) error { io.Copy(io.Discard, rw); return nil },
			Commands: echo,
			Stdin:    stdin,
			Stdout:   &stdout,
			Stderr:   &stderr,
			Pipe:     true,
			NoStdin:  noStdin,
			Signals:  signals,
			Backoff:  func(int) time.Duration { return 50 * time.Millisecond },
		})
		res <- [2]any{code, err}
	}()
	if cut != nil {
		cut(h)
	}
	select {
	case r := <-res:
		if r[1] != nil {
			t.Fatalf("Run: %v (stderr %q)", r[1], stderr.String())
		}
		return stdout.String(), stderr.String(), r[0].(int)
	case <-time.After(20 * time.Second):
		t.Fatalf("no exit; stdout %q stderr %q", stdout.String(), stderr.String())
	}
	return "", "", 0
}

// stdin reaches Claude Code byte for byte, and its end too; stdout and
// stderr come back apart, unchanged (no CR added); the exit code too.
func TestPipeMode(t *testing.T) {
	in := "hello\n\x03\x00binary\r\nend"
	out, errOut, code := pipeRun(t, `cat; [ -t 0 ] || echo not-a-tty >&2; exit 3`, strings.NewReader(in), false, nil, nil)
	if out != in {
		t.Errorf("stdout %q, want %q", out, in)
	}
	if errOut != "not-a-tty\n" {
		t.Errorf("stderr %q", errOut)
	}
	if code != 3 {
		t.Errorf("code %d, want 3", code)
	}
}

// Large output arrives whole, however long sending takes.
func TestPipeModeLargeOutput(t *testing.T) {
	out, _, code := pipeRun(t, `head -c 5000000 /dev/zero | tr '\0' x`, strings.NewReader(""), false, nil, nil)
	if len(out) != 5000000 || strings.Trim(out, "x") != "" || code != 0 {
		t.Errorf("got %d bytes, code %d", len(out), code)
	}
}

// NoStdin: Claude Code's stdin is /dev/null, and rcc's is not read.
func TestPipeModeNoStdin(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	out, _, code := pipeRun(t, `cat; echo done`, r, true, nil, nil)
	if out != "done\n" || code != 0 {
		t.Errorf("stdout %q code %d", out, code)
	}
}

// A signal reaches Claude Code's process group.
func TestPipeModeSignal(t *testing.T) {
	sigs := make(chan string, 1)
	r, w := io.Pipe()
	defer w.Close()
	launch := `trap 'echo got-term; exit 7' TERM; echo ready; while :; do sleep 0.05; done`
	var out string
	var code int
	done := make(chan struct{})
	go func() {
		out, _, code = pipeRun(t, launch, r, false, sigs, nil)
		close(done)
	}()
	time.Sleep(500 * time.Millisecond)
	sigs <- "TERM"
	<-done
	if out != "ready\ngot-term\n" || code != 7 {
		t.Errorf("stdout %q code %d", out, code)
	}
}

// Pipe mode survives a dropped connection like the terminal does.
func TestPipeModeSurvivesDrop(t *testing.T) {
	r, w := io.Pipe()
	go func() {
		io.WriteString(w, "one\n")
		time.Sleep(700 * time.Millisecond)
		io.WriteString(w, "two\n")
		w.Close()
	}()
	out, _, code := pipeRun(t, `cat`, r, false, nil, func(h *harness) {
		time.Sleep(300 * time.Millisecond)
		h.cut()
	})
	if out != "one\ntwo\n" || code != 0 {
		t.Errorf("stdout %q code %d", out, code)
	}
}

// The status line without a terminal: whole lines, nothing erased.
func TestStatusLinePlain(t *testing.T) {
	var b bytes.Buffer
	s := &statusLine{out: &b, plain: true, width: func() int { return 0 }}
	s.begin(0)
	s.set("connection lost")
	s.set("connection lost")
	s.set("attempt 2")
	if s.end() {
		t.Error("plain status asked for a redraw")
	}
	s.final("gave up")
	if got := b.String(); got != "rcc: connection lost\nrcc: attempt 2\nrcc: gave up\n" {
		t.Errorf("got %q", got)
	}
}
