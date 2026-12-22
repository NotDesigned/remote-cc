package shim

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

// serverPaths finds what a command names in the config directory on the
// server, in the ways a shell command can write it, and nothing else.
func TestServerPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the shim runs on the server, which is Linux")
	}
	home := t.TempDir()
	cfg := filepath.Join(home, ".local/share/rcc/accounts/a")
	for _, f := range []string{cfg + "/skills/s/SKILL.md", cfg + "/skills/s/run.sh", home + "/.claude/skills/s/SKILL.md", home + "/other"} {
		os.MkdirAll(filepath.Dir(f), 0o755)
		os.WriteFile(f, nil, 0o644)
	}
	md := serverPath{There: cfg + "/skills/s/SKILL.md", Path: cfg + "/skills/s/SKILL.md"}
	homeMD := serverPath{There: "~/.claude/skills/s/SKILL.md", Path: home + "/.claude/skills/s/SKILL.md"}
	sDir := serverPath{There: cfg + "/skills/s", Path: cfg + "/skills/s"}
	for cmd, want := range map[string][]serverPath{
		"cat " + md.Path:                                  {md},
		"cat '" + md.Path + "' | head":                    {md},
		`eval 'cat '\''` + md.Path + `'\'''`:              {md},
		"cat < " + md.Path + "; echo":                     {md},
		"F=" + md.Path + " x":                             {md},
		"cat $CLAUDE_CONFIG_DIR/skills/s/SKILL.md":        {md},
		`cat "${CLAUDE_CONFIG_DIR}"/skills/s/SKILL.md`:    {md},
		"cat ~/.claude/skills/s/SKILL.md":                 {homeMD},
		`cat "$HOME/.claude/skills/s/SKILL.md"`:           {homeMD},
		"cat " + homeMD.Path:                              {{There: homeMD.Path, Path: homeMD.Path}},
		"cd " + sDir.Path + "/ && ./run.sh":               {sDir},
		"cat " + sDir.Path + "/*.md":                      {sDir},
		"cat " + md.Path + " ~/.claude/skills/s/SKILL.md": {md, homeMD},
		"cat " + md.Path + " " + md.Path:                  {md},
		"cat " + cfg + "/skills/none/SKILL.md":            nil, // not on the server either
		"cat ~/other " + home + "/other":                  nil, // not the config directory
		"cat x" + md.Path + " " + cfg + "-old/x ~me/x":    nil,
		"cat ~/.claude/../other":                          nil,
		"git status":                                      nil,
	} {
		if got := serverPaths(cmd, home, cfg); !reflect.DeepEqual(got, want) {
			t.Errorf("%s\n got %v\nwant %v", cmd, got, want)
		}
	}
	if got := serverPaths("cat ~/.claude/skills/s/SKILL.md", home, ""); !reflect.DeepEqual(got, []serverPath{homeMD}) {
		t.Errorf("no CLAUDE_CONFIG_DIR: %v", got)
	}
}
