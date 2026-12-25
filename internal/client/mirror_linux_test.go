package client

import (
	"os"
	"path/filepath"
	"testing"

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
