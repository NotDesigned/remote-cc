package server

import (
	"errors"
	"fmt"
	"io"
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

// RequireExit sets whether sessions must go out through an exit (--rcb), for
// the whole server or for the user name alone: value is on or off, or for a
// user "default", the server's setting. It is the containers' network that
// enforces it (lib/docker.sh); one with sessions changes over when they end.
func RequireExit(c Config, name, value string) error {
	open, who := c.open, "every user of "+c.Dest+" (a user's own setting comes first)"
	if name != "" {
		open, who = func() (*remote.Conn, error) { return c.openUser(name) }, "user "+name
	}
	conn, err := open()
	if err != nil {
		return err
	}
	defer conn.Close()
	f, err := conn.Elevated(remote.Vars("DIR", c.InstallDir, "NAME", name, "VALUE", value,
		"COMPOSE_B64", remote.Base64(deploy.ComposeUser))+c.workerParam(), scripts.Host("server/require-exit.sh"))
	if err != nil {
		return fmt.Errorf("setting require-exit failed: %w", err)
	}
	fmt.Printf("%s: %s\n", who, map[string]string{
		"on":      "sessions need an exit (--rcb)",
		"off":     "sessions may use the server's own network",
		"default": "the server's setting applies",
	}[value])
	return printApplied(os.Stdout, f)
}

// RequireVersion sets the oldest remote-cc (X.Y.Z; "" for any) that may start
// sessions on the server; deploy/rcc-claude turns the others away.
func RequireVersion(c Config, version string) error {
	conn, err := c.open()
	if err != nil {
		return err
	}
	defer conn.Close()
	f, err := conn.Elevated(remote.Vars("DIR", c.InstallDir, "VERSION", version,
		"COMPOSE_B64", remote.Base64(deploy.ComposeUser))+c.workerParam(), scripts.Host("server/require-version.sh"))
	if err != nil {
		return fmt.Errorf("setting require-version failed: %w", err)
	}
	if version == "" {
		fmt.Printf("%s: any remote-cc may start sessions\n", c.Dest)
	} else {
		fmt.Printf("%s: only remote-cc %s or newer may start sessions\n", c.Dest, version)
	}
	return printApplied(os.Stdout, f)
}

// printApplied reports whose container has a new setting (apply_settings in
// lib/docker.sh), who waits for it, and, as the error, whose failed.
func printApplied(w io.Writer, f map[string]string) error {
	printUpdate(w, f)
	if l := strings.TrimSpace(f["later"]); l != "" {
		fmt.Fprintf(w, "not checked yet: %s; the container cannot do it until it is replaced\n", l)
	}
	if x := strings.TrimSpace(f["failed"]); x != "" {
		return fmt.Errorf("the setting is saved, but replacing %s failed (see above); it is retried in the background and by the next server update", x)
	}
	return nil
}
