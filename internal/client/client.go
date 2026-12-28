// Package client runs remote-cc on the user's computer: a Claude Code
// session on the server with commands and files coming back here, the
// account commands, and self-service device management.
//
// A session:
//
//  1. probe the server (the user's container) and pick account and history
//     profile, while the local shell check and, with --rcb, the grant from
//     remote-claude-browser run alongside; upload rcc-shim if needed
//  2. one ssh channel: client/session.sh starts the session daemon on the
//     server (internal/session) and connects to it; Claude Code's terminal,
//     the sshfs file channel and the commands all run over it
//  3. if the connection drops, reconnect (client/dial.sh) and resume
//  4. when Claude Code exits, the daemon ends the server side
package client

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"remote-cc/internal/agent"
	"remote-cc/internal/embedded"
	"remote-cc/internal/fsserver"
	"remote-cc/internal/pathmap"
	"remote-cc/internal/procjob"
	"remote-cc/internal/rcb"
	"remote-cc/internal/remote"
	"remote-cc/internal/resume"
	"remote-cc/internal/scripts"
	live "remote-cc/internal/session"
)

// Config is a session (and, partly, an account command).
type Config struct {
	remote.Target          // the user's container, normally an alias like "server-cc"
	Dir           string   // project directory on A
	ClaudeArgs    []string // passed to claude
	ClaudePath    string   // override the detected claude path
	// Profile is the history store: "" = this machine's own, "none" = the
	// account's regular one, else a named profile.
	Profile string
	// Account is the Claude login: "" = this machine's own account, "default"
	// = the container's regular ~/.claude, else a named account.
	Account     string
	NoIsSandbox bool // do not set IS_SANDBOX=1 for claude as root
	RemoteGit   bool // Claude Code's own git calls run on the server, not here
	NoPrompt    bool // do not append remote-cc's system prompt (--no-prompt, RCC_PROMPT=0)
	// RCB runs claude as this remote-claude-browser profile: its account
	// (rcb-<id>) and, inside the egress host's namespace, its proxy node.
	RCB *rcb.Profile
	// RCBLink reaches the workbench RCB came from (grants, exit checks, logins).
	RCBLink *rcb.Link
	// Version is this remote-cc's: the server may want a newer one (server
	// require-version, deploy/rcc-claude).
	Version string
	// Cwd is Claude Code's working directory, Dir or inside it (default Dir).
	Cwd string
	// ClaudeEnv passes on the variables that configure Claude Code
	// (session.ClaudeVar), and ForwardAuth the credentials (session.AuthEnv;
	// never with RCB): rcc stands in for claude for another program.
	ClaudeEnv, ForwardAuth bool
	// MirrorHistory copies the transcripts of Cwd's conversations into the
	// local Claude Code's projects directory once Claude Code exits
	// (mirrorHistory), for programs that read them there.
	MirrorHistory bool
}

// rcbVars are the run/auth script parameters for a profile ("" without one).
func rcbVars(p *rcb.Profile, checkEmail bool) string {
	if p == nil || p.Node == nil {
		return ""
	}
	ip, tz, email := "", "", ""
	if p.Exit != nil {
		ip, tz = p.Exit.IP, p.Exit.TimeZone
	}
	if checkEmail && p.SignedIn {
		email = p.Email
	}
	return remote.Vars("RCB_NODE", p.Node.ID, "RCB_EXPECT_IP", ip, "RCB_TZ", tz, "RCB_EMAIL", email, "RCB_LABEL", p.Name)
}

type session struct {
	cfg   Config
	conn  *remote.Conn
	id    string
	grant string // the session's grant from remote-claude-browser (--rcb)

	local, remote string            // project dir on A (native) and on the server
	cwd           string            // Claude Code's working directory on the server
	localCwd      string            // and here
	extra         []string          // more directories mounted (server form; --add-dir)
	mcpPorts      []int             // loopback ports of --mcp-config's network servers
	files         map[string][]byte // written into RUN (rewriteArgs)
	pipe          bool              // no terminal: Claude Code's stdio are pipes
	ended         bool              // the daemon told Claude Code's exit: it ends the server side itself
	facts         map[string]string
	acct          string // account config dir, "" = default
	autoAccount   bool   // acct is this machine's own account
	cfg0, ccfg    string // default config dir; the one claude uses
	prof          string // history profile dir, "" = none
	run           string // per-session dir on the server (under cacheDir)

	stdin io.Reader   // rcc's own, read through input
	rerun *rerunInput // --rcb: what input keeps of it
	// What runs the commands here, and the log (last.log).
	agent   *agent.Agent
	token   string
	log     *log.Logger
	logFile *os.File

	hangup   chan struct{}      // closed on SIGTERM/SIGHUP: end Claude Code
	signals  <-chan string      // pipe mode: signals for Claude Code
	prefetch <-chan grantResult // --rcb: the first grant, fetched during the probe
	// held is the probe's ssh session, waiting to start the session on (nil
	// once used, and for account commands).
	held *remote.Held
}

// newSession probes the server. With hold, the probe's ssh session stays
// open to start the session on (s.held; close ends it if unused).
func newSession(cfg Config, hold bool) (*session, error) {
	conn, err := remote.Open(cfg.Target)
	if err != nil {
		return nil, err
	}
	s := &session{cfg: cfg, conn: conn, id: remote.RandHex(6), stdin: os.Stdin}
	var f map[string]string
	if hold {
		f, s.held, err = conn.FactsHeld(scripts.Get("client/probe.sh"))
	} else {
		f, err = conn.Facts(scripts.Get("client/probe.sh"))
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	if cfg.ClaudePath != "" {
		f["claude"] = cfg.ClaudePath
	}
	s.facts = f
	conn.Logf("server: %s/%s uid=%s claude=%s", f["os"], f["arch"], f["uid"], f["claude"])
	if f["claude"] == "" {
		s.close()
		return nil, s.claudeMissing()
	}
	if err := s.resolveAccount(); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

// close ends the held probe session, if unused, and the connection.
func (s *session) close() {
	if s.held != nil {
		s.held.Close()
	}
	s.conn.Close()
}

// Run runs an interactive Claude Code session.
func Run(cfg Config) (int, error) {
	abs, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return 1, err
	}
	local, err := filepath.EvalSymlinks(abs) // claude tracks cwd with `pwd -P`
	if err != nil {
		return 1, err
	}
	localCwd := local
	if cfg.Cwd != "" {
		if localCwd, err = filepath.Abs(cfg.Cwd); err == nil {
			localCwd, err = filepath.EvalSymlinks(localCwd)
		}
		if err != nil {
			return 1, err
		}
		if !within(localCwd, local, string(filepath.Separator)) {
			return 1, fmt.Errorf("%s is not inside %s", localCwd, local)
		}
	}
	logf := func(f string, a ...any) {
		if cfg.Verbose {
			fmt.Fprintf(os.Stderr, "rcc: "+f+"\n", a...)
		}
	}
	logFile := openLog(logf)
	defer logFile.Close()
	logger := log.New(logFile, "", log.LstdFlags)

	// While ssh connects and probes: check the local shell, and with --rcb
	// get the grant from remote-claude-browser.
	agentTmp, err := os.MkdirTemp("", "rcc-agent-")
	if err != nil {
		return 1, err
	}
	procjob.RemoveDirOnExit(agentTmp)
	defer os.RemoveAll(agentTmp)
	// One token: rcc-shim on the server presents it to the agent here.
	token := remote.RandHex(16)
	ag, err := agent.New(agent.Options{Token: token, Logger: logger, TempDir: agentTmp})
	if err != nil {
		return 1, err
	}
	logger.Printf("shell: %s", ag.Shell())
	logf("local shell: %s", ag.Shell())
	shellOK := make(chan error, 1)
	go func() { shellOK <- ag.Check(local) }()
	var prefetch <-chan grantResult
	if cfg.RCB != nil && cfg.RCBLink != nil {
		prefetch = firstGrant(cfg)
	}

	s, err := newSession(cfg, true)
	if err != nil {
		return 1, err
	}
	defer s.close()
	s.agent, s.token, s.log, s.logFile = ag, token, logger, logFile
	s.local, s.remote = local, pathmap.ToRemote(runtime.GOOS, local)
	s.localCwd, s.cwd = localCwd, pathmap.ToRemote(runtime.GOOS, localCwd)
	s.pipe = live.StdTerminal() == nil
	s.prefetch = prefetch
	if err := <-shellOK; err != nil {
		logger.Printf("shell check failed: %v", err)
		return 1, fmt.Errorf("Claude's commands cannot run on this computer:\n     %v\n     Set RCC_SHELL to a working bash (on Windows: Git for Windows' bash.exe, e.g. C:\\Program Files\\Git\\bin\\bash.exe)", err)
	}

	// SIGTERM/SIGHUP (terminal closed, kill): end Claude Code on the server
	// and fall through to the normal teardown.
	// With pipes, signals go to Claude Code as they are (see start).
	s.hangup = make(chan struct{})
	if !s.pipe {
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGTERM, syscall.SIGHUP)
		defer signal.Stop(sigs)
		go func() {
			<-sigs
			close(s.hangup)
		}()
	}
	if err := s.check(); err != nil {
		return 1, err
	}
	if s.facts["update_pending"] == "1" {
		fmt.Fprintln(os.Stderr, "rcc: a server update for your container is waiting; it is applied when your sessions there end")
	}
	code, err := s.startRCB(func(grant string) (int, error) {
		s.grant = grant
		return s.start()
	})
	if cfg.MirrorHistory && s.ended {
		if merr := s.mirrorHistory(); merr != nil {
			logger.Printf("history mirror: %v", merr)
			fmt.Fprintf(os.Stderr, "rcc: copying the transcript here failed: %v\n", merr)
		}
	}
	return code, err
}

// needsExit refuses a session (command "") or an account command without
// --rcb where the deployer requires an exit (server require-exit): Claude Code
// would wait for a network that is not there.
func (s *session) needsExit(command string) error {
	if s.cfg.RCB != nil || s.facts["exit_required"] != "1" {
		return nil
	}
	link := ""
	if _, err := rcb.Load(); err != nil {
		link = fmt.Sprintf("       %s rcb login URL  (first: links this computer)\n", remote.Prog)
	}
	return fmt.Errorf("this server requires an exit: Claude Code runs there only as one of your\n"+
		"     browser profiles in remote-claude-browser. Choose one:\n%[1]s"+
		"       %[2]s rcb profiles  (lists them)\n"+
		"       %[2]s %[3]s--rcb PROFILE %[4]s\n"+
		"       %[2]s rcb use PROFILE %[4]s  (for this directory, from now on)", link, remote.Prog, command, s.cfg.Dest)
}

func (s *session) check() error {
	if err := s.needsExit(""); err != nil {
		return err
	}
	f := s.facts
	var problems []string
	if f["os"] != "Linux" {
		problems = append(problems, fmt.Sprintf("the server is %q; only Linux is supported", f["os"]))
	}
	if f["uid"] != "0" || f["bin_unshare"] == "" || f["bin_nsenter"] == "" || f["bin_mountpoint"] == "" {
		problems = append(problems, "the server must be root with unshare, nsenter and mountpoint (the remote-cc container provides this)")
	}
	if f["bin_sshfs"] == "" || f["fuse"] == "" {
		problems = append(problems, "the server needs sshfs and /dev/fuse (the remote-cc container provides this)")
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n     "))
	}
	profile := s.cfg.Profile
	if profile == "" {
		var err error
		if profile, err = machineProfile(); err != nil {
			return err
		}
	}
	if profile != "none" {
		if !validProfile(profile) {
			return fmt.Errorf("invalid profile name %q (use letters, digits, '.', '_', '-')", profile)
		}
		// A named account keeps its history apart from this machine's own.
		if s.acct != "" && !s.autoAccount {
			profile += "@" + s.cfg.Account
		}
		s.prof = f["home"] + "/.local/share/rcc/profiles/" + profile
	}
	s.conn.Logf("history profile: %s", map[bool]string{true: s.prof, false: "the account's own"}[s.prof != ""])
	s.run = s.cacheDir() + "/run/" + s.id
	return nil
}

// cacheDir is rcc's cache on the server: shims and per-session dirs. It
// follows the current probe (account commands never run check).
func (s *session) cacheDir() string { return s.facts["home"] + "/.cache/rcc" }

// shimPath is where client/upload.sh puts the rcc-shim with this sha256.
func (s *session) shimPath(sha string) string { return s.cacheDir() + "/shims/" + sha + "/rcc-shim" }

// embeddedShim: tests use the program itself, never a build left by build.sh.
var embeddedShim = embedded.Shim

// shimBinary picks the rcc-shim build for the server's architecture.
func (s *session) shimBinary() ([]byte, error) {
	goarch := map[string]string{"x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[s.facts["arch"]]
	if goarch == "" {
		return nil, fmt.Errorf("unsupported server architecture %q", s.facts["arch"])
	}
	if b := embeddedShim(goarch); b != nil {
		return b, nil
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == goarch {
		// Same OS/arch: upload ourselves; installed as rcc-shim, rcc runs as the
		// shim when invoked under that name.
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		return os.ReadFile(exe)
	}
	return nil, fmt.Errorf("this rcc build has no rcc-shim for linux/%s; build with scripts/build.sh", goarch)
}

// ensureShim puts this rcc's rcc-shim on the server, if it is not there
// yet (gzip-compressed when the server has gzip), and returns its sha256.
func (s *session) ensureShim() (string, error) {
	shim, err := s.shimBinary()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(shim)
	sha := hex.EncodeToString(sum[:])
	if strings.Contains(","+s.facts["shims"], ","+sha+",") {
		s.conn.Logf("rcc-shim: already on the server")
		return sha, nil
	}
	gz := s.facts["bin_gzip"] != ""
	body := shim
	if gz {
		var b bytes.Buffer
		w, _ := gzip.NewWriterLevel(&b, gzip.BestSpeed)
		w.Write(shim)
		w.Close()
		body = b.Bytes()
	}
	s.conn.Logf("rcc-shim: uploading %d KiB", len(body)>>10)
	c := s.conn.Script(false, nil, remote.Vars("CACHE", s.cacheDir(), "SHIM_SHA", sha, "GZ", remote.Bool(gz))+scripts.Get("client/upload.sh"))
	c.Stdin = bytes.NewReader(body)
	c.Stderr = os.Stderr
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("installing rcc-shim on the server: %w", err)
	}
	s.facts["shims"] += sha + ","
	return sha, nil
}

// start starts the session and runs it until Claude Code exits.
func (s *session) start() (int, error) {
	sc, err := s.startScripts()
	if err != nil {
		return 1, err
	}
	// Normally the daemon has already removed everything; this covers a
	// session that never started.
	defer func() {
		if s.ended {
			return
		}
		c := s.conn.Script(false, []string{"-o", "ConnectTimeout=10"}, sc.cleanup)
		c.Stdout, c.Stderr = s.logFile, s.logFile
		c.Run()
	}()
	if s.pipe {
		defer s.passSignals()()
	}
	s.conn.Logf("mount=%s cwd=%s extra=%q pipe=%v", s.remote, s.cwd, s.extra, s.pipe)
	// A server update may be replacing the container right now (it found no
	// session running): start the session on the new one.
	var giveUp time.Time
	for {
		var first startPipe
		code, err := s.attempt(func(isFirst bool) (io.ReadWriteCloser, error) {
			if isFirst {
				return first.open(s, sc.start)
			}
			s.log.Printf("reconnecting")
			// The network may still be half there.
			return remote.StartPipe(s.conn.Script(false, []string{"-o", "ConnectTimeout=15"}, sc.dial), s.logFile)
		})
		var se *live.StartError
		if !errors.As(err, &se) {
			return code, err
		}
		switch msg := first.message(); {
		case updating(msg):
			if giveUp.IsZero() {
				giveUp = time.Now().Add(replaceWait)
				fmt.Fprintln(os.Stderr, "rcc: a server update is replacing your container; starting the session on the new one …")
			}
			s.log.Printf("container being replaced; waiting for the new one")
			if err := s.reprobe(giveUp); err != nil {
				return 1, err
			}
			if err := s.needsExit(""); err != nil { // the update was that
				return 1, err
			}
			if _, err := s.ensureShim(); err != nil {
				return 1, err
			}
		case msg != "":
			return code, fmt.Errorf("starting the session on the server failed:\n%s", msg)
		default:
			return code, err
		}
	}
}

// startScripts are the scripts of one session on the server.
type startScripts struct{ start, dial, cleanup string }

// startScripts puts rcc-shim on the server, settles what is mounted and what
// Claude Code is told, and renders the session's scripts.
func (s *session) startScripts() (startScripts, error) {
	var none startScripts
	shimSHA, err := s.ensureShim()
	if err != nil {
		return none, err
	}
	// Files and directories the arguments name here (rewriteArgs).
	rw, err := rewriteArgs(s.cfg.ClaudeArgs, argsEnv{Cwd: s.localCwd, Run: s.run})
	if err != nil {
		return none, err
	}
	s.mcpPorts = nil
	for _, b := range rw.MCP {
		s.mcpPorts = append(s.mcpPorts, mcpLoopbackPorts(b)...)
	}
	s.files = map[string][]byte{}
	for _, f := range rw.Files {
		s.files[f.Name] = f.Content
	}
	if err := s.mounts(rw.Dirs); err != nil {
		return none, err
	}
	homeCfg := shadowHome(s.facts, s.acct, s.ccfg)
	s.conn.Logf("~/.claude in the session: %s", map[bool]string{true: "the account's config dir", false: "unchanged"}[homeCfg != ""])
	claudeArgs, notes := rw.Args, ""
	if !s.cfg.NoPrompt {
		p := localPromptInfo(s.agent.Shell())
		p.Dir, p.Extra, p.ConfigDir, p.ServerHome, p.HomeShadowed = s.remote, s.extra, s.ccfg, s.facts["home"], homeCfg != ""
		prompt := systemPrompt(p)
		var added bool
		claudeArgs, added = withSystemPrompt(claudeArgs, prompt)
		switch {
		case added:
		case rw.Append != "" && !subcommands[claudeArgs[0]]:
			s.files[rw.Append] = append([]byte(prompt+"\n\n"), s.files[rw.Append]...)
			added = true
		default:
			notes = prompt // remote-control starts sessions of its own: they read it as the managed CLAUDE.md
		}
		s.conn.Logf("system prompt appended: %v", added)
	}
	sandbox := s.facts["uid"] == "0" && !s.cfg.NoIsSandbox
	common := remote.Vars("RUN", s.run, "CACHE", s.cacheDir(), "R", s.remote, "PROF", s.prof, "CFG", s.ccfg,
		"ACCT_DIR", s.acct, "DEFCFG", s.cfg0, "HOMECFG", homeCfg, "SHIM_SHA", shimSHA, "EXTRA", strings.Join(s.extra, "\n"))
	launch := common + remote.Vars("CLAUDE", s.facts["claude"], "SANDBOX", remote.Bool(sandbox), "LOCAL_GIT", remote.Bool(!s.cfg.RemoteGit), "CWD", s.cwd,
		"RCC_CLIENT_VERSION", strings.TrimPrefix(s.cfg.Version, "v")) +
		rcbVars(s.cfg.RCB, true) + remote.Vars("RCB_GRANT", s.grant) + remote.SetArgs(claudeArgs) + scripts.Client("client/launch.sh")
	return startScripts{
		start: common + remote.Vars("LAUNCH_B64", remote.Base64(launch), "NOTES_B64", remote.Base64(notes)) +
			scripts.Client("client/session.sh"),
		dial:    common + scripts.Get("client/dial.sh"),
		cleanup: common + scripts.Get("client/cleanup.sh"),
	}, nil
}

// startPipe is the ssh session that starts the daemon, and what it says on
// stderr when that fails.
type startPipe struct {
	pipe   *remote.Pipe
	stderr bytes.Buffer // read once pipe has ended (message)
}

// open runs the start script on the ssh session the probe left waiting, or
// on a new one. Either way it goes over stdin, not on ssh's command line:
// it carries the profile's grant.
func (p *startPipe) open(s *session, script string) (io.ReadWriteCloser, error) {
	h := s.held
	s.held = nil
	if h == nil {
		var err error
		if h, err = s.conn.Hold(); err != nil {
			return nil, err
		}
	}
	var err error
	if p.pipe, err = h.Start(script, io.MultiWriter(&p.stderr, s.logFile)); err != nil {
		return nil, err
	}
	return p.pipe, nil
}

// message is what the start script said, once it has ended.
func (p *startPipe) message() string {
	if p.pipe == nil || !p.pipe.Wait(5*time.Second) {
		return ""
	}
	return strings.TrimSpace(p.stderr.String())
}

// passSignals (pipe mode) sends SIGINT, SIGTERM and SIGHUP to Claude Code as
// they are (s.signals), and rcc ends when it does. In a terminal, raw mode
// carries Ctrl-C to Claude Code.
func (s *session) passSignals() (stop func()) {
	// A closed stdout must not kill rcc (see session's tStdoutGone): caught,
	// not ignored, so that commands here keep the default.
	pipe := make(chan os.Signal, 1)
	signal.Notify(pipe, syscall.SIGPIPE)
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	names := make(chan string, 4)
	s.signals = names
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-pipe:
			case sig := <-sigs:
				select {
				case names <- map[os.Signal]string{os.Interrupt: "INT", syscall.SIGTERM: "TERM", syscall.SIGHUP: "HUP"}[sig]:
				case <-done:
					return
				}
			}
		}
	}()
	return func() {
		signal.Stop(pipe)
		signal.Stop(sigs)
		close(done)
	}
}

// updatingMark is what client/session.sh prints when a server update is
// replacing the container.
const updatingMark = "rcc-container-updating"

func updating(stderr string) bool { return strings.Contains(stderr, updatingMark) }

// replaceWait bounds the wait for a container a server update replaces.
var replaceWait = 3 * time.Minute

// reprobe waits until the server (the user's container) answers the probe
// again, then uses that connection and its facts. A signal ends the wait
// (Ctrl-C in a terminal ends rcc itself: no session holds it now).
func (s *session) reprobe(until time.Time) error {
	for {
		select {
		case <-s.hangup:
			return errStopped
		case <-s.signals:
			return errStopped
		case <-time.After(2 * time.Second):
		}
		conn, err := remote.Open(s.cfg.Target)
		if err == nil {
			c := conn.Script(false, []string{"-o", "ConnectTimeout=10"}, scripts.Get("client/probe.sh"))
			if out, err := c.Output(); err == nil {
				f := remote.ParseFacts(out)
				if s.cfg.ClaudePath != "" {
					f["claude"] = s.cfg.ClaudePath
				}
				s.conn.Close()
				s.conn, s.facts = conn, f
				return nil
			}
			conn.Close()
		}
		if time.Now().After(until) {
			return errors.New("your container did not come back after a server update; try again in a minute")
		}
	}
}

var errStopped = errors.New("stopped while waiting for your container")

// attempt is one try at starting and running the session (see start).
func (s *session) attempt(connect func(first bool) (io.ReadWriteCloser, error)) (int, error) {
	var term live.Terminal
	if !s.pipe {
		term = live.StdTerminal()
		// Ctrl-C is Claude Code's (raw mode carries it there). Caught,
		// not ignored, so that commands here keep the default.
		interrupts := make(chan os.Signal, 1)
		signal.Notify(interrupts, os.Interrupt)
		defer signal.Stop(interrupts)
	}
	env := live.PassEnv(os.Environ(), s.cfg.ClaudeEnv, s.cfg.ForwardAuth && s.cfg.RCB == nil)
	var ports []int
	var ide map[int]json.RawMessage
	if s.cfg.RCB == nil {
		ide = ideLocks(runtime.GOOS, s.localCwd)
		ports = forwards(env, s.mcpPorts, ide)
	}
	code, err := live.Run(live.ClientConfig{
		Token:      s.token,
		Connect:    connect,
		Files:      func(rw io.ReadWriteCloser) error { return fsserver.Serve(rw, s.remote) },
		Extra:      s.extra,
		ExtraFiles: func(dir string, rw io.ReadWriteCloser) error { return fsserver.Serve(rw, dir) },
		Commands:   s.agent.Serve,
		Stdin:      s.input(),
		Stdout:     os.Stdout,
		Stderr:     os.Stderr,
		Terminal:   term,
		Pipe:       s.pipe,
		NoStdin:    s.pipe && stdinTerminal(),
		Signals:    s.signals,
		Env:        env,
		Ports:      ports,
		IDE:        ide,
		RunFiles:   s.files,
		Hangup:     s.hangup,
		Logf:       s.log.Printf,
		Reconnecting: func(reason error) {
			// Nothing heard: the shared ssh connection most likely went
			// down with the session's (or is stalled with it), and new
			// ssh calls through it would wait for it until ssh gives up
			// on it. While the session's connection may yet carry on,
			// the shared one is only retired: ending it would end that
			// too. Other reasons (the server side closed the connection)
			// leave it alone.
			switch {
			case errors.Is(reason, live.ErrQuiet):
				s.conn.RetireMaster()
			case errors.Is(reason, resume.ErrSilent):
				s.conn.DropMaster()
			}
		},
	})
	s.ended = err == nil
	return code, err
}

// stdinTerminal: this process's stdin is a terminal (with pipes, Claude
// Code then gets /dev/null: it would wait for the end of its stdin).
func stdinTerminal() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

// within reports whether p is dir or inside it (sep: the path separator).
func within(p, dir, sep string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, sep)+sep)
}

// coveredOnServer are the server's directories a mount must not cover (be
// or contain): the system's, and below, the container's home, rcc's cache
// and claude's own.
var coveredOnServer = []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib64", "/proc", "/run", "/sbin", "/sys", "/tmp", "/usr", "/var"}

// mountable says why dir (server form) cannot be mounted at the same path
// on the server, or nil.
func (s *session) mountable(dir string) error {
	if strings.HasPrefix(dir, "//") { // Windows' \\server\share: no path there keeps both slashes
		return fmt.Errorf("%s is a network path, which cannot be mounted on the server: give the share a drive letter (net use), or, if it is WSL's, run remote-cc in WSL", dir)
	}
	keep := append([]string{s.facts["home"], s.cacheDir(), path.Dir(s.facts["claude"])}, coveredOnServer...)
	for _, k := range keep {
		if k != "" && k != "." && within(k, dir, "/") {
			return fmt.Errorf("%s cannot be mounted on the server: it would cover the server's %s", dir, k)
		}
	}
	for _, k := range []string{"/proc", "/sys", "/dev"} {
		if within(dir, k, "/") {
			return fmt.Errorf("%s cannot be mounted on the server", dir)
		}
	}
	return nil
}

// mounts settles what is mounted: the project directory and the
// directories the arguments name (dirs, here), none inside another. One
// that contains the project directory takes its place.
func (s *session) mounts(dirs []string) error {
	if err := s.mountable(s.remote); err != nil {
		return err
	}
	all := []string{s.remote}
	for _, d := range dirs {
		r := pathmap.ToRemote(runtime.GOOS, d)
		if err := s.mountable(r); err != nil {
			fmt.Fprintf(os.Stderr, "rcc: %v; Claude Code sees the server's\n", err)
			continue
		}
		all = append(all, r)
	}
	slices.SortFunc(all, func(a, b string) int { return len(a) - len(b) })
	var keep []string
	for _, d := range all {
		inside := false
		for _, k := range keep {
			if within(d, k, "/") {
				inside = true
				break
			}
		}
		if !inside {
			keep = append(keep, d)
		}
	}
	s.extra = nil
	for _, k := range keep {
		if within(s.remote, k, "/") && within(s.cwd, k, "/") && k != s.remote {
			s.conn.Logf("project directory %s is inside %s: mounting that", s.remote, k)
			s.remote, s.local = k, pathmap.ToLocal(runtime.GOOS, k)
		}
	}
	for _, k := range keep {
		if k != s.remote && !within(s.remote, k, "/") {
			s.extra = append(s.extra, k)
		}
	}
	return nil
}

func openLog(logf func(string, ...any)) *os.File {
	if dir, err := os.UserCacheDir(); err == nil {
		dir = filepath.Join(dir, "rcc")
		if os.MkdirAll(dir, 0o700) == nil {
			// Keep the previous session's log too: problems are often
			// reported after another session has started.
			// The log names the commands Claude Code ran here: only this
			// user may read it.
			last := filepath.Join(dir, "last.log")
			err := os.Rename(last, filepath.Join(dir, "prev.log"))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				// Windows: another session still writes it. Never
				// truncate that one; this session logs on its own.
				last = filepath.Join(dir, fmt.Sprintf("session-%d.log", os.Getpid()))
			}
			old, _ := filepath.Glob(filepath.Join(dir, "session-*.log"))
			for _, p := range old {
				if fi, err := os.Stat(p); err == nil && time.Since(fi.ModTime()) > 7*24*time.Hour {
					os.Remove(p)
				}
			}
			if f, err := os.OpenFile(last, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600); err == nil {
				f.Chmod(0o600) // an older rcc made it 0644
				logf("log file: %s", f.Name())
				return f
			}
		}
	}
	f, _ := os.CreateTemp("", "rcc-log-")
	return f
}

// claudeMissing explains a missing claude, spotting the usual mistake of
// connecting to the Docker host instead of the user's container.
func (s *session) claudeMissing() error {
	if s.facts["rccserver"] == "1" {
		return fmt.Errorf("claude is missing inside the remote-cc container; pass --claude PATH, or have the server's admin run: %s server update SERVER", remote.Prog)
	}
	return fmt.Errorf("claude was not found on %s (host %q).\n"+
		"     If this is the Docker host of a remote-cc server, connect to your container instead:\n"+
		"     use the alias that server setup or device join configured (e.g. <server>-cc).\n"+
		"     Otherwise install Claude Code there or pass --claude PATH", s.cfg.Dest, s.facts["hostname"])
}
