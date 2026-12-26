package server

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"remote-cc/deploy"
	"remote-cc/internal/rcb"
	"remote-cc/internal/remote"
	"remote-cc/internal/scripts"
)

// Egress installs or updates the egress host: Claude Code sessions started
// with --rcb then run in the network namespace of their browser profile's
// proxy node. The host token comes from remote-claude-browser at rcbURL,
// approved there by an administrator (or RCC_EGRESS_TOKEN).
// c.Image is the egress host's image: "" = the published one, never the
// server image.
func Egress(c Config, rcbURL string) error {
	base, err := rcb.NormalizeURL(rcbURL)
	if err != nil {
		return err
	}
	token := strings.TrimSpace(os.Getenv("RCC_EGRESS_TOKEN"))
	if token == "" {
		c.defaults()
		name := c.publicHost(nil)
		if c.Name != "" && c.Name != defaultName {
			name += " (" + c.Name + ")"
		}
		token, err = rcb.Connect(base, "host", name, func(code, link string) {
			fmt.Fprintf(os.Stderr, "rcc: an administrator of remote-claude-browser approves this egress host:\n\n  %s\n\n  connection code: %s\n\nrcc: waiting for approval …\n", link, code)
		})
		if err != nil {
			return err
		}
	}
	if !strings.HasPrefix(token, "rcch_") {
		return errors.New("that is not a host token (they start with rcch_)")
	}
	conn, err := c.open()
	if err != nil {
		return err
	}
	defer conn.Close()
	fmt.Fprintf(os.Stderr, "rcc: installing the egress host on %s …\n", c.Dest)
	out, err := conn.ElevatedInput(remote.Vars("DIR", c.InstallDir, "URL", base, "EIMAGE", c.Image,
		"COMPOSE_B64", remote.Base64(deploy.ComposeEgress), "COMPOSE_USER_B64", remote.Base64(deploy.ComposeUser))+c.workerParam(),
		scripts.Host("server/egress.sh"), token+"\n")
	if err != nil {
		return fmt.Errorf("egress setup failed: %w", err)
	}
	f := remote.ParseFacts(out)
	state := "already up to date"
	if f["recreated"] == "1" {
		state = "started with the current image and settings"
	}
	fmt.Printf("egress host is running on %s, linked to %s (%s)\n", c.Dest, base, state)
	if a := strings.TrimSpace(f["attached"]); a != "" {
		fmt.Printf("attached to it: %s\n", a)
	}
	if b := strings.TrimSpace(f["busy"]); b != "" {
		fmt.Printf("attached once their sessions end (pending): %s\n", b)
	}
	return nil
}
