package client

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRewriteArgs(t *testing.T) {
	dir := t.TempDir()
	if d, err := filepath.EvalSymlinks(dir); err == nil {
		dir = d
	}
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(s), 0o644)
		return p
	}
	write("settings.json", `{"model":"x"}`)
	write("mcp.json", `{"mcpServers":{}}`)
	write("sys.txt", "be brief")
	write("app.txt", "also this")
	os.Mkdir(filepath.Join(dir, "other"), 0o755)
	zip := write("plugins/p.zip", "zip")
	e := argsEnv{Cwd: dir, Run: "/run/x", GOOS: "linux"}
	r, err := rewriteArgs([]string{"-p", "--settings", "settings.json", "--mcp-config", "mcp.json", `{"mcpServers":{"a":{}}}`,
		"--append-system-prompt-file=app.txt", "--system-prompt-file", "sys.txt", "--add-dir", "other", "/no/such",
		"--plugin-dir", zip, "--settings", `{"a":1}`, "--model", "m", "--", "--settings", "x"}, e)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-p", "--settings", "/run/x/arg-1-settings.json", "--mcp-config", "/run/x/arg-2-mcp.json", `{"mcpServers":{"a":{}}}`,
		"--append-system-prompt", "also this", "--system-prompt-file", "/run/x/arg-3-system-prompt.txt",
		"--add-dir", dir + "/other", "/no/such", "--plugin-dir", zip, "--settings", `{"a":1}`, "--model", "m", "--", "--settings", "x"}
	if !reflect.DeepEqual(r.Args, want) {
		t.Errorf("args\n got %q\nwant %q", r.Args, want)
	}
	if len(r.Files) != 3 || string(r.Files[0].Content) != `{"model":"x"}` || string(r.Files[2].Content) != "be brief" {
		t.Errorf("files %+v", r.Files)
	}
	if !reflect.DeepEqual(r.Dirs, []string{dir + "/other", dir + "/plugins"}) {
		t.Errorf("dirs %q", r.Dirs)
	}

	// With MCP rewriting, inline configurations become files too.
	e.MCP = func(b []byte) ([]byte, error) { return append([]byte("X"), b...), nil }
	r, err = rewriteArgs([]string{"--mcp-config", `{"mcpServers":{}}`, "--strict-mcp-config"}, e)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.Args, []string{"--mcp-config", "/run/x/arg-1-mcp.json", "--strict-mcp-config"}) || string(r.Files[0].Content) != `X{"mcpServers":{}}` {
		t.Errorf("args %q files %+v", r.Args, r.Files)
	}
}

func TestLocalMCP(t *testing.T) {
	in := `{"mcpServers":{
		"local":{"command":"npx","args":["-y","srv"],"env":{"TOKEN":"t","A":"b"}},
		"bare":{"type":"stdio","command":"/opt/x"},
		"web":{"type":"http","url":"http://x"},
		"sdk":{"type":"sdk","name":"s"}},"other":1}`
	b, err := localMCP([]byte(in), "/c/shim", "unix:/run/s", "tok")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
		Other      int                       `json:"other"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	l := got.MCPServers["local"]
	if l["command"] != "/c/shim" || !reflect.DeepEqual(l["args"], []any{"__rcc-exec", "--env", "A,TOKEN", "--", "npx", "-y", "srv"}) ||
		!reflect.DeepEqual(l["env"], map[string]any{"TOKEN": "t", "A": "b", "RCC_SOCK": "unix:/run/s", "RCC_TOKEN": "tok"}) {
		t.Errorf("local: %v", l)
	}
	if a := got.MCPServers["bare"]["args"]; !reflect.DeepEqual(a, []any{"__rcc-exec", "--env", "", "--", "/opt/x"}) {
		t.Errorf("bare: %v", a)
	}
	if got.MCPServers["web"]["url"] != "http://x" || got.MCPServers["sdk"]["command"] != nil || got.Other != 1 {
		t.Errorf("others changed: %s", b)
	}
	if _, err := localMCP([]byte(`[1]`), "s", "k", "t"); err == nil || !strings.Contains(err.Error(), "JSON object") {
		t.Errorf("err %v", err)
	}
}

func TestProjectSlug(t *testing.T) {
	for in, want := range map[string]string{"/home/me/my.proj_x": "-home-me-my-proj-x", `C:\me\proj`: "C--me-proj", "/c/me/proj": "-c-me-proj"} {
		if got := projectSlug(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
