package shim

import (
	"regexp"
	"strings"
)

// Claude Code (verified on 2.1.x) invokes CLAUDE_CODE_SHELL_PREFIX as
//
//	bash -c -l "'<prefix>' '<cmd>'"
//
// where <cmd> looks like:
//
//	source /root/.claude/shell-snapshots/snapshot-bash-….sh 2>/dev/null || true
//	  && { …setup… } && eval '<user command>' < /dev/null
//	  && pwd -P >| /tmp/claude-xxxx-cwd
//
// The setup of newer versions (2.1.345, 2.1.355: testdata) also evals code of
// its own, and puts Claude Code's rm check first on PATH.
//
// The snapshot captures B's shell environment and must not run on A. The
// trailing `pwd -P >| FILE` is how Claude Code tracks `cd`; FILE must end up
// on B, so we redirect it to a temp file on A and copy the result back.

var (
	snapshotRe = regexp.MustCompile(`^source ('[^']*'|\S+) 2>/dev/null \|\| true && `)
	cwdRe      = regexp.MustCompile(` && pwd -P >\| ('[^']*'|\S+)$`)
)

type Rewritten struct {
	Cmd string
	// CwdFile is the path on B that Claude Code expects the final cwd in;
	// empty if the command had no cwd-tracking suffix.
	CwdFile string
	// User is the command Claude asked for: what Claude Code's wrapper evals
	// ("" if it cannot be told apart). The setup before it is Claude Code's.
	User string
	// RmGuard is Claude Code's rm check on B that the setup puts on PATH; Cmd
	// has it at $RCC_RM_GUARD instead (see rmguard.go).
	RmGuard string
}

func Rewrite(cmd string) Rewritten {
	var r Rewritten
	if m := snapshotRe.FindStringSubmatch(cmd); m != nil && strings.Contains(m[1], "snapshot") {
		cmd = cmd[len(m[0]):]
	}
	suffix := ""
	if m := cwdRe.FindStringSubmatchIndex(cmd); m != nil {
		r.CwdFile = unquote(cmd[m[2]:m[3]])
		cmd, suffix = cmd[:m[0]], ` && pwd -P >| "$RCC_CWD_FILE"`
	}
	if setup, eval, user, ok := splitUser(cmd); ok {
		r.User = user
		setup, r.RmGuard = moveRmGuard(setup)
		cmd = setup + eval
	}
	r.Cmd = cmd + suffix
	return r
}

// splitUser splits what Claude Code built around the user's command: setup is
// its own, eval is `eval '<user>'` with what follows, user the command. ok is
// false unless eval's one argument ends cmd (but for its < /dev/null): the
// setup has evals of its own, and the user's command may hold anything.
func splitUser(cmd string) (setup, eval, user string, ok bool) {
	const and = " && "
	at := -1
	if strings.HasPrefix(cmd, "eval ") {
		at = 0
	}
	for i := 0; i < len(cmd); {
		if strings.HasPrefix(cmd[i:], and+"eval ") {
			at = i + len(and)
			i = at
		}
		_, n := shellChar(cmd[i:])
		if n == 0 {
			return "", "", "", false
		}
		i += n
	}
	if at < 0 {
		return "", "", "", false
	}
	setup, eval = cmd[:at], cmd[at:]
	rest := eval[len("eval "):]
	var b strings.Builder
	for rest != "" && rest[0] != ' ' {
		if strings.IndexByte("\t\n;|&<>(){}$`*?[#~", rest[0]) >= 0 {
			return "", "", "", false // not a plain word
		}
		text, n := shellChar(rest)
		b.WriteString(text)
		rest = rest[n:]
	}
	return setup, eval, b.String(), rest == "" || rest == " < /dev/null"
}

// shellChar reads one character of a shell command, or one quoted part: its
// text, and how long it is as written (0: the quote does not end).
func shellChar(s string) (text string, n int) {
	switch s[0] {
	case '\'':
		if i := strings.IndexByte(s[1:], '\''); i >= 0 {
			return s[1 : 1+i], i + 2
		}
		return "", 0
	case '\\':
		if len(s) < 2 {
			return "", 0
		}
		return s[1:2], 2
	case '"':
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			switch {
			case s[i] == '"':
				return b.String(), i + 1
			case s[i] == '\\' && i+1 < len(s) && strings.IndexByte("$`\"\\\n", s[i+1]) >= 0:
				i++
			}
			b.WriteByte(s[i])
		}
		return "", 0
	}
	return s[:1], 1
}

func unquote(s string) string {
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return s[1 : len(s)-1]
	}
	return s
}
