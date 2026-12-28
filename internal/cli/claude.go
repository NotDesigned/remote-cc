package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"remote-cc/internal/client"
	"remote-cc/internal/procjob"
	"remote-cc/internal/rcb"
	"remote-cc/internal/remote"
)

// rcc run as `claude` (claude install puts such a link or copy in place)
// stands in for Claude Code for the programs that run claude: SDKs, editor
// plugins, scripts. In a directory set up with host use or rcb use, claude
// runs in that container like a session, its arguments, stdio, environment
// and exit code passed through (internal/client, Config.ClaudeEnv); in any
// other directory the local claude runs, if there is one.

// standInMarker is in every rcc binary: claude install recognizes its own
// copies by it (Windows has no symbolic links to tell them by).
const standInMarker = "remote-cc stands in for claude"

// managed are claude's commands that install or update Claude Code: the
// server's image has it.
var managed = map[string]bool{"update": true, "upgrade": true, "install": true, "migrate-installer": true}

// asClaude runs rcc (of this version) as claude: args are claude's.
func asClaude(args []string, version string) int {
	remote.Prog = "remote-cc"
	if os.Getenv(nestedEnv) != "" {
		// A command of a remote-cc session (Claude's Bash) runs claude: the
		// local one, not another session.
		return localClaude(args, "claude runs inside a command of a remote-cc session")
	}
	u, err := standInTarget()
	if err != nil {
		return fail(err)
	}
	if u.Server == "" {
		why := "no remote-cc HOST is set for this directory (remote-cc host use HOST, or RCC_HOST)"
		if os.Getenv("RCC_HOST") == "local" {
			why = "RCC_HOST=local"
		}
		return localClaude(args, why)
	}
	if len(args) == 1 && (args[0] == "-v" || args[0] == "--version") {
		return claudeVersion(u.Server)
	}
	if len(args) > 0 && managed[args[0]] {
		return fail(fmt.Errorf("claude %s: Claude Code here runs on %s, where the deployer updates it (remote-cc server update)", args[0], u.Server))
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fail(err)
	}
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real // the session resolves it too (claude tracks cwd with pwd -P)
	}
	if err := procjob.KillOnExit(); err != nil {
		fmt.Fprintln(os.Stderr, "rcc: warning: child processes may outlive rcc:", err)
	}
	c := client.Config{Version: version, Target: remote.Target{Dest: u.Server, Verbose: os.Getenv("RCC_VERBOSE") == "1"},
		Account: u.Account, Profile: u.History, Dir: projectRoot(cwd), Cwd: cwd, ClaudeArgs: args,
		NoPrompt: os.Getenv("RCC_PROMPT") == "0", ClaudeEnv: true, ForwardAuth: os.Getenv("RCC_FORWARD_AUTH") == "1",
		MirrorHistory: os.Getenv("RCC_HISTORY_MIRROR") == "1"}
	if err := withRCB(&c, u.Profile); err != nil {
		return fail(err)
	}
	return code(client.Run(c))
}

// nestedEnv is set for the commands rcc runs here for a session (see
// internal/agent): a claude they start is the local one.
const nestedEnv = "RCC_NESTED"

// standInTarget is where claude runs for this directory: RCC_HOST (none
// with "local"), else what host use or rcb use set for it or a parent;
// RCC_RCB, RCC_ACCOUNT and RCC_PROFILE override the profile, account and
// history profile. An empty Server: the local claude.
func standInTarget() (rcb.Use, error) {
	var u rcb.Use
	switch h := os.Getenv("RCC_HOST"); h {
	case "local":
		return u, nil
	case "":
		cwd, err := os.Getwd()
		if err != nil {
			return u, err
		}
		u, _, _ = rcb.Lookup(cwd)
	default:
		u.Server = h
	}
	if u.Server == "" {
		return u, nil
	}
	for env, f := range map[string]*string{"RCC_RCB": &u.Profile, "RCC_ACCOUNT": &u.Account, "RCC_PROFILE": &u.History} {
		if v := os.Getenv(env); v != "" {
			*f = v
		}
	}
	return u, nil
}

// projectRoot is the directory mounted for a claude started in cwd: its git
// repository's top (Claude Code reads CLAUDE.md and settings up there too),
// but never the home directory or above; else cwd.
func projectRoot(cwd string) string {
	home, _ := os.UserHomeDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	for d := cwd; ; d = filepath.Dir(d) {
		if d == home || filepath.Dir(d) == d {
			return cwd
		}
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
	}
}

// localClaude runs the local claude with args, or explains why there is
// none to run (why: why it is the local one).
func localClaude(args []string, why string) int {
	p := realClaude()
	if p == "" {
		return fail(fmt.Errorf("%s, and there is no other claude on this computer (RCC_REAL_CLAUDE names one)", why))
	}
	if runtime.GOOS != "windows" {
		err := syscall.Exec(p, append([]string{p}, args...), os.Environ())
		return fail(fmt.Errorf("running %s: %w", p, err))
	}
	cmd := exec.Command(p, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return fail(err)
}

// realClaude finds the local Claude Code: RCC_REAL_CLAUDE, else the first
// claude on PATH, or in its usual places, that is not rcc.
func realClaude() string {
	if p := os.Getenv("RCC_REAL_CLAUDE"); p != "" {
		return p
	}
	names := []string{"claude"}
	if runtime.GOOS == "windows" {
		names = []string{"claude.exe"}
	}
	dirs := filepath.SplitList(os.Getenv("PATH"))
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"), filepath.Join(home, ".claude", "local"))
	}
	for _, d := range dirs {
		for _, n := range names {
			p := filepath.Join(d, n)
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() && !isStandIn(p) {
				return p
			}
		}
	}
	return ""
}

// isStandIn reports whether p is rcc (this program, a link to it or a copy
// of some version of it).
func isStandIn(p string) bool {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return false
	}
	if exe, err := os.Executable(); err == nil {
		if self, err := filepath.EvalSymlinks(exe); err == nil && self == real {
			return true
		}
	}
	// rcc is some 20 MB; Claude Code's own binary ten times that.
	if fi, err := os.Stat(real); err != nil || fi.Size() > 64<<20 {
		return false
	}
	f, err := os.Open(real)
	if err != nil {
		return false
	}
	defer f.Close()
	return containsMarker(f)
}

// containsMarker scans r for standInMarker.
func containsMarker(r io.Reader) bool {
	m := []byte(standInMarker)
	buf := make([]byte, 1<<20)
	var carry []byte
	for {
		n, err := r.Read(buf)
		chunk := append(carry, buf[:n]...)
		if bytes.Contains(chunk, m) {
			return true
		}
		if len(chunk) >= len(m) {
			carry = append([]byte(nil), chunk[len(chunk)-len(m)+1:]...)
		}
		if err != nil {
			return false
		}
	}
}

// claudeVersion answers `claude --version` with the container's claude,
// without a session.
func claudeVersion(host string) int {
	v, err := client.ClaudeVersion(remote.Target{Dest: host})
	if err != nil {
		return fail(err)
	}
	fmt.Println(v)
	return 0
}

// standInDir is where claude install puts claude by default.
func standInDir() (string, error) {
	switch runtime.GOOS {
	case "windows":
		d, err := os.UserCacheDir() // %LOCALAPPDATA%
		return filepath.Join(d, "rcc", "bin"), err
	case "darwin":
		d, err := os.UserConfigDir()
		return filepath.Join(d, "rcc", "bin"), err
	}
	d := os.Getenv("XDG_DATA_HOME")
	if d == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		d = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(d, "rcc", "bin"), nil
}

func runClaudeInstall(in *invocation) int {
	dir := in.s("--dir")
	if dir == "" {
		var err error
		if dir, err = standInDir(); err != nil {
			return fail(err)
		}
	}
	dst, err := installStandIn(dir, in.b("--force"))
	if err != nil {
		return fail(err)
	}
	fmt.Printf("%s runs Claude Code in the container set for a directory (%s host use HOST),\n"+
		"elsewhere the local claude. Point programs that run claude at it:\n", dst, remote.Prog)
	p := fmt.Sprintf("%q", filepath.ToSlash(dst))
	next(def{"Agent SDK, Python", "ClaudeAgentOptions(cli_path=" + p + ")"},
		def{"Agent SDK, TypeScript", "pathToClaudeCodeExecutable: " + p},
		def{"everything", "put " + dir + " first in PATH"})
	return 0
}

// installStandIn puts claude in dir: a symbolic link to this program, or on
// Windows a copy (update refreshes it). A claude there that is not rcc is
// replaced only with force.
func installStandIn(dir string, force bool) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, "claude")
	if runtime.GOOS == "windows" {
		dst += ".exe"
	}
	if _, err := os.Lstat(dst); err == nil && !force && !isStandIn(dst) {
		return "", fmt.Errorf("%s exists and is not remote-cc (--force replaces it)", dst)
	}
	if runtime.GOOS == "windows" {
		err = copyStandIn(exe, dst)
	} else {
		tmp := dst + ".rcc-new"
		os.Remove(tmp)
		if err = os.Symlink(exe, tmp); err == nil {
			err = os.Rename(tmp, dst)
		}
	}
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		rememberStandIn(dst)
	}
	return dst, nil
}

// copyStandIn copies exe to dst, moving a running dst out of the way.
func copyStandIn(exe, dst string) error {
	b, err := os.ReadFile(exe)
	if err != nil {
		return err
	}
	tmp := dst + ".rcc-new"
	if err := os.WriteFile(tmp, b, 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Rename(dst, dst+".old")
		if err := os.Rename(tmp, dst); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	return nil
}

// standInsFile lists the copies claude install made (Windows), for update.
func standInsFile() (string, error) {
	d, err := os.UserConfigDir()
	return filepath.Join(d, "rcc", "claude-copies"), err
}

func rememberStandIn(p string) {
	f, err := standInsFile()
	if err != nil {
		return
	}
	b, _ := os.ReadFile(f)
	for _, l := range strings.Split(string(b), "\n") {
		if l == p {
			return
		}
	}
	os.MkdirAll(filepath.Dir(f), 0o700)
	os.WriteFile(f, append(b, p+"\n"...), 0o600)
}

// refreshStandIns replaces the copies claude install made with exe (the
// program update just installed).
func refreshStandIns(exe string) {
	f, err := standInsFile()
	if err != nil {
		return
	}
	b, _ := os.ReadFile(f)
	for _, p := range strings.Split(string(b), "\n") {
		if p == "" || !isStandIn(p) {
			continue
		}
		if err := copyStandIn(exe, p); err != nil {
			fmt.Fprintf(os.Stderr, "rcc: could not update %s: %v; run: %s claude install\n", p, err, remote.Prog)
		} else {
			fmt.Printf("updated %s\n", p)
		}
	}
}

func runHostUse(in *invocation) int {
	cwd, err := os.Getwd()
	if err != nil {
		return fail(err)
	}
	if in.b("--clear") {
		if len(in.pos) > 0 || in.s("--account") != "" || in.s("--profile") != "" {
			return usageError(in.cmd, errors.New("--clear takes nothing else"))
		}
		had, err := rcb.Forget(cwd)
		if err != nil {
			return fail(err)
		}
		if !had {
			if u, dir, ok := rcb.Lookup(cwd); ok {
				fmt.Printf("nothing was set for %s itself; %s is set for %s: clear it there\n", cwd, u.Server, dir)
			} else {
				fmt.Printf("nothing was set for %s\n", cwd)
			}
			return 0
		}
		fmt.Printf("%s: cleared\n", cwd)
		return 0
	}
	if len(in.pos) != 1 {
		return usageError(in.cmd, errors.New("HOST missing"))
	}
	host := in.pos[0]
	if err := rcb.Remember(cwd, rcb.Use{Server: host, Account: in.s("--account"), History: in.s("--profile")}); err != nil {
		return fail(err)
	}
	fmt.Printf("%s now uses %s.\n", cwd, host)
	next(def{remote.Prog, "start Claude Code, here and in subdirectories"},
		def{remote.Prog + " claude install", "for programs that run claude"})
	return 0
}
