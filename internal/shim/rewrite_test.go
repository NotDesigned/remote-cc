package shim

import (
	_ "embed"
	"strings"
	"testing"
)

// Captured from Claude Code 2.1.355 (its config directory renamed to
// /root/.claude). The setup before the user's command names files of the
// server's, evals code of its own and puts its rm check on PATH.
//
//go:embed testdata/bash-2.1.355
var captured355 string

// with355 is what 2.1.355 makes of the user's command.
func with355(user string) string {
	return strings.Replace(captured355, `'cat /etc/claude-code/managed-settings.json'`, "'"+strings.ReplaceAll(user, "'", `'"'"'`)+"'", 1)
}

// The user's own command is told apart from Claude Code's setup, or not at
// all.
func TestRewriteUserCommand(t *testing.T) {
	for _, user := range []string{"cat /etc/claude-code/managed-settings.json", "echo 'a b' && eval 'echo x' && touch f",
		`grep "it's" < /dev/null && pwd -P >| /tmp/x`, "a\nb \\", "true && eval ls", "cat ~/.claude/x < /dev/null"} {
		if r := Rewrite(with355(user)); r.User != user || r.CwdFile != "/tmp/claude-12a3-cwd" {
			t.Errorf("%q: User %q CwdFile %q", user, r.User, r.CwdFile)
		}
	}
	if r := Rewrite(captured); r.User != "cd /tmp && echo hello-from-bash" {
		t.Errorf("2.1.330: %q", r.User)
	}
	for _, cmd := range []string{"cat /root/.claude/x", "{ eval 'x'; }", "a && eval 'x' ; y", "a && eval $x", "a && eval 'x", "a && eval 'x' y"} {
		if r := Rewrite(cmd + " && pwd -P >| /tmp/claude-1-cwd"); r.User != "" {
			t.Errorf("%q: User %q", cmd, r.User)
		}
	}
}

// Captured verbatim from Claude Code 2.1.330.
const captured = `source /root/.claude/shell-snapshots/snapshot-bash-1795279000419-hc5fxc.sh 2>/dev/null || true && { \builtin shopt -u extglob || \builtin setopt NO_EXTENDED_GLOB NO_BARE_GLOB_QUAL NO_BRACE_CCL NO_MAGIC_EQUAL_SUBST NO_EQUALS; } >/dev/null 2>&1 || true && { \builtin unalias -- 'which'; \builtin unset -f -- 'which'; } >/dev/null 2>&1 || true && eval 'cd /tmp && echo hello-from-bash' < /dev/null && pwd -P >| /tmp/claude-b614-cwd`

func TestRewriteCaptured(t *testing.T) {
	r := Rewrite(captured)
	if r.CwdFile != "/tmp/claude-b614-cwd" {
		t.Fatalf("CwdFile = %q", r.CwdFile)
	}
	want := `{ \builtin shopt -u extglob || \builtin setopt NO_EXTENDED_GLOB NO_BARE_GLOB_QUAL NO_BRACE_CCL NO_MAGIC_EQUAL_SUBST NO_EQUALS; } >/dev/null 2>&1 || true && { \builtin unalias -- 'which'; \builtin unset -f -- 'which'; } >/dev/null 2>&1 || true && eval 'cd /tmp && echo hello-from-bash' < /dev/null && pwd -P >| "$RCC_CWD_FILE"`
	if r.Cmd != want {
		t.Fatalf("Cmd =\n%s\nwant\n%s", r.Cmd, want)
	}
}

func TestRewriteQuotedPaths(t *testing.T) {
	r := Rewrite(`source '/home/a b/.claude/shell-snapshots/s.sh' 2>/dev/null || true && eval ls && pwd -P >| '/tmp/x y-cwd'`)
	if r.CwdFile != "/tmp/x y-cwd" || r.Cmd != `eval ls && pwd -P >| "$RCC_CWD_FILE"` || r.User != "ls" {
		t.Fatalf("%+v", r)
	}
}

func TestRewritePassthrough(t *testing.T) {
	r := Rewrite("echo hi")
	if r.Cmd != "echo hi" || r.CwdFile != "" {
		t.Fatalf("%+v", r)
	}
}
