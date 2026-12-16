package cli

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/term"

	"remote-cc/internal/client"
	"remote-cc/internal/rcb"
	"remote-cc/internal/sshconf"
)

// runSession: rcc [options] HOST [DIR] [-- CLAUDE-ARGS...].
func runSession(in *invocation) int {
	c := client.Config{ClaudePath: in.s("--claude"), Profile: in.s("--profile"), Account: in.s("--account"),
		NoPrompt: in.b("--no-prompt") || os.Getenv("RCC_PROMPT") == "0", NoIsSandbox: in.b("--no-is-sandbox"), RemoteGit: in.b("--remote-git")}
	pos, err := sessionTarget(in, &c)
	if err != nil {
		return runErr(in, err)
	}
	c.ClaudeArgs, c.Dir = in.after, "."
	if len(pos) == 2 {
		c.Dir = pos[1]
	}
	return code(client.Run(c))
}

// runDoctor: rcc doctor [--account NAME | --rcb PROFILE] HOST [DIR].
func runDoctor(in *invocation) int {
	c := client.Config{Account: in.s("--account"), ClaudePath: in.s("--claude"), Dir: "."}
	pos, err := sessionTarget(in, &c)
	if err != nil {
		return runErr(in, err)
	}
	if len(pos) == 2 {
		c.Dir = pos[1]
	}
	return code(client.Doctor(c, os.Stdout))
}

// runAccount is an account command: client.Account's action login, logout,
// status, setup-token, token or accounts.
func runAccount(action string) func(*invocation) int {
	return func(in *invocation) int { return account(in, action) }
}

func account(in *invocation, action string) int {
	c := client.Config{Account: in.s("--account"), ClaudePath: in.s("--claude")}
	// Only --rcb or a directory set up with rcb use supplies HOST; an
	// --account alone does not.
	if len(in.pos) == 0 && in.s("--rcb") == "" && c.Account != "" {
		return usageError(in.cmd, errors.New("HOST missing"))
	}
	if _, err := sessionTarget(in, &c); err != nil {
		return runErr(in, err)
	}
	after := in.after
	// `token HOST -- --clear` is the old spelling of --clear.
	if action == "token" && (in.b("--clear") || (len(after) > 0 && after[0] == "--clear")) {
		action = "token-clear"
	}
	return code(client.Account(c, action, after))
}

// sessionTarget settles what a session, doctor or account command connects
// to and as whom: HOST, or without one the profile and server remembered
// for this directory (or the only server here); --rcb's profile; and the
// Claude account. It returns the positional arguments with HOST filled in.
// A missing default is bad usage; the rest are failures.
func sessionTarget(in *invocation, c *client.Config) ([]string, error) {
	sel, pos := in.s("--rcb"), in.pos
	if len(pos) == 0 {
		u, err := rcbDefaults(sel)
		if err != nil {
			return nil, badUsage{err}
		}
		sel, pos = u.Profile, []string{u.Server}
		if c.Account == "" {
			c.Account = u.Account
		}
		if c.Profile == "" {
			c.Profile = u.History
		}
	}
	if err := withRCB(c, sel); err != nil {
		return nil, err
	}
	c.Target = in.target
	c.Target.Dest = pos[0]
	return pos, nil
}

// withRCB resolves --rcb (if any) into c and settles the Claude account,
// so that a conflict fails before a grant is fetched or ssh runs.
func withRCB(c *client.Config, sel string) (err error) {
	if c.RCB, c.RCBLink, err = rcbProfile(sel); err != nil {
		return err
	}
	return c.PinAccount()
}

// rcbProfile resolves --rcb against the linked remote-claude-browser.
func rcbProfile(sel string) (*rcb.Profile, *rcb.Link, error) {
	if sel == "" {
		return nil, nil, nil
	}
	ps, l, err := linkedProfiles()
	if err != nil {
		return nil, nil, err
	}
	p, err := chooseProfile(ps, sel)
	if err != nil {
		return nil, nil, err
	}
	if err := p.Usable(); err != nil {
		return nil, nil, err
	}
	exit := "exit not checked yet"
	if p.Exit != nil {
		exit = "exit " + p.Exit.IP
		if p.Exit.TimeZone != "" {
			exit += ", " + p.Exit.TimeZone
		}
	}
	fmt.Fprintf(os.Stderr, "rcc: profile %s → node %s (%s)\n", p.Label(), p.Node.Name, exit)
	return &p, &l, nil
}

// chooseProfile is rcb.Find, asking which one when a name fits several.
func chooseProfile(ps []rcb.Profile, sel string) (rcb.Profile, error) {
	p, err := rcb.Find(ps, sel)
	var amb *rcb.AmbiguousError
	if !errors.As(err, &amb) || !term.IsTerminal(int(os.Stdin.Fd())) {
		return p, err
	}
	fmt.Fprintf(os.Stderr, "%q fits several profiles:\n", sel)
	return pickProfile(amb.Candidates)
}

// pickProfile asks which of ps to use (a terminal is needed).
func pickProfile(ps []rcb.Profile) (rcb.Profile, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return rcb.Profile{}, errors.New("which profile? name one (see: rcb profiles)")
	}
	for i, c := range ps {
		node := "no node"
		if c.Node != nil {
			node = c.Node.Name
		}
		fmt.Fprintf(os.Stderr, "  %d) %s  %s  [%s]\n", i+1, c.ID, c.Label(), node)
	}
	fmt.Fprint(os.Stderr, "which one? ")
	var answer string
	fmt.Scanln(&answer)
	n, err := strconv.Atoi(strings.TrimSpace(answer))
	if err != nil || n < 1 || n > len(ps) {
		return rcb.Profile{}, errors.New("no profile chosen")
	}
	return ps[n-1], nil
}

// rcbDefaults fills in what a command left out: what was remembered for
// this directory (a profile and server with rcb use, a server, account and
// history profile with host use); with a profile (sel), its server, else
// the only remote-cc server here.
func rcbDefaults(sel string) (rcb.Use, error) {
	cwd, _ := os.Getwd()
	u, dir, ok := rcb.Lookup(cwd)
	if sel == "" {
		if !ok {
			return u, errors.New("no HOST given, and none is set for this directory (host use HOST, or rcb use PROFILE)")
		}
		if u.Profile != "" {
			fmt.Fprintf(os.Stderr, "rcc: using profile %s on %s (set for %s)\n", u.Profile, u.Server, dir)
		} else {
			fmt.Fprintf(os.Stderr, "rcc: using %s (set for %s)\n", u.Server, dir)
		}
		return u, nil
	}
	if ok && u.Server != "" {
		return rcb.Use{Profile: sel, Server: u.Server}, nil
	}
	switch servers := sshconf.Aliases(); len(servers) {
	case 1:
		return rcb.Use{Profile: sel, Server: servers[0]}, nil
	case 0:
		return rcb.Use{}, errors.New("no remote-cc server on this machine yet (device join one first)")
	default:
		return rcb.Use{}, fmt.Errorf("which server? give HOST, one of: %s", strings.Join(servers, ", "))
	}
}
