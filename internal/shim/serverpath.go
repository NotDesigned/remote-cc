package shim

import (
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Claude's Bash runs on A, but its skills, plugins and settings are on B, and
// a skill's instructions tell Claude to run or cat files next to them. Such a
// command fails with "No such file" or "Permission denied", which says
// nothing about the two machines; Run adds that.

// serverPath is a path in B's config directory that a command names.
type serverPath struct {
	There string // what the command means on A ("~/…" is A's home)
	Path  string // on B
}

var (
	unquoter = strings.NewReplacer(`'`, "", `"`, "", `\`, "")
	// pathRe matches a word (or the value of NAME=…, or a redirection's
	// file) that starts like a path, in a command without its quotes.
	pathRe = regexp.MustCompile("(?:^|[\\s=:;|&<>(`])((?:~|\\$HOME|\\$\\{HOME\\}|\\$CLAUDE_CONFIG_DIR|\\$\\{CLAUDE_CONFIG_DIR\\})?/[^\\s;|&<>()`]*)")
)

// serverPaths finds the paths in cmd that are in Claude Code's config
// directory on B (cfg, or ~/.claude there) and exist there.
func serverPaths(cmd, home, cfg string) []serverPath {
	var out []serverPath
	for _, m := range pathRe.FindAllStringSubmatch(unquoter.Replace(cmd), -1) {
		prefix, rest, _ := strings.Cut(m[1], "/")
		var p serverPath
		switch strings.Trim(prefix, "${}") {
		case "":
			p.Path = literal("/" + rest)
			p.There = p.Path
		case "CLAUDE_CONFIG_DIR": // forwarded: the same value on A
			p.Path = literal(cfg + "/" + rest)
			p.There = p.Path
		default:
			p.Path = literal(home + "/" + rest)
			p.There = "~" + strings.TrimPrefix(p.Path, path.Clean(home))
		}
		if !inside(p.Path, cfg) && !inside(p.Path, home+"/.claude") || slices.Contains(out, p) {
			continue
		}
		if _, err := os.Stat(p.Path); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// literal is p, cleaned, up to the first part that the shell expands.
func literal(p string) string {
	if i := strings.IndexAny(p, "*?[{$"); i >= 0 {
		p = p[:strings.LastIndexByte(p[:i], '/')+1]
	}
	return path.Clean(p)
}
