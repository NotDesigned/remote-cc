package client

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"remote-cc/internal/pathmap"
	"remote-cc/internal/remote"
	"remote-cc/internal/scripts"
)

// Doctor reports where a session's parts run for this account and project,
// and warns about hook and statusLine commands that name server paths: they
// run on this computer, where those paths do not exist.
func Doctor(cfg Config, w io.Writer) (int, error) {
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return 1, err
	}
	s, err := newSession(cfg, false)
	if err != nil {
		return 1, err
	}
	defer s.conn.Close()
	homeCfg := shadowHome(s.facts, s.acct, s.ccfg)
	fmt.Fprintf(w, "Claude Code runs on the server: %s\n", s.facts["claude"])
	fmt.Fprintf(w, "its user config dir (CLAUDE_CONFIG_DIR) there: %s\n", s.ccfg)
	switch {
	case s.ccfg == s.facts["home"]+"/.claude":
	case homeCfg != "":
		fmt.Fprintf(w, "  in sessions, %s on the server is the same directory\n", homeCfg)
	default:
		fmt.Fprintf(w, "  %s/.claude on the server is a different directory and is not read\n", s.facts["home"])
	}
	if err := s.needsExit(""); err != nil {
		fmt.Fprintf(w, "warning: %v\n", err)
	}
	fmt.Fprintf(w, "Bash, hooks, statusLine, ! commands and stdio MCP servers run on this computer; ~/.claude here is not read in sessions\n")

	out, err := s.conn.Script(false, nil, remote.Vars("CFG", s.ccfg)+scripts.Get("client/settings.sh")).Output()
	if err != nil {
		return 1, fmt.Errorf("reading the account's settings on the server: %w", err)
	}
	sources := []settingsFile{{name: s.ccfg + "/settings.json (server)", data: out}}
	for _, f := range []string{"settings.json", "settings.local.json"} {
		p := filepath.Join(dir, ".claude", f)
		if b, err := os.ReadFile(p); err == nil {
			sources = append(sources, settingsFile{name: p, data: b})
		}
	}
	home, _ := os.UserHomeDir()
	ctx := pathCheck{goos: runtime.GOOS, serverHome: s.facts["home"], localHome: home,
		serverDirs: []string{s.ccfg, s.cfg0}, exists: localExists}
	n := 0
	for _, src := range sources {
		cmds, err := settingsCommands(src.data)
		if err != nil {
			fmt.Fprintf(w, "warning: %s: %v\n", src.name, err)
			n++
			continue
		}
		for _, c := range cmds {
			for _, msg := range ctx.check(c.cmd) {
				fmt.Fprintf(w, "warning: %s, %s: %s\n", src.name, c.where, msg)
				n++
			}
		}
	}
	if n == 0 {
		fmt.Fprintln(w, "no problems found in the hook and statusLine commands")
	} else {
		fmt.Fprintln(w, "Hook and statusLine commands run on this computer: put their scripts here (for example in the project) and use paths of this computer.")
	}
	return 0, nil
}

type settingsFile struct {
	name string
	data []byte
}

// settingCommand is a shell command from a settings file.
type settingCommand struct{ where, cmd string }

// settingsCommands lists the statusLine command and the hooks' commands.
func settingsCommands(data []byte) ([]settingCommand, error) {
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, nil
	}
	var st struct {
		StatusLine *struct{ Type, Command string } `json:"statusLine"`
		Hooks      map[string][]struct {
			Matcher string
			Hooks   []struct{ Type, Command string }
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("not valid JSON (%v)", err)
	}
	var out []settingCommand
	if st.StatusLine != nil && st.StatusLine.Command != "" {
		out = append(out, settingCommand{"statusLine", st.StatusLine.Command})
	}
	events := make([]string, 0, len(st.Hooks))
	for e := range st.Hooks {
		events = append(events, e)
	}
	sort.Strings(events)
	for _, e := range events {
		for _, m := range st.Hooks[e] {
			for _, h := range m.Hooks {
				if h.Command != "" && (h.Type == "" || h.Type == "command") {
					where := "hooks." + e
					if m.Matcher != "" {
						where += " (" + m.Matcher + ")"
					}
					out = append(out, settingCommand{where, h.Command})
				}
			}
		}
	}
	return out, nil
}

// pathCheck decides whether a command names paths that only the server has.
// It stays quiet when unsure: a path that exists on this computer, or one
// outside the server's home and config dirs, is never reported.
type pathCheck struct {
	goos                  string
	serverHome, localHome string
	serverDirs            []string // the config dirs on the server
	exists                func(local string) bool
}

var (
	absPathRe  = regexp.MustCompile(`(?:^|[\s'"=:(])(/[^\s'";|&<>()]+)`)
	homePathRe = regexp.MustCompile(`(?:^|[\s'"=:(])(?:~|\$HOME|\$\{HOME\})(/[^\s'";|&<>()]+)`)
	cfgVarRe   = regexp.MustCompile(`\$\{?CLAUDE_CONFIG_DIR\b`)
)

func (c pathCheck) check(cmd string) []string {
	var msgs []string
	if cfgVarRe.MatchString(cmd) {
		msgs = append(msgs, "uses $CLAUDE_CONFIG_DIR, which is the server's config dir; this computer has no such directory")
	}
	seen := map[string]bool{}
	for _, m := range absPathRe.FindAllStringSubmatch(cmd, -1) {
		p := m[1]
		if seen[p] || !c.serverPath(p) || c.exists(pathmap.ToLocal(c.goos, p)) {
			continue
		}
		seen[p] = true
		msgs = append(msgs, fmt.Sprintf("%s is a path on the server; the command runs on this computer, which does not have it", p))
	}
	for _, m := range homePathRe.FindAllStringSubmatch(cmd, -1) {
		rest := m[1]
		if !strings.HasPrefix(rest, "/.claude/") || c.localHome == "" {
			continue
		}
		if c.exists(filepath.Join(c.localHome, filepath.FromSlash(rest))) {
			continue
		}
		msgs = append(msgs, fmt.Sprintf("~%s does not exist on this computer, where the command runs (~ is this computer's home, not the server's)", rest))
	}
	return msgs
}

// serverPath: under the server's home, its config dirs, /root or /home.
func (c pathCheck) serverPath(p string) bool {
	dirs := append([]string{c.serverHome, "/root", "/home"}, c.serverDirs...)
	for _, d := range dirs {
		d = strings.TrimSuffix(d, "/")
		if d != "" && (p == d || strings.HasPrefix(p, d+"/")) {
			return true
		}
	}
	return false
}

func localExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
