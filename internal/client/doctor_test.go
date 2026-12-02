package client

import (
	"reflect"
	"strings"
	"testing"
)

func TestSettingsCommands(t *testing.T) {
	got, err := settingsCommands([]byte(`{
  "statusLine": {"type": "command", "command": "bash /root/.claude/statusline.sh"},
  "hooks": {
    "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "/root/hooks/check.sh"}, {"type": "prompt", "prompt": "x"}]}],
    "Stop": [{"hooks": [{"type": "command", "command": "say done"}]}]
  },
  "model": "opus"
}`))
	want := []settingCommand{{"statusLine", "bash /root/.claude/statusline.sh"}, {"hooks.PreToolUse (Bash)", "/root/hooks/check.sh"}, {"hooks.Stop", "say done"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v %q", err, got)
	}
	if got, err := settingsCommands([]byte("  \n")); err != nil || got != nil {
		t.Fatalf("empty: %v %q", err, got)
	}
	if _, err := settingsCommands([]byte("{")); err == nil {
		t.Fatal("bad JSON accepted")
	}
}

func TestPathCheck(t *testing.T) {
	local := map[string]bool{"/Users/me/proj/sl.sh": true, "/home/me/x.sh": true, "/Users/me/.claude/ok.sh": true}
	c := pathCheck{goos: "darwin", serverHome: "/root", localHome: "/Users/me",
		serverDirs: []string{"/root/.local/share/rcc/accounts/m-1", "/root/.claude"},
		exists:     func(p string) bool { return local[p] }}
	for _, tc := range []struct {
		cmd  string
		want []string // substrings, one per message
	}{
		{"bash /root/.claude/statusline.sh", []string{"/root/.claude/statusline.sh is a path on the server"}},
		{`"/root/.local/share/rcc/accounts/m-1/hooks/a.sh" --x`, []string{"/root/.local/share/rcc/accounts/m-1/hooks/a.sh is a path"}},
		{"sh $CLAUDE_CONFIG_DIR/sl.sh", []string{"uses $CLAUDE_CONFIG_DIR"}},
		{"sh ${CLAUDE_CONFIG_DIR}/sl.sh", []string{"uses $CLAUDE_CONFIG_DIR"}},
		{"node /home/other/x.js && /root/a.sh; /root/a.sh", []string{"/home/other/x.js", "/root/a.sh"}},
		{"~/.claude/missing.sh", []string{"~/.claude/missing.sh does not exist on this computer"}},
		{"$HOME/.claude/missing.sh", []string{"~/.claude/missing.sh does not exist"}},
		// Quiet: exists here, not a server-looking path, or not ~/.claude.
		{"/Users/me/proj/sl.sh", nil},
		{"$CLAUDE_PROJECT_DIR/.claude/hooks/x.sh", nil},
		{"/home/me/x.sh", nil},
		{"/usr/local/bin/notify", nil},
		{"/opt/tool/run --url https://example.com/root/x", nil},
		{"~/.claude/ok.sh", nil},
		{"~/bin/sl.sh", nil},
		{"jq -r .model", nil},
	} {
		got := c.check(tc.cmd)
		if len(got) != len(tc.want) {
			t.Errorf("%q: %q, want %d message(s)", tc.cmd, got, len(tc.want))
			continue
		}
		for i, w := range tc.want {
			if !strings.Contains(got[i], w) {
				t.Errorf("%q: %q lacks %q", tc.cmd, got[i], w)
			}
		}
	}
	// Windows: /c/… paths are checked as C:\…; a server path never exists.
	win := c
	win.goos = "windows"
	win.exists = func(p string) bool { return p == `C:\Users\me\proj\sl.sh` }
	if got := win.check("bash /c/Users/me/proj/sl.sh"); len(got) != 0 {
		t.Errorf("windows local path: %q", got)
	}
	if got := win.check("bash /root/sl.sh"); len(got) != 1 {
		t.Errorf("windows server path: %q", got)
	}
}
