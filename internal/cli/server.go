package cli

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"remote-cc/internal/remote"
	"remote-cc/internal/server"
	"remote-cc/internal/sshconf"
	"remote-cc/internal/update"
)

// serverConfig is the server a command names: the ssh target (its first
// positional argument, if any) and whichever server options it takes.
func serverConfig(in *invocation) (server.Config, error) {
	c := server.Config{Target: in.target, InstallDir: in.s("--install-dir"), DataDir: in.s("--data"), Image: in.s("--image"),
		PublicHost: in.s("--public-host"), Name: in.s("--name"), Bind: in.s("--bind"), InstallDocker: in.b("--install-docker")}
	if len(in.pos) > 0 {
		c.Dest = in.pos[0]
	}
	// The server compares these with what Docker reports, in this form.
	for o, dir := range map[string]*string{"--install-dir": &c.InstallDir, "--data": &c.DataDir} {
		if *dir == "" {
			continue
		}
		if !path.IsAbs(*dir) {
			return c, fmt.Errorf("bad %s: it is a full path on the server, like /srv/remote-cc", o)
		}
		*dir = path.Clean(*dir)
	}
	if c.PublicHost != "" {
		if err := sshconf.ValidHost(c.PublicHost); err != nil {
			return c, fmt.Errorf("bad --public-host: %w", err)
		}
	}
	if port := in.s("--port"); port != "" {
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			return c, errors.New("bad --port")
		}
		c.Port = p
	}
	return c, nil
}

// admin wraps a server command: a bad option is a usage error.
func admin(run func(in *invocation, c server.Config) error) func(*invocation) int {
	return func(in *invocation) int {
		c, err := serverConfig(in)
		if err != nil {
			return usageError(in.cmd, err)
		}
		return runErr(in, run(in, c))
	}
}

var (
	runSetupServer = admin(func(in *invocation, c server.Config) error {
		return server.Setup(c, in.s("--user"), in.s("--alias"), in.l("--key"))
	})
	runServerInit   = admin(func(_ *invocation, c server.Config) error { return server.Init(c) })
	runServerEgress = admin(func(in *invocation, c server.Config) error {
		if in.s("--rcb") == "" {
			return badUsage{errors.New("server egress needs --rcb URL (your remote-claude-browser)")}
		}
		return server.Egress(c, in.s("--rcb"))
	})
	runRequireExit = admin(func(in *invocation, c server.Config) error {
		return requireExit(c, "", in.pos[1], "on", "off")
	})
	runRequireVersion = admin(func(in *invocation, c server.Config) error {
		v := in.pos[1]
		if v == "off" {
			return server.RequireVersion(c, "")
		}
		if !update.Release(v) {
			return badUsage{fmt.Errorf("%q is not a version like %s, nor off", v, firstVersionTold)}
		}
		if update.Newer(firstVersionTold, v) {
			return badUsage{fmt.Errorf("remote-cc before %s does not say its version to the server: that is the lowest to ask for", firstVersionTold)}
		}
		return server.RequireVersion(c, strings.TrimPrefix(v, "v"))
	})
	runServerMigrate = admin(func(in *invocation, c server.Config) error {
		if in.s("--user") == "" {
			return badUsage{errors.New("server migrate needs --user NAME (the name the current owner gets)")}
		}
		return server.Migrate(c, in.s("--user"), in.s("--alias"), in.b("--force"))
	})
	runUpdateServer = admin(func(in *invocation, c server.Config) error {
		switch {
		case in.b("--all") && len(in.pos) != 0:
			return badUsage{errors.New("server update --all takes no SERVER")}
		case in.b("--all"):
			return server.UpdateAll(c, in.b("--force"))
		case len(in.pos) == 0:
			return badUsage{errors.New("server update needs SERVER, or --all")}
		}
		return server.Update(c, in.b("--force"))
	})
	runRemoveServer = admin(func(in *invocation, c server.Config) error { return server.Remove(c, in.b("--purge")) })
	runServers      = admin(func(in *invocation, c server.Config) error {
		forget := in.s("--forget")
		if forget == "" {
			return server.ListKnown()
		}
		n, err := server.Forget(forget, c.InstallDir)
		if err == nil && n == 0 {
			err = fmt.Errorf("no remembered server %q (see: %s server list)", forget, remote.Prog)
		}
		return err
	})

	runUserList = admin(func(_ *invocation, c server.Config) error { return server.UserList(c) })
	runUserAdd  = admin(func(in *invocation, c server.Config) error {
		return server.UserAdd(c, in.pos[1], in.l("--key"), in.s("--alias"))
	})
	runUserInvite = admin(func(in *invocation, c server.Config) error {
		d := server.DefaultInviteTTL
		if ttl := in.s("--ttl"); ttl != "" {
			var err error
			if d, err = time.ParseDuration(ttl); err != nil {
				return badUsage{errors.New("bad --ttl (e.g. 24h, 168h)")}
			}
		}
		return server.UserInvite(c, in.pos[1], in.s("--alias"), d)
	})
	runUserConfig = admin(func(in *invocation, c server.Config) error {
		return server.UserConfig(c, in.pos[1], in.s("--alias"))
	})
	runUserRebuild = admin(func(in *invocation, c server.Config) error {
		return server.UserRebuild(c, in.pos[1], in.b("--force"))
	})
	runUserRequireExit = admin(func(in *invocation, c server.Config) error {
		return requireExit(c, in.pos[1], in.pos[2], "on", "off", "default")
	})
	runUserRemove = admin(func(in *invocation, c server.Config) error {
		return server.UserRemove(c, in.pos[1], in.b("--purge"), in.b("--force"))
	})
)

// firstVersionTold is the first release that says its version when it starts a
// session (RCC_CLIENT_VERSION, client/launch.sh).
const firstVersionTold = "0.13.0"

// requireExit is server.RequireExit with a value that is one of values.
func requireExit(c server.Config, name, value string, values ...string) error {
	if !slices.Contains(values, value) {
		return badUsage{fmt.Errorf("%q is not one of: %s", value, strings.Join(values, ", "))}
	}
	return server.RequireExit(c, name, value)
}
