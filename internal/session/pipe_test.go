//go:build linux

package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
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

// A signal gets past input Claude Code does not read.
func TestPipeModeSignalPastUnreadInput(t *testing.T) {
	sigs := make(chan string, 1)
	time.AfterFunc(500*time.Millisecond, func() { sigs <- "TERM" })
	_, _, code := pipeRun(t, `trap 'exit 7' TERM; while :; do sleep 0.05; done`,
		bytes.NewReader(make([]byte, 1<<20)), false, sigs, nil)
	if code != 7 {
		t.Errorf("code %d, want 7", code)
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

// A forwarded port: a connection to it on the server reaches the same port
// here; an editor's lock file lands in the session's ide directory. A port
// taken on the server gets another, changed in the environment, the files
// and the lock file's name.
func TestForwardedPort(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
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
	taken, _ := net.Listen("tcp", "127.0.0.2:0")
	defer taken.Close()
	tp := strconv.Itoa(taken.Addr().(*net.TCPAddr).Port)

	h := &harness{t: t, run: t.TempDir()}
	d, err := newDaemon(daemonConfig{Run: h.run, Grace: time.Minute,
		Launch:       []string{"sh", "-c", `echo "$ANTHROPIC_BASE_URL $CLAUDE_CODE_SSE_PORT"; sleep 2`},
		ForwardHosts: []string{"127.0.0.2"}, Log: log.New(testWriter{t}, "daemon: ", log.Lmicroseconds)})
	if err != nil {
		t.Fatal(err)
	}
	go d.serve()
	t.Cleanup(func() { d.end("test over") })
	var stdout syncBuffer
	res := make(chan error, 1)
	go func() {
		_, err := Run(ClientConfig{Token: "tok", Connect: h.connect,
			Files:    func(rw io.ReadWriteCloser) error { io.Copy(io.Discard, rw); return nil },
			Commands: echo, Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: io.Discard, Pipe: true,
			Env:   map[string]string{"ANTHROPIC_BASE_URL": "http://127.0.0.1:" + tp + "/v1", SSEPortEnv: tp},
			Ports: []int{port, taken.Addr().(*net.TCPAddr).Port},
			IDE: map[int]json.RawMessage{port: json.RawMessage(`{"transport":"ws"}`),
				taken.Addr().(*net.TCPAddr).Port: json.RawMessage(`{"ide":2}`)},
			RunFiles: map[string][]byte{"m.json": []byte(`{"url":"http://localhost:` + tp + `/mcp","other":"localhost:` + tp + `0"}`),
				"../escape": []byte("x")}})
		res <- err
	}()
	var c net.Conn
	for i := 0; i < 100; i++ {
		if c, err = net.Dial("tcp", net.JoinHostPort("127.0.0.2", strconv.Itoa(port))); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(c, "ping\n")
	line, _ := bufio.NewReader(c).ReadString('\n')
	c.Close()
	if line != "ping\n" {
		t.Errorf("through the forward: %q", line)
	}
	// Claude Code starts once the files are there, and the session's directory
	// goes when it ends: both are checked while it runs.
	for i := 0; i < 100 && !strings.Contains(stdout.String(), "\n"); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if b, _ := os.ReadFile(filepath.Join(h.run, "ide", strconv.Itoa(port)+".lock")); string(b) != `{"transport":"ws"}` {
		t.Errorf("lock file %q", b)
	}
	// The taken port's replacement, as Claude Code saw it.
	var q string
	if f := strings.Fields(stdout.String()); len(f) == 2 && strings.HasPrefix(f[0], "http://127.0.0.1:") {
		q = f[1]
		if f[0] != "http://127.0.0.1:"+q+"/v1" || q == tp {
			t.Errorf("environment %q", stdout.String())
		}
	} else {
		t.Fatalf("environment %q", stdout.String())
	}
	if b, _ := os.ReadFile(filepath.Join(h.run, "ide", q+".lock")); string(b) != `{"ide":2}` {
		t.Errorf("lock file for the other port: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(h.run, "m.json")); string(b) != `{"url":"http://localhost:`+q+`/mcp","other":"localhost:`+tp+`0"}` {
		t.Errorf("file %s", b)
	}
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(h.run), "escape")); err == nil {
		t.Error("a file was written outside RUN")
	}
}

// A stdout that can no longer be written (its reader went away) is closed
// for Claude Code too: it gets the error (like Node, the script ignores
// SIGPIPE), and the session ends as it does.
func TestPipeModeStdoutGone(t *testing.T) {
	h, _ := newHarness(t, `trap '' PIPE; i=0; while [ $i -lt 200 ]; do echo line || { echo write-failed >&2; exit 9; }; i=$((i+1)); sleep 0.02; done; exit 0`, time.Minute)
	var stderr syncBuffer
	res := make(chan [2]any, 1)
	go func() {
		code, err := Run(ClientConfig{Token: "tok", Connect: h.connect,
			Files:    func(rw io.ReadWriteCloser) error { io.Copy(io.Discard, rw); return nil },
			Commands: echo, Stdin: strings.NewReader(""), Stdout: &failAfter{n: 3}, Stderr: &stderr, Pipe: true})
		res <- [2]any{code, err}
	}()
	select {
	case r := <-res:
		if r[1] != nil || r[0].(int) != 9 || !strings.Contains(stderr.String(), "write-failed") {
			t.Errorf("code %v err %v stderr %q", r[0], r[1], stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Claude Code went on writing to a closed stdout")
	}
}

// failAfter accepts n writes, then fails like a closed pipe.
type failAfter struct{ n int }

func (f *failAfter) Write(p []byte) (int, error) {
	if f.n == 0 {
		return 0, io.ErrClosedPipe
	}
	f.n--
	return len(p), nil
}
