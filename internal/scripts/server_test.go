package scripts

import (
	"cmp"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fakeDocker answers the docker calls of the server scripts from files in
// $FAKE/c/<container>/<field> and $FAKE/img/<image> (running is true, false
// or looping: a container that ends again and again), and logs every
// "compose up" with its directory to $FAKE/compose.log. While
// $FAKE/compose-fails exists, compose fails with status 7 in every directory
// whose path contains that file's text; $FAKE/compose-hook is run in each
// "compose". $FAKE/mounts/<path, / as _> names the containers that mount
// <path>. $FAKE/net/<network> is there once "network create" ran; of a
// container, <container>/netmode is the network its files named when compose
// made it, and env what compose.override.yml sets; of the gateway, networks are
// those beside net, and release its image's. One with lost-network does not
// start: containers know their networks by id, not by name. $FAKE/c/<container>/evil is run
// instead of any sh the scripts start in that container: its user is root there.
const fakeDocker = `#!/bin/sh
st="$FAKE/c"
case "$1" in
compose)
  [ "$2" = version ] && exit 0
  echo "$(pwd) $*" >> "$FAKE/compose.log"
  if [ -f "$FAKE/compose-hook" ]; then . "$FAKE/compose-hook"; fi
  if [ -f "$FAKE/compose-fails" ] && pwd | grep -qF -- "$(cat "$FAKE/compose-fails")"; then exit 7; fi
  if [ "$2" = down ]; then
    case "$(pwd)" in */users/*) rm -rf "$st/rcc-$(basename "$(pwd)")" ;; */egress) ;; *) rm -rf "$st/gw" ;; esac
    exit 0
  fi
  case "$(pwd)" in */users/*) c=$st/rcc-$(basename "$(pwd)") ;; */egress) c=$st/none ;; *) c=$st/gw ;; esac
  rm -f "$c/lost-network"
  net=$(sed -n 's/^ *name: //p' compose.override.yml 2>/dev/null)
  if [ -n "$net" ] && [ ! -f "$FAKE/net/$net" ]; then echo "fake: network $net declared as external, but could not be found" >&2; exit 1; fi
  case "$(pwd)" in
  */users/*) mkdir -p "$c"; echo true > "$c/running"; echo "${net:-$(sed -n 's/^RCC_NETWORK=//p' .env)}" > "$c/netmode"
    sed -n "s/^ *\(RCC_[A-Z_]*\): '\(.*\)'\$/\1=\2/p" compose.override.yml > "$c/env" 2>/dev/null ;;
  */egress) ;;
  *) [ ! -d "$st/gw" ] || { echo "${net:-net}" > "$st/gw/networks"; echo net > "$st/gw/netmode"; echo true > "$st/gw/running"; } ;;
  esac
  exit 0 ;;
network)
  for net; do :; done
  case "$2" in
  inspect) [ -f "$FAKE/net/$net" ] || exit 1 ;;
  create) if [ -f "$FAKE/no-macvlan" ]; then echo "fake: no such driver" >&2; exit 1; fi
    mkdir -p "$FAKE/net"; echo "$*" > "$FAKE/net/$net" ;;
  connect) if [ -f "$FAKE/connect-fails" ]; then echo "fake: operation not supported" >&2; exit 1; fi
    echo "$3" >> "$st/$net/networks" ;;
  disconnect) grep -vx "$3" "$st/$net/networks" > "$FAKE/nets" || true; mv "$FAKE/nets" "$st/$net/networks" ;;
  rm) shift 2
    for net; do
      if grep -qsx "$net" "$st"/*/networks "$st"/*/netmode; then echo "fake: network $net has active endpoints" >&2; exit 1; fi
      rm -f "$FAKE/net/$net"
    done ;;
  esac
  exit 0 ;;
inspect)
  if [ "$2" = -f ]; then f=$3; c=$4; else f=""; c=$2; fi
  [ -d "$st/$c" ] || exit 1
  case "$f" in
    "") echo '[]' ;;
    *working_dir*) cat "$st/$c/wd" 2>/dev/null || true ;;
    *compose.project*) cat "$st/$c/project" 2>/dev/null || true ;;
    "{{.State.Running}}") if [ "$(cat "$st/$c/running" 2>/dev/null)" = false ]; then echo false; else echo true; fi ;;
    *State.Running*State.Restarting*) case "$(cat "$st/$c/running" 2>/dev/null)" in false) echo false false ;; looping) echo true true ;; *) echo true false ;; esac ;;
    *Config.Env*) cat "$st/$c/env" 2>/dev/null || true ;;
    *image.version*) cat "$st/$c/release" 2>/dev/null || true ;;
    *NetworkMode*) cat "$st/$c/netmode" 2>/dev/null || true ;;
    *NetworkSettings*) cat "$st/$c/networks" 2>/dev/null || true ;;
    *Mounts*) cat "$st/$c/egress" 2>/dev/null || true ;;
    "{{.Image}}") cat "$st/$c/image" ;;
    "{{.Id}}") echo "id-$c" ;;
  esac ;;
image)
  [ "$2" = inspect ] || exit 0
  cat "$FAKE/img/$(echo "$5" | tr '/:' '__')" 2>/dev/null || exit 1 ;;
ps) [ "$2 $3" != "-a --filter" ] || cat "$FAKE/mounts/$(echo "${4#volume=}" | tr / _)" 2>/dev/null || true ;;
pull) echo "$2 $3" >> "$FAKE/pull.log" ;;
start)
  if [ -f "$st/$2/lost-network" ]; then echo "fake: network 9fbad864968f not found" >&2; exit 1; fi
  echo true > "$st/$2/running" ;;
top)
  # A session daemon's process while $st/<c>/sessions is not 0.
  [ -d "$st/$2" ] || exit 1
  echo COMMAND
  [ "$(cat "$st/$2/sessions" 2>/dev/null || echo 0)" = 0 ] || echo "rcc-shim __rcc-daemon /root/.cache/rcc/run/x" ;;
exec)
  shift; in=""; [ "$1" = -i ] && { in=1; shift; }
  c=$1; shift
  case "$(cat "$st/$c/running" 2>/dev/null)" in false|looping) echo "fake: $c is not running" >&2; exit 1 ;; esac
  echo "$c $*" >> "$FAKE/exec.log"
  case "$1" in
  claude) echo 2.0.0 ;;
  test) [ ! -f "$st/$c/old-image" ] || exit 1 ;;
  ssh-keyscan) echo "127.0.0.1 ssh-ed25519 AAAA" ;;
  date) shift; date "$@" ;;
  sh)
    if [ -f "$st/$c/evil" ]; then exec sh "$st/$c/evil"; fi
    # sh -c SCRIPT [ARG0 ARGS…]: active_sessions answers from a file; other
    # scripts run here, with the container's paths moved into $st/<c>/fs
    # (never into the host dirs the tests attack).
    # claim_user claims while there are no sessions (logged to claim.log);
    # rcb_sessions answers from $st/<c>/rcb.
    script=$3; shift 3
    n=$(cat "$st/$c/sessions" 2>/dev/null || echo 0)
    case "$script" in
    *rcc-updating*)
      if [ "$n" -gt 0 ]; then echo "$n"; exit 1; fi
      echo "$c" >> "$FAKE/claim.log"; exit 0 ;;
    *'echo $r') cat "$st/$c/rcb" 2>/dev/null || echo 0; exit 0 ;;
    *"kill -0"*) echo "$n"; exit 0 ;;
    esac
    fs="$st/$c/fs"
    mkdir -p "$fs/userkeys" "$fs/sshkeys" "$fs/invites"
    [ -f "$fs/sshkeys/ssh_host_ed25519_key.pub" ] ||
      echo "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKE root@$c" > "$fs/sshkeys/ssh_host_ed25519_key.pub"
    script=$(printf '%s' "$script" | sed -e "s#/etc/remote-cc/userkeys#$fs/userkeys#g" -e "s#/etc/ssh/keys#$fs/sshkeys#g" -e "s#/etc/remote-cc/invites#$fs/invites#g" -e "s#/run/rcc-#$fs/rcc-#g")
    for a in "$@"; do
      set -- "$@" "$(printf '%s' "$a" | sed -e "s#/etc/remote-cc/userkeys#$fs/userkeys#g" -e "s#/etc/remote-cc/invites#$fs/invites#g")"
      shift
    done
    if [ -z "$in" ]; then exec sh -c "$script" "$@" < /dev/null; fi
    exec sh -c "$script" "$@" ;;
  esac ;;
esac
exit 0
`

type fakeHost struct {
	t                    *testing.T
	fake, dir, data, bin string
	sh                   string // the shell the scripts run in; $RCC_TEST_SH tries another one than this machine's sh
	stderr               string // of the last run
}

func newFakeHost(t *testing.T, users ...string) *fakeHost {
	t.Helper()
	for _, p := range []string{"sh", "flock"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("needs " + p)
		}
	}
	root := t.TempDir()
	h := &fakeHost{t: t, sh: cmp.Or(os.Getenv("RCC_TEST_SH"), "sh"), fake: filepath.Join(root, "fake"), dir: filepath.Join(root, "opt"),
		data: filepath.Join(root, "data"), bin: filepath.Join(root, "bin")}
	h.write(filepath.Join(h.bin, "docker"), fakeDocker)
	os.Chmod(filepath.Join(h.bin, "docker"), 0o755)
	h.tool("systemctl", "echo \"systemctl $*\" >> \"$FAKE/compose.log\"\n")
	h.write(filepath.Join(h.dir, "multi-user"), "")
	h.write(filepath.Join(h.dir, ".env"), "RCC_DATA="+h.data+"\nRCC_IMAGE=srv:1\nRCC_GATEWAY=gw\nRCC_NETWORK=net\nCOMPOSE_PROJECT_NAME=net\n")
	h.write(filepath.Join(h.dir, "compose.yml"), "gw compose\n")
	h.write(filepath.Join(h.data, "gateway/etc/users"), strings.Join(users, "\n")+"\n")
	h.write(filepath.Join(h.fake, "img/srv_1"), "sha:1")
	h.container("gw", map[string]string{"image": "sha:1", "wd": h.dir, "netmode": "net\n", "networks": "net\n"})
	for _, u := range users {
		h.write(filepath.Join(h.dir, "users", u, "compose.yml"), "user compose\n")
		h.write(filepath.Join(h.dir, "users", u, ".env"), "RCC_NAME=rcc-"+u+"\nRCC_NETWORK=net\nCOMPOSE_PROJECT_NAME=rcc-"+u+"\n")
		h.container("rcc-"+u, map[string]string{"image": "sha:1", "project": "rcc-" + u,
			"wd": filepath.Join(h.dir, "users", u), "egress": h.egressDir(u)})
	}
	return h
}

func (h *fakeHost) egressDir(u string) string { return filepath.Join(h.data, "egress/users", u) }

func (h *fakeHost) write(p, s string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func (h *fakeHost) read(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

func (h *fakeHost) container(name string, fields map[string]string) {
	for k, v := range fields {
		h.write(filepath.Join(h.fake, "c", name, k), v)
	}
}

// run runs a server script with params as env.
func (h *fakeHost) run(name, stdin string, params ...string) (string, error) {
	h.t.Helper()
	os.Remove(filepath.Join(h.fake, "compose.log"))
	cmd := h.command(name, params...)
	cmd.Stdin = strings.NewReader(stdin)
	var errb strings.Builder
	cmd.Stderr = &errb
	out, err := cmd.Output()
	h.stderr = errb.String()
	if err != nil {
		h.t.Logf("stderr: %s", h.stderr)
	}
	return string(out), err
}

// command is a server script (as root.sh would run it: set -e) with params as env.
func (h *fakeHost) command(name string, params ...string) *exec.Cmd {
	args := []string{h.sh, "-c", "set -e\n" + Join("lib/docker.sh", name)}
	if h.sh == "busybox" {
		args = slices.Insert(args, 1, "sh")
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = append(os.Environ(), "PATH="+h.bin+":"+os.Getenv("PATH"), "FAKE="+h.fake, "DIR="+h.dir)
	cmd.Env = append(cmd.Env, params...)
	return cmd
}

// tool puts a stand-in for the program name first in the scripts' PATH.
func (h *fakeHost) tool(name, script string) {
	h.t.Helper()
	p := filepath.Join(h.bin, name)
	h.write(p, "#!/bin/sh\n"+script)
	if err := os.Chmod(p, 0o755); err != nil {
		h.t.Fatal(err)
	}
}

func (h *fakeHost) composeLog() string { return h.read(filepath.Join(h.fake, "compose.log")) }

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func updateParams() []string {
	return []string{"IMAGE=", "FORCE=0", "COMPOSE_GW_B64=" + b64("gw compose\n"),
		"COMPOSE_USER_B64=" + b64("user compose\n"), "COMPOSE_EGRESS_B64=" + b64("egress compose\n")}
}

func TestUpdateFixesEgressDirEvenWhenUpToDate(t *testing.T) {
	h := newFakeHost(t, "alice", "bob")
	// bob's .env names a dir the egress host never serves (an older setup).
	h.write(filepath.Join(h.dir, "users/bob/.env"), h.read(filepath.Join(h.dir, "users/bob/.env"))+"RCC_EGRESS_DIR=/var/lib/remote-cc/egress/none\n")
	out, err := h.run("server/update.sh", "", updateParams()...)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "uptodate=1") || h.composeLog() != "" {
		t.Fatalf("want up to date without compose, got %q / %q", out, h.composeLog())
	}
	for _, u := range []string{"alice", "bob"} {
		env := h.read(filepath.Join(h.dir, "users", u, ".env"))
		if strings.Count(env, "RCC_EGRESS_DIR=") != 1 || !strings.Contains(env, "RCC_EGRESS_DIR="+h.egressDir(u)+"\n") {
			t.Errorf("%s .env: %q", u, env)
		}
		if fi, err := os.Stat(h.egressDir(u)); err != nil || !fi.IsDir() {
			t.Errorf("%s egress dir missing", u)
		}
	}
}

func TestUpdateRecreatesUserWithWrongEgressMount(t *testing.T) {
	h := newFakeHost(t, "alice", "bob")
	h.container("rcc-bob", map[string]string{"egress": "/var/lib/remote-cc/egress/none"})
	out, err := h.run("server/update.sh", "", updateParams()...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "uptodate=1") || !strings.Contains(h.composeLog(), filepath.Join(h.dir, "users/bob")+" compose up") {
		t.Fatalf("bob not recreated: %q / %q", out, h.composeLog())
	}
}

func egressHost(t *testing.T, h *fakeHost, imageID string) {
	h.write(filepath.Join(h.dir, "egress/.env"), "RCC_EGRESS_NAME=net-egress\nRCC_EGRESS_DATA="+h.data+"/egress\nRCC_EGRESS_RCB_URL=https://rcb\nRCC_EGRESS_IMAGE=eg:latest\nCOMPOSE_PROJECT_NAME=net-egress\n")
	h.write(filepath.Join(h.dir, "egress/token"), "rcch_old\n")
	h.write(filepath.Join(h.dir, "egress/compose.yml"), "egress compose\n")
	h.write(filepath.Join(h.fake, "img/eg_latest"), imageID)
	h.container("net-egress", map[string]string{"image": "sha:e1", "wd": filepath.Join(h.dir, "egress")})
}

func TestUpdateEgressHost(t *testing.T) {
	h := newFakeHost(t, "alice")
	egressHost(t, h, "sha:e1")
	out, err := h.run("server/update.sh", "", updateParams()...)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "uptodate=1") || !strings.Contains(h.read(filepath.Join(h.fake, "pull.log")), "eg:latest") {
		t.Fatalf("unchanged egress: %q, pulls %q", out, h.read(filepath.Join(h.fake, "pull.log")))
	}
	// A newer :latest was pulled: only the egress host is recreated, with its
	// token and .env kept.
	h.write(filepath.Join(h.fake, "img/eg_latest"), "sha:e2")
	env := h.read(filepath.Join(h.dir, "egress/.env"))
	out, err = h.run("server/update.sh", "", updateParams()...)
	if err != nil {
		t.Fatal(err)
	}
	log := h.composeLog()
	if !strings.Contains(out, "egress=updated") || !strings.Contains(log, filepath.Join(h.dir, "egress")+" compose up -d --pull missing --quiet-pull --force-recreate") {
		t.Fatalf("egress not recreated: %q / %q", out, log)
	}
	if h.read(filepath.Join(h.dir, "egress/token")) != "rcch_old\n" || h.read(filepath.Join(h.dir, "egress/.env")) != env {
		t.Fatal("update changed the egress token or .env")
	}
	// A session without --rcb does not need it.
	h.container("net-egress", map[string]string{"image": "sha:e2"})
	h.write(filepath.Join(h.fake, "img/eg_latest"), "sha:e3")
	h.write(filepath.Join(h.fake, "c/rcc-alice/sessions"), "1\n")
	if out, err := h.run("server/update.sh", "", updateParams()...); err != nil || !strings.Contains(out, "egress=updated") {
		t.Fatalf("egress host not updated during a plain session: %q", out)
	}
	// An --rcb session defers it; the update still succeeds.
	h.container("net-egress", map[string]string{"image": "sha:e3"})
	h.write(filepath.Join(h.fake, "img/eg_latest"), "sha:e4")
	h.write(filepath.Join(h.fake, "c/rcc-alice/rcb"), "1\n")
	out, err = h.run("server/update.sh", "", updateParams()...)
	if err != nil || !strings.Contains(out, "egress=pending(1)") || strings.Contains(h.composeLog(), "egress") {
		t.Fatalf("egress host recreated during an --rcb session: %q / %q", out, h.composeLog())
	}
	if _, err := os.Stat(filepath.Join(h.dir, "egress/update-pending")); err != nil {
		t.Fatal("egress host not marked pending")
	}
}

func egressParams() []string {
	return []string{"URL=https://rcb", "EIMAGE=eg:latest", "COMPOSE_B64=" + b64("egress compose\n"),
		"COMPOSE_USER_B64=" + b64("user compose\n")}
}

func TestEgressRecreatesOnlyOnChange(t *testing.T) {
	h := newFakeHost(t, "alice")
	egressHost(t, h, "sha:e1")
	// Same token, image, compose and .env: left running.
	h.run("server/egress.sh", "rcch_old\n", egressParams()...) // writes the current .env
	out, err := h.run("server/egress.sh", "rcch_old\n", egressParams()...)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "recreated=1") || h.composeLog() != "" {
		t.Fatalf("recreated an unchanged egress host: %q / %q", out, h.composeLog())
	}
	// A newer image behind the tag, then a new token: recreated each time.
	h.write(filepath.Join(h.fake, "img/eg_latest"), "sha:e2")
	if out, _ := h.run("server/egress.sh", "rcch_old\n", egressParams()...); !strings.Contains(out, "recreated=1") {
		t.Fatalf("new image not picked up: %q", out)
	}
	h.container("net-egress", map[string]string{"image": "sha:e2"})
	if out, _ := h.run("server/egress.sh", "rcch_new\n", egressParams()...); !strings.Contains(out, "recreated=1") {
		t.Fatalf("new token not picked up: %q", out)
	}
}

func TestEgressAttachesByMountSource(t *testing.T) {
	h := newFakeHost(t, "alice", "bob")
	egressHost(t, h, "sha:e1")
	// bob's container has the mount, but of a dir shared with nobody's socket.
	h.container("rcc-bob", map[string]string{"egress": "/var/lib/remote-cc/egress/none"})
	h.write(filepath.Join(h.dir, "users/bob/.env"), h.read(filepath.Join(h.dir, "users/bob/.env"))+"RCC_EGRESS_DIR=/var/lib/remote-cc/egress/none\n")
	out, err := h.run("server/egress.sh", "rcch_old\n", egressParams()...)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "attached= bob\n") {
		t.Fatalf("bob not attached: %q", out)
	}
	if env := h.read(filepath.Join(h.dir, "users/bob/.env")); strings.Count(env, "RCC_EGRESS_DIR=") != 1 || !strings.Contains(env, "RCC_EGRESS_DIR="+h.egressDir("bob")+"\n") {
		t.Fatalf("bob .env: %q", env)
	}
	if strings.Contains(h.composeLog(), "users/alice") {
		t.Fatal("alice recreated though her mount was right")
	}
}

func TestAuthCleansUpAndKeepsStatus(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	root := t.TempDir()
	bin, tmp := filepath.Join(root, "bin"), filepath.Join(root, "tmp")
	os.MkdirAll(bin, 0o755)
	os.MkdirAll(tmp, 0o755)
	stub := func(name, body string) string {
		p := filepath.Join(bin, name)
		os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755)
		return p
	}
	stub("unshare", "shift 3; exec \"$@\"\n")
	shim := stub("shim", "shift 2; exec \"$@\"\n")
	// claude: the resolver dir exists while it runs; a ^C reaching the
	// shell too must not make it skip the cleanup. (Were the shell exec'd
	// away, PPID would be this test.)
	claude := stub("claude", "[ -d \"$(dirname \"$RCC_EGRESS_RESOLV\")\" ] || exit 99\n"+
		"[ \"$PPID\" = \"$TEST_PID\" ] || kill -INT $PPID\nsleep 0.2\nexit 7\n")
	run := func(extra ...string) int {
		cmd := exec.Command("sh", "-c", Client("client/auth.sh"))
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "TMPDIR="+tmp, "CLAUDE="+claude, "SHIM="+shim, "ACCT_DIR=",
			"TEST_PID="+strconv.Itoa(os.Getpid()))
		cmd.Env = append(cmd.Env, extra...)
		err := cmd.Run()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return 0
	}
	if code := run("RCB_NODE=n1"); code != 7 {
		t.Fatalf("exit %d, want claude's 7", code)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "rcc-auth.*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	stub("claude", "exit 3\n")
	if code := run(); code != 3 {
		t.Fatalf("without a node: exit %d, want 3", code)
	}
}
