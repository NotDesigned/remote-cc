package client

import (
	"errors"
	"fmt"
	"os"

	"remote-cc/internal/netexec"
	"remote-cc/internal/rcb"
)

// startRCB runs fn (the session), through rcbRun with --rcb.
func (s *session) startRCB(fn func(grant string) (int, error)) (int, error) {
	if s.cfg.RCB == nil {
		return fn("")
	}
	return s.rcbRun(fn)
}

type grantResult struct {
	grant string
	err   error
}

// firstGrant gets a profile's first grant in the background: without a
// recorded exit any exit would pass the node check, so it first has the
// workbench check the exit, and refuses if it cannot.
func firstGrant(cfg Config) <-chan grantResult {
	ch := make(chan grantResult, 1)
	go func() {
		p := cfg.RCB
		if p.Exit == nil || p.Exit.IP == "" || p.Exit.TimeZone == "" {
			fmt.Fprintln(os.Stderr, "rcc: remote-claude-browser has no checked exit for this profile yet; checking it now …")
			exit, err := rcb.Check(*cfg.RCBLink, p.ID)
			if err == nil && exit.IP == "" {
				err = errors.New("no exit address reported")
			}
			if err != nil {
				ch <- grantResult{err: fmt.Errorf("could not check profile %s's exit through node %s (%v); refusing to run without a known exit", p.Label(), p.Node.Name, err)}
				return
			}
			fmt.Fprintf(os.Stderr, "rcc: the profile's exit is %s (%s)\n", exit.IP, exit.TimeZone)
			p.Exit = &exit
		}
		g, err := rcb.Grant(*cfg.RCBLink, p.ID)
		ch <- grantResult{g, err}
	}()
	return ch
}

// rcbRun runs fn (a session or an account command) as the --rcb profile with
// a fresh grant. When the node exits elsewhere than recorded, it has the exit
// re-checked and runs fn once more with the fresh one.
func (s *session) rcbRun(fn func(grant string) (int, error)) (int, error) {
	p := s.cfg.RCB
	if s.cfg.RCBLink == nil {
		return 1, errors.New("--rcb needs this machine linked to remote-claude-browser")
	}
	first := s.prefetch
	if first == nil {
		first = firstGrant(s.cfg)
	}
	r := <-first
	if r.err != nil {
		return 1, r.err
	}
	g := r.grant
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			var err error
			if g, err = rcb.Grant(*s.cfg.RCBLink, p.ID); err != nil {
				return 1, err
			}
		}
		code, err := fn(g)
		if err != nil || code != netexec.ExitMismatch || attempt > 0 {
			return code, err
		}
		fmt.Fprintln(os.Stderr, "rcc: re-checking the profile's exit with remote-claude-browser …")
		exit, err := rcb.Check(*s.cfg.RCBLink, p.ID)
		if err != nil {
			return code, err
		}
		if exit.IP == p.Exit.IP {
			return code, fmt.Errorf("remote-claude-browser still sees exit %s for node %s; the egress host reaches the node differently", exit.IP, p.Node.Name)
		}
		fmt.Fprintf(os.Stderr, "rcc: the profile's exit is now %s (%s); starting again\n", exit.IP, exit.TimeZone)
		p.Exit = &exit
	}
}
