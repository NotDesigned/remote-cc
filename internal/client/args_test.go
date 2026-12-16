package client

import (
	"os"
	"path/filepath"
	"reflect"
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

	if len(r.MCP) != 2 || string(r.MCP[1]) != `{"mcpServers":{"a":{}}}` {
		t.Errorf("mcp %q", r.MCP)
	}
}

func TestProjectSlug(t *testing.T) {
	for in, want := range map[string]string{"/home/me/my.proj_x": "-home-me-my-proj-x", `C:\me\proj`: "C--me-proj", "/c/me/proj": "-c-me-proj"} {
		if got := projectSlug(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
