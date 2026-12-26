package client

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"testing"
)

func TestLoopbackPort(t *testing.T) {
	for u, want := range map[string]int{"http://127.0.0.1:3456": 3456, "http://localhost:80/v1": 80, "https://[::1]:8443": 8443,
		"http://localhost/v1": 0, "https://api.anthropic.com": 0, "http://10.0.0.1:80": 0, "": 0, "ws://127.0.0.2:9": 0} {
		if got := loopbackPort(u); got != want {
			t.Errorf("%q: %d, want %d", u, got, want)
		}
	}
	got := mcpLoopbackPorts([]byte(`{"mcpServers":{"a":{"type":"http","url":"http://localhost:7000/mcp"},"b":{"command":"x"},"c":{"url":"https://example.com"}}}`))
	if !reflect.DeepEqual(got, []int{7000}) {
		t.Errorf("mcp ports %v", got)
	}
}

// editor is a port that an editor listens on, or did until it crashed.
func editor(t *testing.T, running bool) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if running {
		t.Cleanup(func() { l.Close() })
	} else {
		l.Close()
	}
	return l.Addr().(*net.TCPAddr).Port
}

// writeLock leaves an editor's lock file in Claude Code's config directory.
func writeLock(t *testing.T, port int, lock map[string]any) {
	b, _ := json.Marshal(lock)
	write(t, filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "ide", strconv.Itoa(port)+".lock"), string(b))
}

// The editors' lock files for this directory (or the editor whose terminal
// runs claude), made fit for the server; CLAUDE_CODE_SSE_PORT goes along
// when that editor's port is forwarded. One that an editor left behind when
// it crashed is not taken along: at the server's end its port would answer.
func TestIDELocks(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	proj := filepath.Join(t.TempDir(), "proj")
	mine, other, terminals := editor(t, true), editor(t, true), editor(t, true)
	writeLock(t, mine, map[string]any{"pid": 7, "workspaceFolders": []string{proj}, "ideName": "IntelliJ", "transport": "ws", "runningInWindows": true, "authToken": "a"})
	writeLock(t, editor(t, false), map[string]any{"pid": 7, "workspaceFolders": []string{proj}})
	writeLock(t, other, map[string]any{"pid": 8, "workspaceFolders": []string{"/elsewhere"}})
	writeLock(t, terminals, map[string]any{"pid": 9, "workspaceFolders": []string{"/elsewhere"}})
	write(t, filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "ide", "bad.lock"), "{")
	t.Setenv("CLAUDE_CODE_SSE_PORT", strconv.Itoa(terminals))
	locks := ideLocks(runtime.GOOS, filepath.Join(proj, "sub"))
	if len(locks) != 2 || locks[mine] == nil || locks[terminals] == nil {
		t.Fatalf("locks %v", locks)
	}
	var l map[string]any
	json.Unmarshal(locks[mine], &l)
	if _, ok := l["pid"]; ok || l["runningInWindows"] != false || l["authToken"] != "a" || l["ideName"] != "IntelliJ" {
		t.Errorf("rewritten lock %v", l)
	}
	if runtime.GOOS != "windows" && !reflect.DeepEqual(l["workspaceFolders"], []any{proj}) {
		t.Errorf("folders %v", l["workspaceFolders"])
	}
	env := map[string]string{"ANTHROPIC_BASE_URL": "http://127.0.0.1:80"}
	want := []int{80, 443, mine, terminals}
	slices.Sort(want)
	if got := forwards(env, []int{443, 80}, locks); !reflect.DeepEqual(got, want) {
		t.Errorf("ports %v, want %v", got, want)
	}
	if env["CLAUDE_CODE_SSE_PORT"] != strconv.Itoa(terminals) {
		t.Errorf("env %v", env)
	}
}

// VS Code writes a Windows drive letter in lower case; elsewhere it is upper.
func TestIDELocksWindows(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	port := editor(t, true)
	writeLock(t, port, map[string]any{"workspaceFolders": []string{`c:\Users\me\proj`}})
	var l map[string]any
	json.Unmarshal(ideLocks("windows", `C:\Users\me\proj\sub`)[port], &l)
	if !reflect.DeepEqual(l["workspaceFolders"], []any{"/c/Users/me/proj"}) {
		t.Errorf("lock %v", l)
	}
	if locks := ideLocks("windows", `C:\Users\me\project`); len(locks) != 0 {
		t.Errorf("another directory: %v", locks)
	}
}

// An editor may listen on ::1 only.
func TestListeningIPv6(t *testing.T) {
	l, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 here: %v", err)
	}
	defer l.Close()
	if !listening(l.Addr().(*net.TCPAddr).Port) {
		t.Error("not found")
	}
}
