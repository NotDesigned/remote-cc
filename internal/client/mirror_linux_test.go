package client

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"remote-cc/internal/remote"
)

// mirrorTest is a session whose server is this machine, with the folder of
// its project on the server and here.
func mirrorTest(t *testing.T) (s *session, server, here string) {
	t.Helper()
	conn, err := remote.Open(fakeSSH(t, `exec sh -c "$last"`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	cfg, local := t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", local)
	return &session{conn: conn, ccfg: cfg, cwd: "/p", localCwd: "/p"}, cfg + "/projects/-p", local + "/projects/-p"
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantFiles(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	for name, s := range want {
		if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != s {
			t.Errorf("%s: %q, want %q", name, b, s)
		}
	}
}

// The transcripts are copied, and nothing else of the folder: Claude Code
// keeps its memory of the project there too, and the local one's is its own.
// A conversation that went on here is not taken back to the server's state.
func TestMirrorHistoryKeepsWhatIsHere(t *testing.T) {
	const id = "0f0e8f8e-1111-4222-8333-444455556666"
	s, server, here := mirrorTest(t)
	write(t, server+"/new.jsonl", "1\n")
	write(t, server+"/longer.jsonl", "1\n2\n")
	write(t, here+"/longer.jsonl", "1\n")
	write(t, server+"/continued.jsonl", "1\n")
	write(t, here+"/continued.jsonl", "1\nhere\n")
	write(t, server+"/both.jsonl", "1\nthere\nthere\n")
	write(t, here+"/both.jsonl", "1\nhere\n")
	write(t, server+"/"+id+"/subagents/agent-1.jsonl", "a\n")
	write(t, server+"/memory/MEMORY.md", "the server's")
	write(t, here+"/memory/MEMORY.md", "mine")
	write(t, server+"/memory/more.md", "the server's")
	if err := s.mirrorHistory(); err != nil {
		t.Fatal(err)
	}
	wantFiles(t, here, map[string]string{"new.jsonl": "1\n", "longer.jsonl": "1\n2\n", "continued.jsonl": "1\nhere\n",
		"both.jsonl": "1\nhere\n", id + "/subagents/agent-1.jsonl": "a\n", "memory/MEMORY.md": "mine", "memory/more.md": ""})
}

// Runs that end together, as a program's often do, each get all of the
// transcripts here, also while another session goes on writing one.
func TestMirrorHistoryTogether(t *testing.T) {
	s, server, here := mirrorTest(t)
	want := map[string]string{}
	for i := range 30 {
		name := fmt.Sprintf("s%d.jsonl", i)
		want[name] = strings.Repeat(name+"\n", 20000)
		write(t, server+"/"+name, want[name])
	}
	for range 5 {
		os.RemoveAll(here)
		errs := make(chan error)
		for range 3 {
			go func() { errs <- s.mirrorHistory() }()
		}
		for range 3 {
			if err := <-errs; err != nil {
				t.Error(err)
			}
		}
		wantFiles(t, here, want)
	}

	growing, err := os.OpenFile(server+"/s1.jsonl", os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go func() {
		defer growing.Close()
		for {
			select {
			case <-stop:
				return
			default:
				growing.WriteString("more\n")
			}
		}
	}()
	for range 5 {
		if err := s.mirrorHistory(); err != nil {
			t.Error(err)
		}
	}
	close(stop)
	if left, _ := filepath.Glob(here + "/*.rcc-*"); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
}

// What is here already is not sent again.
func TestMirrorHistorySendsWhatChanged(t *testing.T) {
	s, server, here := mirrorTest(t)
	sent := filepath.Join(t.TempDir(), "sent")
	tg := fakeSSH(t, `exec sh -c "$last" | tee "`+sent+`"`)
	s.conn.T = tg
	write(t, server+"/old.jsonl", strings.Repeat("old\n", 1<<20))
	write(t, server+"/grows.jsonl", "1\n")
	for range 2 {
		if err := s.mirrorHistory(); err != nil {
			t.Fatal(err)
		}
		write(t, server+"/grows.jsonl", "1\n2\n")
	}
	wantFiles(t, here, map[string]string{"grows.jsonl": "1\n2\n"})
	if fi, err := os.Stat(sent); err != nil || fi.Size() > 100<<10 {
		t.Errorf("sent %d bytes for one line more, %v", fi.Size(), err)
	}
}

// A copy that cannot be written here ends with an error, although the
// server still has more to send.
func TestMirrorHistoryLocalFailure(t *testing.T) {
	s, server, here := mirrorTest(t)
	write(t, server+"/a.jsonl", strings.Repeat("x", 4<<20))
	write(t, filepath.Dir(here), "") // not a directory
	returnsWithin(t, 10*time.Second, func() {
		if err := s.mirrorHistory(); err == nil {
			t.Error("no error")
		}
	})
}
