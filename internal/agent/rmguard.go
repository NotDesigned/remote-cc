package agent

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"

	"remote-cc/internal/proto"
	"remote-cc/internal/remote"
)

var (
	guardIDRe = regexp.MustCompile(`^[0-9a-f]{8,128}$`)
	guardOwn  = regexp.MustCompile(`(?m)^own=.*$`)
)

// rmGuard puts Claude Code's rm check (see shim/rmguard.go) in the agent's
// private directory and returns the directory it is in, "" if there is none.
// settled: the script need not be sent again.
// The script has paths of B's written into it: its own place, and the home
// directory it protects, which here is this user's.
func (a *Agent) rmGuard(g *proto.RmGuard) (dir string, settled bool) {
	// Not tried on Windows, whose paths the script would see in two forms.
	if runtime.GOOS == "windows" {
		return "", true
	}
	if g == nil || a.opt.TempDir == "" || !guardIDRe.MatchString(g.ID) {
		return "", false
	}
	own := filepath.Join(a.opt.TempDir, "rm-guard")
	dir = filepath.Join(own, g.ID)
	if _, err := os.Stat(filepath.Join(dir, "rm")); err == nil {
		return dir, true
	}
	home, err := os.UserHomeDir()
	if g.Script == "" || err != nil {
		return "", false
	}
	script := guardOwn.ReplaceAllLiteralString(g.Script, "own="+remote.Quote(own))
	if g.Home != "" {
		// A line of its left= list, alone or in one pair of quotes.
		re := regexp.MustCompile(`(?m)^(left=)?(\'?)` + regexp.QuoteMeta(g.Home) + `(\'?)$`)
		script = re.ReplaceAllStringFunc(script, func(l string) string {
			m := re.FindStringSubmatch(l)
			if m[1] != "" && m[2] == "" && m[3] == "" {
				return m[1] + remote.Quote(home)
			}
			q := remote.Quote(home)
			return m[1] + m[2] + q[1:len(q)-1] + m[3]
		})
	}
	if os.MkdirAll(dir, 0o700) != nil {
		return "", false
	}
	// Renamed into place: commands run side by side.
	f, err := os.CreateTemp(dir, "new-")
	if err != nil {
		return "", false
	}
	_, err = f.WriteString(script)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(f.Name(), 0o700)
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, "rm"))
	}
	if err != nil {
		os.Remove(f.Name())
		return "", false
	}
	return dir, true
}
