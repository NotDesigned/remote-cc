package client

import (
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"remote-cc/internal/remote"
)

func TestWithSystemPrompt(t *testing.T) {
	got, ok := withSystemPrompt([]string{"-p", "hi"}, "P")
	if !ok || !reflect.DeepEqual(got, []string{"--append-system-prompt", "P", "-p", "hi"}) {
		t.Fatalf("%q", got)
	}
	got, _ = withSystemPrompt([]string{"--print", "--output-format", "json", "hi"}, "P")
	if !reflect.DeepEqual(got, []string{"--append-system-prompt", "P", "--print", "--output-format", "json", "hi"}) {
		t.Fatalf("--print: %q", got)
	}
	// Claude Code keeps only the last --append-system-prompt: one in all.
	got, _ = withSystemPrompt([]string{"--append-system-prompt", "U", "-c"}, "P")
	if !reflect.DeepEqual(got, []string{"--append-system-prompt", "P\n\nU", "-c"}) {
		t.Fatalf("merge: %q", got)
	}
	got, _ = withSystemPrompt([]string{"-p", "--append-system-prompt", "U1", "--append-system-prompt=U2", "q"}, "P")
	if !reflect.DeepEqual(got, []string{"--append-system-prompt", "P\n\nU1\n\nU2", "-p", "q"}) {
		t.Fatalf("merge two: %q", got)
	}
	got, _ = withSystemPrompt([]string{"--append-system-prompt=U"}, "P")
	if !reflect.DeepEqual(got, []string{"--append-system-prompt", "P\n\nU"}) {
		t.Fatalf("merge=: %q", got)
	}
	got, _ = withSystemPrompt([]string{"-p", "--", "--append-system-prompt"}, "P")
	if !reflect.DeepEqual(got, []string{"--append-system-prompt", "P", "-p", "--", "--append-system-prompt"}) {
		t.Fatalf("after --: %q", got)
	}
	// A prompt as the first argument is not a subcommand.
	got, ok = withSystemPrompt([]string{"fix the build", "--model", "opus"}, "P")
	if !ok || !reflect.DeepEqual(got, []string{"--append-system-prompt", "P", "fix the build", "--model", "opus"}) {
		t.Fatalf("prompt first: %q", got)
	}
	for _, args := range [][]string{{"remote-control"}, {"mcp", "list"}, {"auth", "status"}, {"plugin", "install", "x"},
		{"--append-system-prompt-file", "f"}, {"-p", "--append-system-prompt-file=f", "hi"}} {
		if got, ok := withSystemPrompt(args, "P"); ok || !reflect.DeepEqual(got, args) {
			t.Fatalf("should be untouched: %q", got)
		}
	}
	if got, _ := withSystemPrompt(nil, "P"); !reflect.DeepEqual(got, []string{"--append-system-prompt", "P"}) {
		t.Fatalf("empty: %q", got)
	}
}

func info() promptInfo {
	return promptInfo{GOOS: "darwin", Arch: "arm64", OS: "macOS 15.1", Host: "mbp", Shell: "/bin/zsh", LocalHome: "/Users/me",
		Dir: "/Users/me/proj", ConfigDir: "/root/.local/share/rcc/accounts/mbp-1", ServerHome: "/root", HomeShadowed: true}
}

func TestSystemPromptMentionsEssentials(t *testing.T) {
	p := systemPrompt(info())
	for _, w := range []string{
		"remote-cc session", "Linux server",
		"Bash commands, hooks, the statusLine command, `!` commands and MCP servers that run as a command (stdio) run on the user's computer: macOS 15.1 (arm64)",
		`hostname "mbp"`, "shell /bin/zsh",
		"/Users/me/proj is the user's project directory", "Outside it, file tools act on the server's files",
		"read from /root/.local/share/rcc/accounts/mbp-1 on the server",
		"in this session ~/.claude on the server is the same directory",
		"computer's own /Users/me/.claude is not read",
		"must be a path on that computer",
		`"base directory") are on the server too: open them with Read`,
	} {
		if !strings.Contains(p, w) {
			t.Errorf("prompt lacks %q:\n%s", w, p)
		}
	}
	if strings.Contains(p, "Git Bash") {
		t.Error("Git Bash on macOS")
	}
	if n := strings.Count(p, "\n- "); n != 5 {
		t.Errorf("%d bullets, want 5 (short):\n%s", n, p)
	}
}

func TestSystemPromptVariants(t *testing.T) {
	win := info()
	win.GOOS, win.Arch, win.OS, win.Shell = "windows", "amd64", "Microsoft Windows [Version 10.0.22631]", `C:\Program Files\Git\bin\bash.exe`
	win.LocalHome, win.Dir = `C:\Users\Jane Doe`, "/c/Users/Jane Doe/my proj"
	p := systemPrompt(win)
	for _, w := range []string{"Microsoft Windows [Version 10.0.22631] (amd64)", `shell Git Bash (C:\Program Files\Git\bin\bash.exe)`,
		`C:\Users\Jane Doe\.claude is not read`, "/c/Users/Jane Doe/my proj is the user's project directory", "/c/Users/me is C:\\Users\\me"} {
		if !strings.Contains(p, w) {
			t.Errorf("windows prompt lacks %q:\n%s", w, p)
		}
	}

	lin := info()
	lin.GOOS, lin.OS, lin.Shell, lin.LocalHome = "linux", "Linux, Ubuntu 24.04 LTS", "/usr/bin/bash", "/home/me"
	lin.ConfigDir, lin.HomeShadowed = "/root/.claude", false // the default account
	p = systemPrompt(lin)
	for _, w := range []string{"Linux, Ubuntu 24.04 LTS", "read from /root/.claude on the server (~/.claude there)", "own /home/me/.claude is not read"} {
		if !strings.Contains(p, w) {
			t.Errorf("linux prompt lacks %q:\n%s", w, p)
		}
	}

	unshadowed := info()
	unshadowed.HomeShadowed = false
	if p := systemPrompt(unshadowed); !strings.Contains(p, "the server's ~/.claude is a different directory and is not read") {
		t.Errorf("unshadowed:\n%s", p)
	}
	if a, b := systemPrompt(info()), systemPrompt(info()); a != b {
		t.Error("the prompt must be the same every time (prompt cache)")
	}
}

// The prompt reaches claude as one argument, whatever its paths contain.
func TestSystemPromptSurvivesLaunchQuoting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh")
	}
	p := info()
	p.Dir, p.Host, p.LocalHome = `/Users/me/it's "my" proj $HOME`, "o'brien", `/Users/a b`
	args, _ := withSystemPrompt([]string{"-p", "it's", "--append-system-prompt", "user's $x"}, systemPrompt(p))
	out, err := exec.Command("sh", "-c", remote.SetArgs(args)+`printf '%s\0' "$@"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if !reflect.DeepEqual(got, args) {
		t.Fatalf("quoting changed the arguments:\n%q\n%q", got, args)
	}
	if !strings.Contains(got[1], `/Users/me/it's "my" proj $HOME is the user's project directory`) || !strings.HasSuffix(got[1], "\n\nuser's $x") {
		t.Fatalf("prompt argument: %q", got[1])
	}
}

func TestShadowHome(t *testing.T) {
	f := func(kv ...string) map[string]string {
		m := map[string]string{"home": "/root", "home_claude": "dir", "claude": "/usr/local/bin/claude"}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	acct := "/root/.local/share/rcc/accounts/m-1"
	for _, c := range []struct {
		name       string
		facts      map[string]string
		acct, ccfg string
		want       string
	}{
		{"named account", f(), acct, acct, "/root/.claude"},
		{"missing ~/.claude", f("home_claude", "none"), acct, acct, "/root/.claude"},
		{"default account", f(), "", "/root/.claude", ""},
		{"config dir is ~/.claude", f(), "/root/.claude", "/root/.claude", ""},
		{"config dir inside ~/.claude", f(), "/root/.claude/a", "/root/.claude/a", ""},
		{"config dir around ~/.claude", f(), "/root", "/root", ""},
		{"~/.claude is a symlink", f("home_claude", "link"), acct, acct, ""},
		{"~/.claude is a file", f("home_claude", "other"), acct, acct, ""},
		{"old probe (no fact)", f("home_claude", ""), acct, acct, ""},
		{"claude under ~/.claude", f("claude", "/root/.claude/local/claude"), acct, acct, ""},
		{"no home", f("home", ""), acct, acct, ""},
		{"/home/u", f("home", "/home/u/"), "/home/u/.local/share/rcc/accounts/x", "/home/u/.local/share/rcc/accounts/x", "/home/u/.claude"},
	} {
		if got := shadowHome(c.facts, c.acct, c.ccfg); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
