package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"remote-cc/internal/rcb"
	"remote-cc/internal/remote"
	"remote-cc/internal/table"
)

func runRCBLogin(in *invocation) int {
	u, err := rcb.NormalizeURL(in.pos[0])
	if err != nil {
		return fail(err)
	}
	tok := strings.TrimSpace(os.Getenv("RCC_RCB_TOKEN"))
	if tok == "" {
		name, _ := os.Hostname()
		if tok, err = rcb.Connect(u, "client", name, func(code, link string) {
			fmt.Fprintf(os.Stderr, "rcc: approve this computer in remote-claude-browser (log in there first):\n\n  %s\n\n  connection code: %s\n\nrcc: waiting for approval …\n", link, code)
			openBrowser(link)
		}); err != nil {
			return fail(err)
		}
	}
	if !strings.HasPrefix(tok, "rcck_") {
		return fail(errors.New("RCC_RCB_TOKEN is not a client token (they start with rcck_)"))
	}
	l := rcb.Link{URL: u, Token: tok}
	ps, err := rcb.Profiles(l)
	if err != nil {
		return fail(err)
	}
	if err := rcb.Save(l); err != nil {
		return fail(err)
	}
	fmt.Printf("This computer is linked to %s: %d profile(s).\n", u, len(ps))
	next(def{remote.Prog + " rcb profiles", "list them"},
		def{remote.Prog + " rcb use PROFILE", "use one, in a project directory"})
	return 0
}

// linkedProfiles is the profiles of the linked remote-claude-browser, and
// the link.
func linkedProfiles() ([]rcb.Profile, rcb.Link, error) {
	l, err := rcb.Load()
	if err != nil {
		return nil, l, err
	}
	ps, err := rcb.Profiles(l)
	return ps, l, err
}

func runRCBUse(in *invocation) int {
	ps, _, err := linkedProfiles()
	if err != nil {
		return fail(err)
	}
	var p rcb.Profile
	if len(in.pos) == 0 {
		p, err = pickProfile(ps)
	} else {
		p, err = chooseProfile(ps, in.pos[0])
	}
	if err != nil {
		return fail(err)
	}
	if err := p.Usable(); err != nil {
		return fail(err)
	}
	host := ""
	if len(in.pos) == 2 {
		host = in.pos[1]
	} else {
		u, err := rcbDefaults(p.ID)
		if err != nil {
			return fail(err)
		}
		host = u.Server
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fail(err)
	}
	if err := rcb.Remember(cwd, rcb.Use{Profile: p.ID, Server: host}); err != nil {
		return fail(err)
	}
	fmt.Printf("%s now uses profile %s on %s.\n", cwd, p.Label(), host)
	next(def{remote.Prog + " account login", "sign in to Claude in the profile's browser (once)"},
		def{remote.Prog, "start Claude Code, here and in subdirectories"})
	return 0
}

func runRCBProfiles(*invocation) int {
	ps, _, err := linkedProfiles()
	if err != nil {
		return fail(err)
	}
	if len(ps) == 0 {
		fmt.Println("no profiles yet: create one in remote-claude-browser")
		return 0
	}
	var rows [][]string
	for i, p := range ps {
		node, ip, tz := "", "", ""
		if p.Node != nil {
			node = p.Node.Name
		}
		if p.Exit != nil {
			ip, tz = p.Exit.IP, p.Exit.TimeZone
		}
		email := p.Email
		if p.Unavailable {
			email += " (unavailable)"
		}
		rows = append(rows, []string{strconv.Itoa(i + 1), p.ID, p.Name, email, node, ip, tz})
	}
	table.Print(os.Stdout, []string{"#", "ID", "NAME", "EMAIL", "NODE", "EXIT", "TIME ZONE"}, rows)
	return 0
}

func runRCBLogout(*invocation) int { return fail(rcb.Remove()) }

// openBrowser tries to show link in this machine's browser; failure is fine.
func openBrowser(link string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", link)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", link)
	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return
		}
		cmd = exec.Command("xdg-open", link)
	}
	cmd.Stdout, cmd.Stderr = nil, nil
	if cmd.Start() == nil {
		go cmd.Wait()
	}
}
