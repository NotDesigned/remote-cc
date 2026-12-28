package server

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"remote-cc/internal/remote"
	"remote-cc/internal/scripts"
	"remote-cc/internal/sshconf"
	"remote-cc/internal/table"
)

// UserAdd creates a user (or adds keys to one). Without keys it prints an
// invite for them instead.
func UserAdd(c Config, name string, keyFiles []string, alias string) error {
	if err := sshconf.ValidUser(name); err != nil {
		return err
	}
	keys, err := readKeyFiles(keyFiles)
	if err != nil {
		return err
	}
	conn, err := c.open()
	if err != nil {
		return err
	}
	defer conn.Close()
	f, err := conn.Elevated(c.addParams(name, keys), scripts.Host("server/user-add.sh"))
	if err != nil {
		return fmt.Errorf("server user add failed: %w", err)
	}
	fmt.Fprintf(os.Stderr, "rcc: user %s is ready (container rcc-%s, %s key(s))\n", name, name, f["keys"])
	if len(keys) == 0 {
		return invite(conn, c, name, alias, DefaultInviteTTL)
	}
	printConfig(c, name, alias, f)
	return nil
}

// readKeyFiles reads the public keys in files (--key): every line that is a
// key, trimmed; comment lines are skipped. They are read before anything
// connects, so a missing file fails early.
func readKeyFiles(files []string) ([]string, error) {
	var keys []string
	for _, kf := range files {
		b, err := os.ReadFile(kf)
		if err != nil {
			return nil, err
		}
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.TrimSpace(l); sshconf.Fingerprint(l) != "" && !strings.HasPrefix(l, "#") {
				keys = append(keys, l)
			}
		}
	}
	return keys, nil
}

// How long an admin invite stays valid: whoever holds an unused invite can
// add a device. (invite counts whole hours, at least one.)
const (
	DefaultInviteTTL = 7 * 24 * time.Hour
	maxInviteTTL     = 30 * 24 * time.Hour
)

// UserInvite prints a one-time invite for an existing user.
func UserInvite(c Config, name, alias string, ttl time.Duration) error {
	if ttl > maxInviteTTL {
		return fmt.Errorf("--ttl %v is too long: an invite is valid for at most %v (720h); send a new one when it expires", ttl, maxInviteTTL)
	}
	conn, err := c.openUser(name)
	if err != nil {
		return err
	}
	defer conn.Close()
	return invite(conn, c, name, alias, ttl)
}

func invite(conn *remote.Conn, c Config, name, alias string, ttl time.Duration) error {
	id := remote.RandHex(8)
	priv, pub, err := sshconf.NewKey("")
	if err != nil {
		return err
	}
	hours := max(1, int(ttl.Hours()))
	f, err := conn.Elevated(remote.Vars("DIR", c.InstallDir, "NAME", name, "ID", id, "PUB", pub, "TTL", strconv.Itoa(hours)),
		scripts.Host("server/user-invite.sh"))
	if err != nil {
		return fmt.Errorf("invite failed: %w", err)
	}
	host := c.publicHost(f)
	if alias == "" {
		alias = sshconf.DefaultAlias(host)
	}
	port, _ := strconv.Atoi(f["port"])
	iv := sshconf.Invite{V: 1, Host: host, Port: port, User: name, Alias: alias, GwKey: f["gwkey"], UserKey: f["ukey"],
		ID: id, Key: string(priv), Expires: f["exp"]}
	return sshconf.PrintInvite(iv, name, remote.Prog)
}

// UserConfig prints the ssh config a user with their own key would use.
func UserConfig(c Config, name, alias string) error {
	conn, err := c.openUser(name)
	if err != nil {
		return err
	}
	defer conn.Close()
	f, err := conn.Elevated(remote.Vars("DIR", c.InstallDir, "NAME", name), scripts.Host("server/user-info.sh"))
	if err != nil {
		return err
	}
	printConfig(c, name, alias, f)
	return nil
}

func printConfig(c Config, name, alias string, f map[string]string) {
	host := c.publicHost(f)
	if alias == "" {
		alias = sshconf.DefaultAlias(host)
	}
	port, _ := strconv.Atoi(f["port"])
	gwName := sshconf.KnownHostName(host, port)
	uk := fmt.Sprintf("rcc-%s@%s", name, host)
	fmt.Printf(`
Simplest for %[1]s: an invite (%[9]s server user invite %[10]s %[1]s), then "%[9]s device join <invite>".
Or by hand, with the private key whose public key was authorized — ~/.ssh/config:

  Host %[2]s-gw
      HostName %[3]s
      Port %[4]d
      User %[1]s
      IdentityFile ~/.ssh/id_ed25519
  Host %[2]s
      HostName rcc-%[1]s
      User root
      ProxyJump %[2]s-gw
      HostKeyAlias %[5]s
      IdentityFile ~/.ssh/id_ed25519
      ServerAliveInterval 15

and ~/.ssh/known_hosts:

  %[6]s %[7]s
  %[5]s %[8]s
`, name, alias, host, port, uk, gwName, f["gwkey"], f["ukey"], remote.Prog, c.target())
}

// UserList prints the users of a server.
func UserList(c Config) error {
	conn, err := c.open()
	if err != nil {
		return err
	}
	defer conn.Close()
	out, err := conn.ElevatedOutput(remote.Vars("DIR", c.InstallDir)+c.workerParam(), scripts.Host("server/user-list.sh"))
	if err != nil {
		return err
	}
	printUsers(os.Stdout, string(out), c.target())
	return nil
}

// printUsers prints user-list.sh's output as a table.
func printUsers(w io.Writer, out, target string) {
	var rows [][]string
	pending, egress, own, notYet, exit, version := false, false, false, false, "", ""
	for _, l := range strings.Split(out, "\n") {
		if l == "egress=pending" {
			egress = true
		}
		if v, ok := strings.CutPrefix(l, "exit="); ok {
			exit = v
		}
		if v, ok := strings.CutPrefix(l, "version="); ok {
			version = v
		}
		if v, ok := strings.CutPrefix(l, "user="); ok {
			f := strings.Split(v, "|")
			for len(f) < 7 {
				f = append(f, "")
			}
			pending = pending || f[5] == "pending"
			own = own || strings.Contains(f[6], "(own)")
			notYet = notYet || strings.Contains(f[6], "not yet")
			rows = append(rows, f)
		}
	}
	table.Print(w, []string{"USER", "CONTAINER", "KEYS", "ACTIVE SESSIONS", "DATA", "UPDATE", "EXIT REQUIRED"}, rows)
	if len(rows) == 0 {
		fmt.Fprintf(w, "no users yet: %s server user add %s <name>\n", remote.Prog, target)
	}
	if pending {
		fmt.Fprintln(w, "pending: the container gets the server update once its sessions end")
	}
	if own {
		fmt.Fprintln(w, "(own): set with server user require-exit; the server's setting is "+exit)
	}
	if notYet {
		fmt.Fprintln(w, "not yet: the container keeps the network it has until it is replaced, once its sessions end (or by server update)")
	}
	if version != "" {
		fmt.Fprintf(w, "only remote-cc %s or newer may start sessions (server require-version)", version)
		if pending {
			fmt.Fprint(w, "; a pending container may check it only once it is replaced")
		}
		fmt.Fprintln(w)
	}
	if egress {
		fmt.Fprintln(w, "egress host: an update waits for the --rcb sessions to end")
	}
}

// UserRebuild recreates a user's container (data, keys and settings kept).
func UserRebuild(c Config, name string, force bool) error {
	conn, err := c.openUser(name)
	if err != nil {
		return err
	}
	defer conn.Close()
	fmt.Fprintf(os.Stderr, "rcc: rebuilding rcc-%s on %s …\n", name, c.Dest)
	f, err := conn.Elevated(remote.Vars("DIR", c.InstallDir, "NAME", name, "FORCE", remote.Bool(force))+c.workerParam(),
		scripts.Host("server/user-rebuild.sh"))
	if err != nil {
		return fmt.Errorf("server user rebuild failed: %w", err)
	}
	fmt.Printf("rebuilt rcc-%s (%s); its data, keys and settings are kept\n", name, f["image"])
	return nil
}

// UserRemove revokes a user's access and removes their container.
func UserRemove(c Config, name string, purge, force bool) error {
	conn, err := c.openUser(name)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.Elevated(remote.Vars("DIR", c.InstallDir, "NAME", name, "PURGE", remote.Bool(purge), "FORCE", remote.Bool(force)),
		scripts.Host("server/user-remove.sh")); err != nil {
		return fmt.Errorf("server user remove failed: %w", err)
	}
	fmt.Printf("user %s removed (access revoked)\n", name)
	return nil
}
