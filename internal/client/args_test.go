package client

import (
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
		"--append-system-prompt-file=/run/x/arg-3-append-system-prompt.txt", "--system-prompt-file", "/run/x/arg-4-system-prompt.txt",
		"--add-dir", dir + "/other", "/no/such", "--plugin-dir", zip, "--settings", `{"a":1}`, "--model", "m", "--", "--settings", "x"}
	if !reflect.DeepEqual(r.Args, want) {
		t.Errorf("args\n got %q\nwant %q", r.Args, want)
	}
	if len(r.Files) != 4 || string(r.Files[0].Content) != `{"model":"x"}` || string(r.Files[3].Content) != "be brief" ||
		r.Append != r.Files[2].Name || string(r.Files[2].Content) != "also this" {
		t.Errorf("files %+v", r.Files)
	}
	if !reflect.DeepEqual(r.Dirs, []string{dir + "/other", dir + "/plugins"}) {
		t.Errorf("dirs %q", r.Dirs)
	}

	if len(r.MCP) != 2 || string(r.MCP[1]) != `{"mcpServers":{"a":{}}}` {
		t.Errorf("mcp %q", r.MCP)
	}
}

// What Claude Code 2.1.325 made of these paths.
func TestProjectSlug(t *testing.T) {
	long := "/tmp/audit-rcc-client/w/long" + strings.Repeat("/"+strings.Repeat("abcdefghij", 5), 5)
	for in, want := range map[string]string{
		"/home/me/my.proj_x": "-home-me-my-proj-x", `C:\me\proj`: "C--me-proj", "/c/me/proj": "-c-me-proj",
		"/tmp/audit-rcc-client/w/项目 a_b":             "-tmp-audit-rcc-client-w----a-b",
		"/tmp/audit-rcc-client/w/emoji-😀-x":          "-tmp-audit-rcc-client-w-emoji----x",
		"/tmp/audit-rcc-client/w/re\u0301sume\u0301": "-tmp-audit-rcc-client-w-re-sume-",
		long: strings.ReplaceAll(long, "/", "-")[:200] + "-bkkikk",
	} {
		if got := projectSlug(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
