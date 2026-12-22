package shim

import (
	"os"
	"path"
	"regexp"
	"strings"

	"remote-cc/internal/proto"
)

// Claude Code (2.1.355) puts a script of its own before rm on the PATH of its
// commands: it refuses to remove the home directory, system directories and
// the like. The script is on B, so on A the setup would not find it and go on
// without (its `test -x … || :`): rm works, unchecked, on the user's own
// files. So the script goes to A with the first command of the session.

// rmGuardRe finds the script in Claude Code's setup.
var rmGuardRe = regexp.MustCompile(`\\builtin test -x (/[A-Za-z0-9_./-]+/rm-guard/([0-9a-f]+))/rm && `)

// moveRmGuard has the setup use the script at $RCC_RM_GUARD on A, which the
// agent sets, and returns where it is on B ("": none).
func moveRmGuard(setup string) (moved, guard string) {
	m := rmGuardRe.FindStringSubmatch(setup)
	if m == nil {
		return setup, ""
	}
	return strings.ReplaceAll(setup, m[1], `"$RCC_RM_GUARD"`), m[1] + "/rm"
}

// sendRmGuard names the script to A, and sends it along until A needs it no more.
func sendRmGuard(file string) *proto.RmGuard {
	if file == "" {
		return nil
	}
	g := &proto.RmGuard{ID: path.Base(path.Dir(file)), Home: os.Getenv("HOME")}
	if _, err := os.Stat(runFile("rm-guard-" + g.ID)); err == nil {
		return g
	}
	b, err := os.ReadFile(file)
	if err != nil || len(b) > 256<<10 {
		return nil
	}
	g.Script = string(b)
	return g
}

// settleRmGuard notes whether script id must go along with the next command: A
// may lose it, when its temporary directory is cleaned.
func settleRmGuard(id string, settled bool) {
	f := runFile("rm-guard-" + id)
	switch {
	case f == "":
	case settled:
		os.WriteFile(f, nil, 0o600)
	default:
		os.Remove(f)
	}
}
