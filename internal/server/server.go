// Package server implements the admin commands for a remote-cc server: a
// Docker host running one gateway container (the only public port, stock
// OpenSSH) and one container per user on a private network, reached with the
// gateway as ProxyJump. Every command runs a script from internal/scripts on
// the host as root (directly, or through sudo).
package server

import (
	"cmp"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"remote-cc/deploy"
	"remote-cc/internal/remote"
	"remote-cc/internal/scripts"
	"remote-cc/internal/sshconf"
)

// Config selects a server. DataDir, Port, Bind, Name, Image and PublicHost are
// settings of setup and init: left out, an installed server keeps its own and
// a new one takes the default (server/init.sh).
type Config struct {
	remote.Target        // the Docker host: root or an account with sudo
	InstallDir    string // default /opt/remote-cc
	DataDir       string // default /var/lib/remote-cc
	Port          int    // default 2222
	Bind          string // default: all interfaces, IPv4 and IPv6
	// Image is --image. "" is not filled in by defaults, because it means
	// something else per command: a new server gets defaultImage; one that
	// exists keeps its own; egress uses the published egress image.
	Image         string
	PublicHost    string // address users connect to; default: what ssh resolves Dest to (see publicHost)
	Name          string // instance: gateway "<name>-gateway", network "<name>"; default defaultName
	InstallDocker bool
}

const (
	defaultImage      = "ghcr.io/notdesigned/remote-cc-server:latest"
	defaultInstallDir = "/opt/remote-cc"
	defaultName       = "remote-cc"
)

func (c *Config) defaults() {
	if c.InstallDir == "" {
		c.InstallDir = defaultInstallDir
	}
}

// publicHost is the address users connect to: --public-host, else the one
// given to setup, which the server keeps and its scripts answer with (f), else
// what ssh resolves Dest to.
func (c *Config) publicHost(f map[string]string) string {
	if h := cmp.Or(c.PublicHost, f["host"]); h != "" {
		return h
	}
	return remote.Hostname(c.Target)
}

// target is the server as the commands printed as hints name it.
func (c *Config) target() string {
	args := slices.Clone(c.Args)
	if c.InstallDir != "" && c.InstallDir != defaultInstallDir {
		args = append(args, "--install-dir", c.InstallDir)
	}
	args = append(args, c.Dest)
	for i, a := range args {
		if strings.ContainsAny(a, " \t\"'`$&|;<>()*?[]#~!\\{}") {
			args[i] = remote.Quote(a)
		}
	}
	return strings.Join(args, " ")
}

func (c *Config) open() (*remote.Conn, error) {
	c.defaults()
	return remote.Open(c.Target)
}

// openUser is open for a command on user name, which is checked first: the
// name becomes paths and lines on the server, so a bad one never gets there.
// (Setup and UserAdd check it themselves, before reading key files.)
func (c *Config) openUser(name string) (*remote.Conn, error) {
	if err := sshconf.ValidUser(name); err != nil {
		return nil, err
	}
	return c.open()
}

// workerParam is WORKER_B64: the pending-update worker (server/pending.sh)
// for this server, for start_worker (lib/docker.sh).
func (c *Config) workerParam() string {
	return remote.Vars("WORKER_B64", remote.Base64(remote.Vars("DIR", c.InstallDir)+scripts.Join("lib/docker.sh", "server/pending.sh")))
}

func (c *Config) initParams() string {
	port, gateway := "", ""
	if c.Port != 0 {
		port = strconv.Itoa(c.Port)
	}
	if c.Name != "" {
		gateway = c.Name + "-gateway"
	}
	return remote.Vars("DIR", c.InstallDir, "DATA", c.DataDir, "PORT", port, "BIND", c.Bind,
		"IMAGE", c.Image, "DEFAULT_IMAGE", defaultImage, "GW", gateway, "NET", c.Name, "PUBLIC_HOST", c.PublicHost, "INSTALL_DOCKER", remote.Bool(c.InstallDocker),
		"COMPOSE_B64", remote.Base64(deploy.ComposeGateway))
}

func (c *Config) addParams(user string, keys []string) string {
	return remote.Vars("DIR", c.InstallDir, "NAME", user, "KEYS_B64", remote.Base64(strings.Join(keys, "\n")),
		"COMPOSE_B64", remote.Base64(deploy.ComposeUser)) + c.workerParam()
}

// Setup installs (or refreshes) a server with the caller as its first user:
// gateway, user, a key for that server on this machine, the ssh config entry
// and pinned host keys — init + server user add + device join in one step.
// keyFiles (--key) authorize more keys for the user.
func Setup(c Config, user, alias string, keyFiles []string) error {
	if user != "" {
		if err := sshconf.ValidUser(user); err != nil {
			return err
		}
	}
	if alias != "" && !sshconf.ValidAlias(alias) {
		return fmt.Errorf("invalid alias %q", alias)
	}
	extraKeys, err := readKeyFiles(keyFiles)
	if err != nil {
		return err
	}
	conn, err := c.open()
	if err != nil {
		return err
	}
	defer conn.Close()
	fmt.Fprintf(os.Stderr, "rcc: setting up remote-cc on %s …\n", c.Dest)
	f, err := conn.Elevated(c.initParams(), scripts.Host("server/init.sh"))
	if err != nil {
		return fmt.Errorf("setup failed: %w", err)
	}
	remember(c)
	host := c.publicHost(f)
	if alias == "" {
		alias = sshconf.DefaultAlias(host)
	}
	port, _ := strconv.Atoi(f["port"])
	if user == "" {
		user = "owner"
		// Set up from here before: the logins and the history are that user's.
		if s, err := sshconf.Lookup(alias); err == nil && s.Host == host && s.Port == port {
			user = s.User
		}
	}
	pub, err := sshconf.EnsureKey(alias)
	if err != nil {
		return err
	}
	f2, err := conn.Elevated(c.addParams(user, append([]string{pub}, extraKeys...)), scripts.Host("server/user-add.sh"))
	if err != nil {
		return fmt.Errorf("setup failed while creating user %s: %w", user, err)
	}
	s := sshconf.Server{Alias: alias, Host: host, Port: port, User: user}
	if loopback(f["bind"]) || !reachable(host, port) {
		s.Jump = c.Dest
		if !loopback(f["bind"]) {
			fmt.Fprintf(os.Stderr, "rcc: port %d on %s is not reachable from here (cloud firewall?); going through %s.\n"+
				"     Open TCP %d to connect directly, then run again:  %s server setup %s\n", port, host, c.Dest, port, remote.Prog, c.target())
		}
		if len(c.Args) > 0 {
			fmt.Fprintf(os.Stderr, "rcc: note: ProxyJump uses %q as written; put the ssh options you passed into a Host entry for it.\n", c.Dest)
		}
	}
	if err := sshconf.Configure(s, f["gwkey"], f2["ukey"]); err != nil {
		return err
	}
	if err := sshconf.Verify(alias, user); err != nil {
		return fmt.Errorf("server is up, but %w", err)
	}
	fmt.Printf(`
remote-cc is ready on %[1]s: you are user %[2]s, reachable as "%[3]s" (ssh config in ~/.ssh/remote-cc/config).
  %[4]s account login %[3]s  # sign in to Claude (once)
  %[4]s %[3]s                # in a project directory
  %[4]s server user add %[5]s <name>   # add people (prints a one-time invite)
`, host, user, alias, remote.Prog, c.target())
	return nil
}

// Init installs only the gateway.
func Init(c Config) error {
	conn, err := c.open()
	if err != nil {
		return err
	}
	defer conn.Close()
	f, err := conn.Elevated(c.initParams(), scripts.Host("server/init.sh"))
	if err != nil {
		return fmt.Errorf("server init failed: %w", err)
	}
	remember(c)
	fmt.Printf("gateway is running on port %s, host key %s\nadd users with:  %s server user add %s <name>\n",
		f["port"], sshconf.Fingerprint(f["gwkey"]), remote.Prog, c.target())
	return nil
}

// Migrate converts a single-container deployment of rcc <= 0.4.0 into a
// server whose first user is its previous owner.
func Migrate(c Config, name, alias string, force bool) error {
	conn, err := c.openUser(name)
	if err != nil {
		return err
	}
	defer conn.Close()
	instance := cmp.Or(c.Name, defaultName)
	fmt.Fprintf(os.Stderr, "rcc: converting %s (first user: %s) …\n", c.Dest, name)
	f, err := conn.Elevated(remote.Vars("DIR", c.InstallDir, "NAME", name, "IMAGE", cmp.Or(c.Image, defaultImage), "FORCE", remote.Bool(force),
		"GW", instance+"-gateway", "NET", instance, "PUBLIC_HOST", c.PublicHost,
		"COMPOSE_GW_B64", remote.Base64(deploy.ComposeGateway), "COMPOSE_USER_B64", remote.Base64(deploy.ComposeUser)),
		scripts.Host("server/migrate.sh"))
	if f["backup"] != "" {
		fmt.Fprintf(os.Stderr, "rcc: backup of the previous data: %s (on the server)\n", f["backup"])
	}
	if err != nil {
		return fmt.Errorf("migration failed: %w", err)
	}
	fmt.Fprintf(os.Stderr, "rcc: done. %s is now user %s (%s key(s) carried over); the server keeps its host key.\n", c.Dest, name, f["keys"])
	remember(c)
	printConfig(c, name, alias, f)
	return nil
}

// Update pulls the latest images and recreates containers that changed,
// the egress host's too when one is installed (same token and settings).
// c.Image "" keeps the server's configured image.
func Update(c Config, force bool) error {
	conn, err := c.open()
	if err != nil {
		return err
	}
	defer conn.Close()
	fmt.Fprintf(os.Stderr, "rcc: updating remote-cc server on %s …\n", c.Dest)
	f, err := conn.Elevated(remote.Vars("DIR", c.InstallDir, "IMAGE", c.Image, "FORCE", remote.Bool(force),
		"COMPOSE_GW_B64", remote.Base64(deploy.ComposeGateway), "COMPOSE_USER_B64", remote.Base64(deploy.ComposeUser),
		"COMPOSE_EGRESS_B64", remote.Base64(deploy.ComposeEgress))+c.workerParam(),
		scripts.Host("server/update.sh"))
	if err != nil {
		return fmt.Errorf("update failed: %w", err)
	}
	remember(c)
	if f["started"] != "" {
		fmt.Printf("started stopped container(s): %s\n", f["started"])
	}
	switch {
	case f["uptodate"] == "1":
		fmt.Printf("remote-cc server is up to date (%s)\n", f["before"])
	case f["recreated"] != "1" && f["pending"] == "" && !strings.HasPrefix(f["egress"], "pending"):
		fmt.Printf("remote-cc server is up to date (%s); its compose files were refreshed\n", f["after"])
	case f["recreated"] != "1":
		fmt.Printf("remote-cc server update to %s is staged; nothing was recreated yet\n", dash(f["after"]))
	default:
		fmt.Printf("remote-cc server updated: %s -> %s\n", dash(f["before"]), dash(f["after"]))
	}
	printUpdate(os.Stdout, f)
	return nil
}

// printUpdate reports what update.sh did beyond the version line: the
// gateway, users updated now and users and egress host left pending.
func printUpdate(w io.Writer, f map[string]string) {
	if f["gateway"] == "updated" {
		fmt.Fprintln(w, "gateway updated (running sessions reconnect through the new one)")
	}
	if u := strings.TrimSpace(f["updated"]); u != "" {
		fmt.Fprintf(w, "updated: %s\n", u)
	}
	for _, p := range strings.Fields(f["pending"]) {
		name, n, _ := strings.Cut(strings.TrimSuffix(p, ")"), "(")
		fmt.Fprintf(w, "pending: %s has %s active session(s); its container will update when its sessions end\n", name, dash(n))
	}
	switch e := f["egress"]; {
	case e == "updated":
		fmt.Fprintln(w, "egress host updated (new image or compose file)")
	case strings.HasPrefix(e, "pending"):
		n := strings.TrimSuffix(strings.TrimPrefix(e, "pending("), ")")
		fmt.Fprintf(w, "pending: the egress host has %s --rcb session(s); it will update when they end\n", dash(n))
	}
}

// Remove deletes the gateway and all user containers (data kept unless purge).
func Remove(c Config, purge bool) error {
	conn, err := c.open()
	if err != nil {
		return err
	}
	defer conn.Close()
	f, err := conn.Elevated(remote.Vars("DIR", c.InstallDir, "PURGE", remote.Bool(purge)), scripts.Host("server/remove.sh"))
	if err != nil {
		return fmt.Errorf("remove failed: %w", err)
	}
	Forget(c.Dest, c.InstallDir)
	host := c.publicHost(f)
	// The HOSTs on this machine for this server: their config entries and
	// pinned host keys (gateway and containers) would only mislead now.
	port, _ := strconv.Atoi(f["port"])
	if port == 0 {
		port = 22
	}
	gone, err := sshconf.Forget(host, port)
	if len(gone) > 0 {
		fmt.Fprintf(os.Stderr, "rcc: removed %s from ~/.ssh/remote-cc/config and their host keys from your known_hosts\n", strings.Join(gone, ", "))
	}
	if err != nil {
		return fmt.Errorf("server removed, but cleaning up this computer's ssh files failed: %w", err)
	}
	// Also a hashed entry ssh-keygen -H made of the gateway's name. Only
	// for the port the server reported (or none: 22): taking 22 for one
	// that does not parse would drop the Docker host's own key.
	if f["port"] == "" || f["port"] == strconv.Itoa(port) {
		name := sshconf.KnownHostName(host, port)
		if exec.Command("ssh-keygen", "-R", name).Run() == nil {
			fmt.Fprintf(os.Stderr, "rcc: removed %s from your known_hosts\n", name)
		}
	}
	return nil
}

func loopback(bind string) bool { return bind == "127.0.0.1" || bind == "localhost" || bind == "::1" }

func reachable(host string, port int) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 6*time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
