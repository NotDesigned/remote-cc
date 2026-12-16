package client

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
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

// The editors' lock files for this directory (or the editor whose terminal
// runs claude), made fit for the server; CLAUDE_CODE_SSE_PORT goes along
// when that editor's port is forwarded.
func TestIDELocks(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	proj := filepath.Join(t.TempDir(), "proj")
	os.MkdirAll(filepath.Join(cfg, "ide"), 0o700)
	write := func(port string, lock map[string]any) {
		b, _ := json.Marshal(lock)
		os.WriteFile(filepath.Join(cfg, "ide", port+".lock"), b, 0o600)
	}
	write("1111", map[string]any{"pid": 7, "workspaceFolders": []string{proj}, "ideName": "IntelliJ", "transport": "ws", "runningInWindows": true, "authToken": "a"})
	write("2222", map[string]any{"pid": 8, "workspaceFolders": []string{"/elsewhere"}})
	write("3333", map[string]any{"pid": 9, "workspaceFolders": []string{"/elsewhere"}})
	os.WriteFile(filepath.Join(cfg, "ide", "bad.lock"), []byte("{"), 0o600)
	t.Setenv("CLAUDE_CODE_SSE_PORT", "3333")
	locks := ideLocks(filepath.Join(proj, "sub"))
	if len(locks) != 2 || locks[1111] == nil || locks[3333] == nil {
		t.Fatalf("locks %v", locks)
	}
	var l map[string]any
	json.Unmarshal(locks[1111], &l)
	if _, ok := l["pid"]; ok || l["runningInWindows"] != false || l["authToken"] != "a" || l["ideName"] != "IntelliJ" {
		t.Errorf("rewritten lock %v", l)
	}
	if runtime.GOOS != "windows" && !reflect.DeepEqual(l["workspaceFolders"], []any{proj}) {
		t.Errorf("folders %v", l["workspaceFolders"])
	}
	env := map[string]string{"ANTHROPIC_BASE_URL": "http://127.0.0.1:3456"}
	if got := forwards(env, []int{7000, 3456}, locks); !reflect.DeepEqual(got, []int{1111, 3333, 3456, 7000}) {
		t.Errorf("ports %v", got)
	}
	if env["CLAUDE_CODE_SSE_PORT"] != "3333" {
		t.Errorf("env %v", env)
	}
}
