package client

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// promptInfo is what the appended system prompt states. Everything in it is
// fixed for one machine, project and account, so the prompt cache stays warm.
type promptInfo struct {
	GOOS, Arch string   // the user's computer
	OS         string   // its description, e.g. "macOS 15.1"
	Host       string   // its hostname
	Shell      string   // the shell commands run in there
	LocalHome  string   // its home directory (native form)
	Dir        string   // the project directory, as mounted on the server
	Extra      []string // more of the user's directories mounted there (--add-dir)
	ConfigDir  string   // the server's config dir Claude Code reads (CLAUDE_CONFIG_DIR)
	ServerHome string   // the server's home directory
	// HomeShadowed: the session's ~/.claude on the server shows ConfigDir
	// (the session daemon's mount; see shadowHome).
	HomeShadowed bool
}

// systemPrompt tells Claude where its tools, commands and configuration
// really are. Without it Claude trusts the environment section of its
// prompt, which describes the server, and writes user-level configuration
// to whichever ~/.claude it finds.
func systemPrompt(p promptInfo) string {
	var b strings.Builder
	b.WriteString("# remote-cc\n\n")
	b.WriteString("This is a remote-cc session: Claude Code runs on a Linux server, working on the user's own computer.\n\n")
	fmt.Fprintf(&b, "- Bash commands, hooks, the statusLine command, `!` commands and MCP servers that run as a command (stdio) run on the user's computer: %s (%s), hostname %q, shell %s. "+
		"Use that system's commands and path conventions; the platform and OS in your environment information describe the server. "+
		"Network access from Bash (curl, git, package managers) uses the user's computer and network.\n",
		p.OS, p.Arch, p.Host, shellName(p.GOOS, p.Shell))
	also, it := "", "it"
	if len(p.Extra) > 0 {
		also, it = " together with "+strings.Join(p.Extra, ", "), "them"
	}
	fmt.Fprintf(&b, "- %s is the user's project directory, mounted on the server at the same path%s: Read, Edit, Write, Glob and Grep "+
		"inside %s act on the user's files. Outside %[3]s, file tools act on the server's files; use Bash for other places on the user's computer.\n", p.Dir, also, it)
	fmt.Fprintf(&b, "- User-level configuration (settings.json, CLAUDE.md, skills, agents, commands, output-styles) is read from %s on the server%s. "+
		"Change it there with the file tools, not with Bash: the user's computer's own %s is not read in this session.\n",
		p.ConfigDir, configWhere(p), localClaudeDir(p))
	b.WriteString("- The files of those skills and of plugins (a skill's \"base directory\") are on the server too: open them with Read, not Bash. " +
		"To run a script from there, first copy it into the project with Read and Write.\n")
	b.WriteString("- Hook and statusLine commands run on the user's computer, so a script they name must be a path on that computer " +
		"(for example inside the project), not a path on the server.\n")
	if p.GOOS == "windows" {
		b.WriteString("- The shell is Git Bash on Windows: a path like /c/Users/me is C:\\Users\\me. Windows programs " +
			"(cmd.exe, powershell.exe, any .exe) can be run; Linux system tools such as apt or systemctl are not available. " +
			"Pass Windows-style flags to cmd as `cmd //c ...`.\n")
	}
	return b.String()
}

// configWhere says how the server's ~/.claude relates to the config dir.
func configWhere(p promptInfo) string {
	home := strings.TrimSuffix(p.ServerHome, "/") + "/.claude"
	switch {
	case p.ConfigDir == home:
		return " (~/.claude there)"
	case p.HomeShadowed:
		return " (CLAUDE_CONFIG_DIR; in this session ~/.claude on the server is the same directory)"
	default:
		return " (CLAUDE_CONFIG_DIR; the server's ~/.claude is a different directory and is not read)"
	}
}

func localClaudeDir(p promptInfo) string {
	if p.LocalHome == "" {
		return "~/.claude"
	}
	if p.GOOS == "windows" {
		return strings.TrimSuffix(p.LocalHome, `\`) + `\.claude`
	}
	return strings.TrimSuffix(p.LocalHome, "/") + "/.claude"
}

// localPromptInfo fills in this computer's side of the prompt.
func localPromptInfo(shell string) promptInfo {
	host, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	return promptInfo{GOOS: runtime.GOOS, Arch: runtime.GOARCH, OS: localOS(), Host: host, Shell: shell, LocalHome: home}
}

func localOS() string {
	switch runtime.GOOS {
	case "linux":
		if b, err := os.ReadFile("/etc/os-release"); err == nil {
			for _, l := range strings.Split(string(b), "\n") {
				if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
					return "Linux, " + strings.Trim(v, `"`)
				}
			}
		}
		return "Linux"
	case "darwin":
		if out, err := exec.Command("sw_vers", "-productVersion").Output(); err == nil {
			return "macOS " + strings.TrimSpace(string(out))
		}
		return "macOS"
	case "windows":
		if out, err := exec.Command("cmd", "/c", "ver").Output(); err == nil {
			if v := strings.TrimSpace(string(out)); v != "" {
				return v
			}
		}
		return "Windows"
	}
	return runtime.GOOS
}

func shellName(goos, path string) string {
	if goos == "windows" {
		return "Git Bash (" + path + ")"
	}
	return path
}

// subcommands are claude's commands that are not a session: arguments that
// start with one are left alone. Any other first word is a prompt.
var subcommands = map[string]bool{
	"agents": true, "attach": true, "auth": true, "auto-mode": true, "config": true, "doctor": true, "gateway": true,
	"import": true, "install": true, "kill": true, "logs": true, "mcp": true, "migrate-installer": true, "plugin": true,
	"plugins": true, "purge": true, "remote-control": true, "respawn": true, "rm": true, "setup-token": true, "stop": true,
	"ultrareview": true, "update": true, "upgrade": true,
}

// withSystemPrompt adds our prompt to the claude arguments, with or without
// -p/--print. Claude Code keeps only the last --append-system-prompt, so a
// user-supplied one is merged after ours. With --append-system-prompt-file
// (a file on the server: startScripts adds ours to one from here) or a
// subcommand (remote-control, mcp, …) the arguments are left alone, and the
// session gets the prompt as notes instead (session/mount.sh).
// Everything after "--" is claude's positional arguments, never an option.
func withSystemPrompt(args []string, prompt string) ([]string, bool) {
	if len(args) > 0 && subcommands[args[0]] {
		return args, false
	}
	out := make([]string, 0, len(args)+2)
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			out = append(out, args[i:]...)
			i = len(args)
		case strings.HasPrefix(a, "--append-system-prompt-file"):
			return args, false
		case a == "--append-system-prompt" && i+1 < len(args):
			prompt += "\n\n" + args[i+1]
			i++
		case strings.HasPrefix(a, "--append-system-prompt="):
			prompt += "\n\n" + strings.TrimPrefix(a, "--append-system-prompt=")
		default:
			out = append(out, a)
		}
	}
	return append([]string{"--append-system-prompt", prompt}, out...), true
}
