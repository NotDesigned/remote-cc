// Package cli is rcc's command line.
//
// Every command is one entry in the table built by commandTable: its name,
// synopsis, the options it takes, how many positional arguments, and the
// function that runs it. Dispatch, option parsing, per-command usage and the
// help listing all come from that table, so a command is added (or changed)
// in one place. The command files are grouped by audience: session.go (a
// Claude Code session, doctor and the account commands), local.go (this
// machine: host list, device …, version, update, serve, shim), rcb.go
// (remote-claude-browser), server.go (admin).
package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"remote-cc/internal/procjob"
	"remote-cc/internal/rcb"
	"remote-cc/internal/remote"
	"remote-cc/internal/shimcmd"
	"remote-cc/internal/update"
)

// command is one entry of the command table.
type command struct {
	name    string // "server user add"; "" is the session
	args    string // what follows the name, without the options
	summary string // what it does, for the listing
	group   string // heading in the help listing; "" = hidden
	help    []def  // what args and the like mean
	opts    []option
	env     []def  // variables it reads
	ssh     bool   // takes ssh options (sshOptions)
	nargs   [2]int // positional arguments: min, max (-1: any)
	noJob   bool   // does not tie child processes to rcc (shim, version, help)
	raw     bool   // arguments are not rcc's to parse: all of them are positional
	run     func(*invocation) int
}

// option is one of a command's options.
type option struct {
	name string
	arg  string // its value's name; "" takes none
	help string
	many bool // may be given again: all values count
}

// def is a word of the help and what it means.
type def struct{ name, text string }

var commands []*command

// renamed is the commands' names before the noun-verb layout. They are not accepted any more
// (a session would take them for a HOST): rcc says the new name instead.
var renamed = map[string]string{
	"setup-server": "server setup", "update-server": "server update", "remove-server": "server remove", "servers": "server list",
	"login": "account login", "logout": "account logout", "status": "account status", "setup-token": "account setup-token",
	"token": "account token", "accounts": "account list",
	"join": "device join", "user": "server user",
}

func init() { commands = commandTable() }

// commandTable is every command, in help order. The session (no name) comes
// first.
func commandTable() []*command {
	const (
		gSession = "Claude Code in your container (HOST), working on a directory here"
		gLocal   = "your container (HOST) and this computer"
		gRCB     = "remote-claude-browser: Claude Code as one of its browser profiles"
		gServer  = "administration (SERVER: the Docker host, as root or with sudo)"
		gDebug   = "debugging"
	)
	var (
		host    = def{"HOST", "your container: a name from host list (server setup and device join add them)"}
		noHost  = def{"HOST", "your container: a name from host list; default: the one set for this directory\n(host use, rcb use), or with --rcb the only one"}
		dir     = def{"DIR", "the project directory here (default: this one)"}
		profile = def{"PROFILE", "a number from rcb profiles, or an ID, name or email, or any part that only one has"}
		server  = def{"SERVER", "the Docker host, over ssh as root or a sudo user (e.g. root@myserver)"}
		user    = def{"NAME", "the user"}
		require = def{"on", "sessions need --rcb: without it they have no network (needs server egress)"}

		account    = option{name: "--account", arg: "NAME", help: "the Claude account (default: this computer's own; \"default\": the container's)"}
		rcb        = option{name: "--rcb", arg: "PROFILE", help: "run as this browser profile: its Claude account, through its proxy node"}
		claude     = option{name: "--claude", arg: "PATH", help: "claude in the container (default: found there)"}
		alias      = option{name: "--alias", arg: "NAME", help: "the HOST name for it here (default: <server>-cc)"}
		userAlias  = option{name: "--alias", arg: "NAME", help: "the HOST name on the user's computer (default: <server>-cc)"}
		key        = option{name: "--key", arg: "FILE.pub", help: "a public key that may connect (may be repeated)", many: true}
		bind       = option{name: "--bind", arg: "ADDR", help: "the address the gateway listens on (default, on a new server: all)"}
		port       = option{name: "--port", arg: "PORT", help: "the gateway's port (default, on a new server: 2222)"}
		docker     = option{name: "--install-docker", help: "install Docker if it is missing"}
		force      = option{name: "--force", help: "even if sessions are running: they end"}
		installDir = option{name: "--install-dir", arg: "DIR", help: "where it is installed there (default: /opt/remote-cc)"}
		data       = option{name: "--data", arg: "DIR", help: "where it keeps its data (default, on a new server: /var/lib/remote-cc)"}
		image      = option{name: "--image", arg: "IMAGE", help: "the container image (default: the published one)"}
		publicHost = option{name: "--public-host", arg: "NAME", help: "the address users connect to; setup and init tell the server (default: SERVER's)"}
		instance   = option{name: "--name", arg: "INSTANCE", help: "tells servers on one host apart (default, on a new server: remote-cc)"}
		accountEnv = def{"RCC_ACCOUNT=NAME", "the default --account (not with --rcb)"}
		repoEnv    = def{"RCC_REPO=OWNER/NAME", "releases from a fork"}
	)
	accountCmd := func(action, summary string, own ...option) *command {
		return &command{name: "account " + action, args: "[HOST]", group: gLocal, ssh: true, summary: summary,
			help: []def{noHost, profile}, opts: append([]option{account, rcb, claude}, own...), env: []def{accountEnv},
			nargs: [2]int{0, 1}, run: runAccount(action)}
	}
	return []*command{
		{args: "[HOST [DIR]] [-- CLAUDE-ARGS...]", group: gSession, ssh: true, summary: "start Claude Code on DIR",
			help: []def{noHost, dir, {"CLAUDE-ARGS", "go to claude"}, profile},
			opts: []option{account,
				{name: "--profile", arg: "NAME", help: "the history (default: this computer's own; \"none\": the account's)"},
				rcb, claude,
				{name: "--no-prompt", help: "do not tell Claude where its tools run"},
				{name: "--no-is-sandbox", help: "do not set IS_SANDBOX=1 for claude, which runs as root"},
				{name: "--remote-git", help: "run Claude Code's own git calls in the container"}},
			env:   []def{accountEnv, {"RCC_PROMPT=0", "same as --no-prompt"}, {"RCC_SHELL=PATH", "the bash that runs commands here"}},
			nargs: [2]int{0, 2}, run: runSession},
		{name: "doctor", args: "[HOST [DIR]]", group: gSession, ssh: true, summary: "show where things run; check hooks and statusLine",
			help: []def{noHost, {"DIR", "the project whose .claude/settings*.json are checked too (default: this directory)"}, profile},
			opts: []option{account, rcb, claude}, env: []def{accountEnv}, nargs: [2]int{0, 2}, run: runDoctor},

		{name: "host list", group: gLocal, summary: "list the HOSTs on this computer", run: runHostList},
		{name: "host use", args: "HOST | --clear", group: gLocal, summary: "set the HOST for this directory",
			help: []def{host},
			opts: []option{{name: "--account", arg: "NAME", help: "the Claude account for sessions here"},
				{name: "--profile", arg: "NAME", help: "the history for sessions here"},
				{name: "--clear", help: "forget what host use or rcb use set for this directory"}},
			nargs: [2]int{0, 1}, run: runHostUse},
		{name: "claude install", group: gLocal, summary: "install a claude for SDKs, editors and scripts",
			help: []def{{"claude", standInMarker + ": in a directory set with host use or rcb use,\nit runs Claude Code in that container; elsewhere the local claude"}},
			opts: []option{{name: "--dir", arg: "DIR", help: "where to put it (default: rcc/bin in your data directory)"},
				{name: "--force", help: "replace a claude in DIR that is not remote-cc"}},
			env: []def{{"RCC_HOST=HOST", "use HOST in every directory (\"local\": the local claude)"},
				{"RCC_RCB=PROFILE", "like --rcb"}, {"RCC_ACCOUNT=NAME", "like --account"}, {"RCC_PROFILE=NAME", "like --profile"},
				{"RCC_PROMPT=0", "like --no-prompt"}, {"RCC_VERBOSE=1", "like -v"},
				{"RCC_FORWARD_AUTH=1", "pass on ANTHROPIC_API_KEY, ANTHROPIC_BASE_URL and the like (not with RCC_RCB)"},
				{"RCC_HISTORY_MIRROR=1", "copy the conversation's transcript to ~/.claude here afterwards"},
				{"RCC_REAL_CLAUDE=PATH", "the local claude"}},
			run: runClaudeInstall},
		accountCmd("login", "sign in to Claude"),
		accountCmd("logout", "sign out"),
		accountCmd("status", "show the account's login state"),
		accountCmd("setup-token", "create a long-lived token"),
		accountCmd("token", "store that token for the account", option{name: "--clear", help: "remove the stored token"}),
		{name: "account list", args: "HOST", group: gLocal, ssh: true, summary: "list the accounts and their login state",
			help: []def{host}, opts: []option{claude}, nargs: [2]int{1, 1}, run: runAccount("accounts")},
		{name: "device join", args: "INVITE", group: gLocal, summary: "connect this computer with an invite",
			help: []def{{"INVITE", "from device invite, or from the server's admin"}},
			opts: []option{{name: "--alias", arg: "NAME", help: "the HOST name for it here (default: the invite's)"}}, nargs: [2]int{1, 1}, run: runJoin},
		{name: "device invite", args: "HOST", group: gLocal, summary: "invite another computer of yours", help: []def{host},
			opts: []option{{name: "--ttl", arg: "TIME", help: "how long the invite is valid (default: 24h; at most 168h)"}}, nargs: [2]int{1, 1}, run: runDeviceInvite},
		{name: "device list", args: "HOST", group: gLocal, summary: "list your devices and open invites", help: []def{host},
			nargs: [2]int{1, 1}, run: runDeviceList},
		{name: "device remove", args: "HOST DEVICE", group: gLocal, summary: "remove a device or an invite",
			help: []def{host, {"DEVICE", "its name or fingerprint in device list"}},
			opts: []option{{name: "--force", help: "even if it is this computer"}}, nargs: [2]int{2, 2}, run: runDeviceRemove},
		{name: "update", group: gLocal, summary: "update this program",
			opts: []option{{name: "--check", help: "only show the versions"}, {name: "--force", help: "install it even if it is not newer"},
				{name: "--version", arg: "VERSION", help: "this release instead of the latest"}},
			env: []def{repoEnv}, run: runUpdate},
		{name: "version", group: gLocal, summary: "show this program's version",
			opts: []option{{name: "--check", help: "and the latest release"}}, env: []def{repoEnv}, noJob: true, run: runVersion},

		{name: "rcb login", args: "URL", group: gRCB, summary: "link this computer to it",
			help: []def{{"URL", "its address; approve this computer there"}},
			env:  []def{{"RCC_RCB_TOKEN=TOKEN", "use this client token instead of asking for approval"}}, nargs: [2]int{1, 1}, run: runRCBLogin},
		{name: "rcb profiles", group: gRCB, summary: "list your browser profiles", run: runRCBProfiles},
		{name: "rcb use", args: "[PROFILE [HOST]]", group: gRCB, summary: "set the profile for this directory",
			help: []def{{"PROFILE", profile.text + "\n(default: asks)"}, host}, nargs: [2]int{0, 2}, run: runRCBUse},
		{name: "rcb logout", group: gRCB, summary: "remove the link", run: runRCBLogout},

		{name: "server setup", args: "SERVER", group: gServer, ssh: true, summary: "install a server, with you as its first user",
			help: []def{server}, opts: []option{{name: "--user", arg: "NAME", help: "your user name on it (default, on a new server: owner)"}, alias, key, port, bind, docker, installDir, data, image, publicHost, instance},
			nargs: [2]int{1, 1}, run: runSetupServer},
		{name: "server update", args: "SERVER | --all", group: gServer, ssh: true, summary: "update a server to the current image",
			help: []def{server}, opts: []option{{name: "--all", help: "every server in server list"}, force, installDir, {name: "--image", arg: "IMAGE", help: "the container image (default: the one it uses)"}}, nargs: [2]int{0, 1}, run: runUpdateServer},
		{name: "server list", group: gServer, summary: "list the servers you administer from here",
			opts: []option{{name: "--forget", arg: "SERVER", help: "drop SERVER from the list"},
				{name: "--install-dir", arg: "DIR", help: "with --forget: only the one installed there"}}, run: runServers},
		{name: "server remove", args: "SERVER", group: gServer, ssh: true, summary: "remove a server's containers",
			help: []def{server}, opts: []option{{name: "--purge", help: "and its data"}, installDir, publicHost}, nargs: [2]int{1, 1}, run: runRemoveServer},
		{name: "server init", args: "SERVER", group: gServer, ssh: true, summary: "install a server without users",
			help: []def{server}, opts: []option{port, bind, docker, installDir, data, image, publicHost, instance}, nargs: [2]int{1, 1}, run: runServerInit},
		{name: "server migrate", args: "--user NAME SERVER", group: gServer, ssh: true, summary: "convert a single-container server (0.3, 0.4)",
			help: []def{server}, opts: []option{{name: "--user", arg: "NAME", help: "the name its owner gets"}, alias, force, installDir, image, publicHost, instance}, nargs: [2]int{1, 1}, run: runServerMigrate},
		{name: "server egress", args: "--rcb URL SERVER", group: gServer, ssh: true, summary: "install the egress host for --rcb sessions",
			help: []def{server}, opts: []option{{name: "--rcb", arg: "URL", help: "your remote-claude-browser; one of its administrators approves"}, installDir, image, publicHost, instance},
			env: []def{{"RCC_EGRESS_TOKEN=TOKEN", "use this host token instead of asking for approval"}}, nargs: [2]int{1, 1}, run: runServerEgress},
		{name: "server require-exit", args: "SERVER on|off", group: gServer, ssh: true, summary: "make every session use an exit (--rcb), or not",
			help: []def{server, require, {"off", "sessions without --rcb use the server's own network (the default)"}},
			opts: []option{installDir}, nargs: [2]int{2, 2}, run: runRequireExit},
		{name: "server require-version", args: "SERVER VERSION|off", group: gServer, ssh: true, summary: "set the oldest remote-cc that may start sessions",
			help: []def{server, {"VERSION", "like " + firstVersionTold + ", the lowest possible: older ones do not say their version"}, {"off", "any (the default)"}},
			opts: []option{installDir}, nargs: [2]int{2, 2}, run: runRequireVersion},
		{name: "server user add", args: "SERVER NAME", group: gServer, ssh: true, summary: "add a user, and print an invite unless --key is given",
			help: []def{server, user}, opts: []option{key, userAlias, installDir, publicHost}, nargs: [2]int{2, 2}, run: runUserAdd},
		{name: "server user invite", args: "SERVER NAME", group: gServer, ssh: true, summary: "print a new invite for a user",
			help: []def{server, user}, opts: []option{{name: "--ttl", arg: "TIME", help: "how long it is valid (default: 168h; at most 720h)"}, userAlias, installDir, publicHost},
			nargs: [2]int{2, 2}, run: runUserInvite},
		{name: "server user list", args: "SERVER", group: gServer, ssh: true, summary: "list the users",
			help: []def{server}, opts: []option{installDir}, nargs: [2]int{1, 1}, run: runUserList},
		{name: "server user config", args: "SERVER NAME", group: gServer, ssh: true, summary: "print a user's ssh config",
			help: []def{server, user}, opts: []option{userAlias, installDir, publicHost}, nargs: [2]int{2, 2}, run: runUserConfig},
		{name: "server user rebuild", args: "SERVER NAME", group: gServer, ssh: true, summary: "recreate a user's container (data and logins are kept)",
			help: []def{server, user}, opts: []option{force, installDir}, nargs: [2]int{2, 2}, run: runUserRebuild},
		{name: "server user require-exit", args: "SERVER NAME on|off|default", group: gServer, ssh: true, summary: "the same for one user, whatever the server's setting",
			help: []def{server, user, require, {"off", "sessions without --rcb use the server's own network"}, {"default", "what server require-exit says"}},
			opts: []option{installDir}, nargs: [2]int{3, 3}, run: runUserRequireExit},
		{name: "server user remove", args: "SERVER NAME", group: gServer, ssh: true, summary: "remove a user",
			help: []def{server, user}, opts: []option{{name: "--purge", help: "and their data"}, force, installDir}, nargs: [2]int{2, 2}, run: runUserRemove},

		{name: "serve", group: gDebug, summary: "run only the command agent",
			opts: []option{{name: "--listen", arg: "ADDR", help: "where it listens (default: a free port on 127.0.0.1)"},
				{name: "--token", arg: "TOKEN", help: "what clients must present (default: random)"},
				{name: "--shell", arg: "PATH", help: "the bash that runs commands (default: RCC_SHELL, else found)"},
				{name: "-q", help: "do not log commands"}}, run: runServe},
		{name: "shim", args: "COMMAND", nargs: [2]int{0, -1}, noJob: true, raw: true,
			run: func(in *invocation) int { return shimcmd.Main(append([]string{"rcc-shim"}, in.pos...)) }},
		{name: "help", args: "[COMMAND]", nargs: [2]int{0, -1}, noJob: true, run: runHelp},
	}
}

// lookup finds the command args start with: the longest name that matches
// whole words. noun is set when args start with a command group ("server",
// "server user", …) but name none of its commands: the longest such group.
func lookup(args []string) (c *command, rest []string, noun string) {
	for _, n := range []int{3, 2, 1} {
		if len(args) < n {
			continue
		}
		words := strings.Join(args[:n], " ")
		for _, c := range commands {
			if c.name == words {
				return c, args[n:], ""
			}
		}
	}
	for n := min(2, len(args)); n > 0; n-- {
		if w := strings.Join(args[:n], " "); isNoun(w) {
			return nil, nil, w
		}
	}
	return nil, nil, ""
}

func isNoun(w string) bool {
	for _, c := range commands {
		if strings.HasPrefix(c.name, w+" ") {
			return true
		}
	}
	return false
}

// Main runs rcc with os.Args-style arguments and returns the exit code.
func Main(args []string, version string) int {
	prog := strings.TrimSuffix(filepath.Base(args[0]), ".exe")
	switch prog {
	case "rcc-shim", "git", "rg": // a development build uploaded as the shim (bin/git, rg/rg too)
		return shimcmd.Main(args)
	case "claude": // claude install's link or copy
		return asClaude(args[1:], version)
	}
	remote.Prog = prog
	args = args[1:]
	if len(args) == 0 {
		// In a directory set up with `rcb use`, a bare command starts the session.
		if cwd, err := os.Getwd(); err != nil || !rcbDirectory(cwd) {
			usage(os.Stderr)
			return 2
		}
	}
	if len(args) > 0 && args[0] == "--version" {
		args[0] = "version"
	}
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		args = []string{"help"}
	}
	if len(args) > 0 && renamed[args[0]] != "" {
		old, now := args[0], renamed[args[0]]
		if isNoun(now) && len(args) > 1 { // user add → server user add
			old, now = old+" "+args[1], now+" "+args[1]
		}
		fmt.Fprintf(os.Stderr, "rcc: %s is now: %s %s (see: %[2]s help %[3]s)\n", old, remote.Prog, now)
		return 2
	}
	c, rest, noun := lookup(args)
	if noun != "" {
		groupUsage(os.Stderr, noun)
		return 2
	}
	if c == nil { // anything else is a session: rcc [options] HOST [DIR]
		c, rest = commands[0], args
	}
	return dispatch(c, rest, version)
}

func rcbDirectory(dir string) bool { _, _, ok := rcb.Lookup(dir); return ok }

func dispatch(c *command, args []string, version string) int {
	update.CleanupOld()
	if !c.noJob {
		// Whatever rcc starts on this machine (commands, ssh) ends with it.
		if err := procjob.KillOnExit(); err != nil {
			fmt.Fprintln(os.Stderr, "rcc: warning: child processes may outlive rcc:", err)
		}
	}
	in, err := &invocation{cmd: c, pos: args}, error(nil)
	if !c.raw {
		in, err = parse(c, args)
	}
	if err == errHelp {
		commandHelp(os.Stdout, c)
		return 0
	}
	if err == nil && (len(in.pos) < c.nargs[0] || (c.nargs[1] >= 0 && len(in.pos) > c.nargs[1])) {
		switch {
		case len(in.pos) < c.nargs[0]:
			err = errors.New("an argument is missing")
		case c.name == "":
			err = fmt.Errorf("too many arguments (%q is not a command: %s help)", in.pos[0], remote.Prog)
		default:
			err = fmt.Errorf("unexpected argument %q", in.pos[c.nargs[1]])
		}
	}
	if err != nil {
		return usageError(c, err)
	}
	in.version = version
	return c.run(in)
}

// usageError reports a bad command line, with the command's synopsis.
func usageError(c *command, err error) int {
	fmt.Fprintf(os.Stderr, "rcc: %v\n%s\n", err, c.usageLine())
	if c.name != "help" {
		fmt.Fprintf(os.Stderr, "(more: %s)\n", strings.TrimSpace(remote.Prog+" help "+c.name))
	}
	return 2
}

// badUsage marks a run function's error as a bad command line (exit 2,
// with the synopsis) rather than a failure.
type badUsage struct{ error }

// runErr is the exit code for a run function's err: 0 for nil, 2 with the
// synopsis for a badUsage, else 1.
func runErr(in *invocation, err error) int {
	var bad badUsage
	if errors.As(err, &bad) {
		return usageError(in.cmd, bad.error)
	}
	return fail(err)
}

// CommandNames is every command's name ("server user add", "help", …), for
// checks that compare the documentation with the command table.
func CommandNames() []string {
	var ns []string
	for _, c := range commands {
		if c.name != "" {
			ns = append(ns, c.name)
		}
	}
	sort.Strings(ns)
	return ns
}

func fail(err error) int {
	if err != nil {
		fmt.Fprintln(os.Stderr, "rcc:", err)
		return 1
	}
	return 0
}

func code(c int, err error) int {
	if err != nil {
		fmt.Fprintln(os.Stderr, "rcc:", err)
		if c == 0 {
			c = 1
		}
	}
	return c
}
