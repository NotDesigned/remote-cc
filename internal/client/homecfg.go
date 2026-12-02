package client

import "strings"

// shadowHome is the server's ~/.claude that the session's mount namespace
// covers with the account's config dir (CLAUDE_CONFIG_DIR), or "" when it
// stays as it is. Claude (and whatever instructions it follows) tends to
// write user-level configuration to ~/.claude, which Claude Code does not
// read when CLAUDE_CONFIG_DIR points elsewhere. Left alone: the default
// account (that is ~/.claude), a config dir nested in ~/.claude or around
// it, a ~/.claude that is a symlink or not a directory (probe.sh's
// home_claude), and a claude installed under ~/.claude (it would disappear
// from the session).
func shadowHome(facts map[string]string, acct, ccfg string) string {
	home := strings.TrimSuffix(facts["home"], "/")
	if acct == "" || home == "" || ccfg == "" {
		return ""
	}
	hc := home + "/.claude"
	within := func(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
	switch {
	case within(ccfg, hc), within(hc, ccfg):
		return ""
	case facts["home_claude"] != "dir" && facts["home_claude"] != "none":
		return ""
	case within(facts["claude"], hc):
		return ""
	}
	return hc
}
