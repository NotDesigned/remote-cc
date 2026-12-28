package deploy

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	keyA = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMaUqq7Jwb3cQ8BLc1cmqXEx2lrnm3w6LOCwH8xBRdF"
	keyB = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBBBUqq7Jwb3cQ8BLc1cmqXEx2lrnm3w6LOCwH8xBRdB"
)

// container is a stand-in for a container's file system.
type container struct {
	t   *testing.T
	dir string
}

func newContainer(t *testing.T) *container {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("needs flock")
	}
	c := &container{t, t.TempDir()}
	for _, d := range []string{"etc/remote-cc/userkeys", "etc/remote-cc/invites", "etc/remote-cc/gateway", "run", "bin"} {
		if err := os.MkdirAll(filepath.Join(c.dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func (c *container) write(p, s string) {
	if err := os.WriteFile(filepath.Join(c.dir, p), []byte(s), 0o755); err != nil {
		c.t.Fatal(err)
	}
}

func (c *container) read(p string) string {
	b, _ := os.ReadFile(filepath.Join(c.dir, p))
	return string(b)
}

// command runs one of the image's scripts with the container's paths moved
// into dir.
func (c *container) command(script string, args ...string) *exec.Cmd {
	c.t.Helper()
	b, err := os.ReadFile(script)
	if err != nil {
		c.t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{"-c", c.inside(string(b)), script}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(c.dir, "bin")+":"+os.Getenv("PATH"))
	return cmd
}

// inside is a script with the container's paths moved into dir.
func (c *container) inside(script string) string {
	return strings.NewReplacer("/etc/remote-cc", c.dir+"/etc/remote-cc", "/run/", c.dir+"/run/", "/etc/ssh/", c.dir+"/etc/ssh/",
		"/usr/local/bin/", c.dir+"/bin/", "/usr/sbin/", "").Replace(script)
}

// newGateway is a container that runs the gateway: rcc-gateway-sync itself,
// and stand-ins for the accounts and sshd, which answer as Debian's do.
func newGateway(t *testing.T, users string) *container {
	c := newContainer(t)
	for _, d := range []string{"etc/ssh/keys", "etc/remote-cc/keys"} {
		if err := os.MkdirAll(filepath.Join(c.dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{"ed25519", "ecdsa", "rsa"} {
		c.write("etc/ssh/keys/ssh_host_"+k+"_key", "key\n")
	}
	c.write("etc/ssh/keys/ssh_host_ed25519_key.pub", "ssh-ed25519 AAAA\n")
	c.write("etc/remote-cc/gateway/users", users)
	c.write("etc/passwd", "root:*:0:0:root:/root:/bin/bash\ngames:*:5:60:games:/usr/games:/usr/sbin/nologin\n")
	c.write("bin/id", "#!/bin/sh\ngrep \"^$1:\" "+c.dir+"/etc/passwd\n")
	c.write("bin/getent", "#!/bin/sh\n[ $# = 2 ] || exec cat "+c.dir+"/etc/passwd\ngrep \"^$2:\" "+c.dir+"/etc/passwd\n")
	c.write("etc/group", "root:x:0:\nstaff:x:50:\ngames:x:60:\nnogroup:x:65534:\n")
	c.write("bin/useradd", `#!/bin/sh
for name; do :; done
case " $* " in
*" -g "*) ;;
*) if grep -q "^$name:" `+c.dir+`/etc/group; then
     echo "useradd: group $name exists - if you want to add this user to that group, use -g." >&2; exit 9
   fi ;;
esac
echo "$name:*:2000:65534::/:/bin/sh" >> `+c.dir+`/etc/passwd
`)
	c.write("bin/usermod", "#!/bin/sh\nfor name; do :; done\n[ $name != root ] || { echo 'usermod: user root is currently used by process 1' >&2; exit 8; }\n")
	c.write("bin/sshd", "#!/bin/sh\n[ \"$1\" = -t ] || echo started > "+c.dir+"/sshd\n")
	sync, _ := os.ReadFile("rcc-gateway-sync")
	c.write("bin/rcc-gateway-sync", c.inside(string(sync)))
	return c
}

// start runs the container's entrypoint and reports what it printed, and
// whether it got as far as sshd.
func (c *container) start() (string, bool) {
	os.Remove(filepath.Join(c.dir, "sshd"))
	cmd := c.command("entrypoint.sh")
	cmd.Env = append(cmd.Env, "RCC_ROLE=gateway")
	out, _ := cmd.CombinedOutput()
	return string(out), c.read("sshd") != ""
}

// Docker starts a gateway that was killed, or whose host lost power, with the
// files it had: the pid file of the sshd that is gone names nobody, or, as a
// container's pids are the same each time, the entrypoint itself.
func TestGatewayStartsAfterUncleanStop(t *testing.T) {
	c := newGateway(t, "alice\n")
	c.write("run/sshd-gateway.pid", "999999999\n")
	if out, ok := c.start(); !ok {
		t.Errorf("a pid of nobody: %s", out)
	}
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	c.write("run/sshd-gateway.pid", fmt.Sprintln(other.Process.Pid))
	out, ok := c.start()
	other.Process.Signal(syscall.SIGTERM)
	if err := other.Wait(); !ok || err.Error() != "signal: terminated" {
		t.Errorf("a pid that is somebody else's now: %v, sshd started %v: %s", err, ok, out)
	}
}

// A name that Debian's accounts and groups have too must not cost the other
// users their gateway.
func TestGatewayAccounts(t *testing.T) {
	c := newGateway(t, "alice\nstaff\nroot\ngames\nbob\n")
	out, ok := c.start()
	rules := c.read("etc/ssh/sshd_gateway_users.conf")
	for _, u := range []string{"alice", "staff", "games", "bob"} {
		if !strings.Contains(rules, "Match User "+u+"\n    PermitOpen rcc-"+u+":22\n") || !strings.Contains(c.read("etc/passwd"), "\n"+u+":") {
			t.Errorf("%s has no account", u)
		}
	}
	if !ok || strings.Contains(rules, "root") || !strings.Contains(out, "'root'") {
		t.Errorf("sshd started %v: %s", ok, out)
	}
}

const userKeys = "etc/remote-cc/userkeys/authorized_keys"

func inviteLine(id string) string {
	return `restrict,command="/usr/local/bin/rcc-enroll ` + id + `" ` + keyA + " rcc-invite-" + id + "\n"
}

// An invite enrolls one key, whatever its holder does: a connection opened
// first and kept open must not enroll another one later.
func TestInviteEnrollsOnce(t *testing.T) {
	c := newContainer(t)
	c.write(userKeys, inviteLine("0123"))
	held := c.command("rcc-enroll", "0123")
	in, err := held.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := held.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // it waits for its key
	owner := c.command("rcc-enroll", "0123")
	owner.Stdin = strings.NewReader(keyA + " laptop\n")
	if out, err := owner.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	io.WriteString(in, keyB+" thief\n")
	in.Close()
	if held.Wait() == nil || c.read(userKeys) != keyA+" laptop\n" {
		t.Errorf("the used invite enrolled another key: %q", c.read(userKeys))
	}
}

// An invite that expired while its holder kept the connection open.
func TestExpiredInvite(t *testing.T) {
	c := newContainer(t)
	line := strings.Replace(inviteLine("0123"), "restrict,", `restrict,expiry-time="202001010000",`, 1)
	c.write(userKeys, line)
	cmd := c.command("rcc-enroll", "0123")
	cmd.Stdin = strings.NewReader(keyA + " laptop\n")
	if out, err := cmd.CombinedOutput(); err == nil || c.read(userKeys) != line {
		t.Errorf("enrolled: %s %q", out, c.read(userKeys))
	}
}

// Devices that join at the same moment are all enrolled.
func TestEnrollAtOnce(t *testing.T) {
	c := newContainer(t)
	mktemp, _ := exec.LookPath("mktemp")
	c.write("bin/mktemp", "#!/bin/sh\nt=$("+mktemp+" \"$@\"); echo \"$t\"; sleep 0.1\n") // widens the race
	c.write("bin/mv", "#!/bin/sh\nsleep 0.1; exec /bin/mv \"$@\"\n")
	var lines strings.Builder
	for i := range 4 {
		lines.WriteString(inviteLine(fmt.Sprint(i)))
	}
	c.write(userKeys, lines.String())
	var wg sync.WaitGroup
	for i := range 4 {
		cmd := c.command("rcc-enroll", fmt.Sprint(i))
		cmd.Stdin = strings.NewReader(fmt.Sprintf("%s device%d\n", keyB, i))
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%d: %v %s", i, err, out)
			}
		}()
	}
	wg.Wait()
	for i := range 4 {
		if keys := c.read(userKeys); !strings.Contains(keys, fmt.Sprintf(" device%d\n", i)) || strings.Contains(keys, "rcc-invite") {
			t.Errorf("device %d: %q", i, keys)
		}
	}
}

// shareKeys gives the gateway the key file of the user's container, as the
// server's mounts do.
func (c *container) shareKeys(user string) {
	os.MkdirAll(filepath.Join(c.dir, "etc/remote-cc/keys"), 0o755)
	if err := os.Symlink("../userkeys", filepath.Join(c.dir, "etc/remote-cc/keys", user)); err != nil {
		c.t.Fatal(err)
	}
}

// Invites that were used, or withdrawn with device remove, make room for new
// ones; and they cannot pile up without end.
func TestUsedInvitesDoNotCount(t *testing.T) {
	c := newContainer(t)
	c.write("etc/remote-cc/gateway/users", "alice\n")
	c.shareKeys("alice")
	invite := func(i int) error {
		cmd := c.command("rcc-self-invite", "ssh-ed25519", strings.Fields(keyA)[1], fmt.Sprintf("%016x", i), "2")
		cmd.Env = append(cmd.Env, "SUDO_USER=alice")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		c.write(userKeys, c.read(userKeys)+inviteLine(fmt.Sprintf("%016x", i)))
		return nil
	}
	for i := range 8 {
		if err := invite(i); err != nil {
			t.Fatalf("invite %d, after as many were used: %v", i+1, err)
		}
		join := c.command("rcc-enroll", fmt.Sprintf("%016x", i))
		join.Stdin = strings.NewReader(keyB + " device\n")
		if out, err := join.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	for i := range 5 {
		if err := invite(100 + i); err != nil {
			t.Fatal(err)
		}
	}
	if err := invite(200); err == nil || !strings.Contains(err.Error(), "5 invites") {
		t.Errorf("a sixth unused invite: %v", err)
	}
	n := 0
	for ; n < 100; n++ {
		c.write(userKeys, keyB+" device\n")
		if invite(300+n) != nil {
			break
		}
	}
	if n < 20 || n == 100 {
		t.Errorf("%d more, all used at once", n)
	}
	// The user's own file must not hold up the gateway.
	os.Remove(filepath.Join(c.dir, userKeys))
	if err := exec.Command("mkfifo", filepath.Join(c.dir, userKeys)).Run(); err != nil {
		t.Skip("needs mkfifo")
	}
	start := time.Now()
	cmd := c.command("rcc-self-invite", "ssh-ed25519", strings.Fields(keyA)[1], "0123456789abcdef", "2")
	cmd.Env = append(cmd.Env, "SUDO_USER=alice")
	cmd.Run()
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("waited %v for a key file that is a pipe", d)
	}
}

// The gateway half of a user's own invites: at most 5 at a time, also when
// asked for at once.
func TestSelfInviteLimit(t *testing.T) {
	c := newContainer(t)
	c.write("etc/remote-cc/gateway/users", "alice\n")
	key := strings.Fields(keyA)[1]
	var halves strings.Builder // the other ones, in alice's container
	for i := range 12 {
		halves.WriteString(inviteLine(fmt.Sprintf("%016x", i)))
	}
	c.shareKeys("alice")
	c.write(userKeys, halves.String())
	var wg sync.WaitGroup
	for i := range 12 {
		cmd := c.command("rcc-self-invite", "ssh-ed25519", key, fmt.Sprintf("%016x", i), "2")
		cmd.Env = append(cmd.Env, "SUDO_USER=alice")
		wg.Add(1)
		go func() { defer wg.Done(); cmd.Run() }()
	}
	wg.Wait()
	got := c.read("etc/remote-cc/invites/alice")
	if n := strings.Count(got, " rcc-invite-"); n != 5 {
		t.Errorf("%d invites pending", n)
	}
	for _, l := range strings.Split(strings.TrimSpace(got), "\n") {
		if !strings.HasPrefix(l, `restrict,port-forwarding,permitopen="rcc-alice:22",expiry-time="`) {
			t.Errorf("line %q", l)
		}
	}
	// Only for a listed caller, and only for plain values.
	for _, bad := range [][]string{{"mallory", key, "0123456789abcdef", "2"}, {"alice", key, "x", "2"}, {"alice", key, "0123456789abcdef", "169"}, {"alice", "AAAA", "0123456789abcdef", "2"}} {
		cmd := c.command("rcc-self-invite", "ssh-ed25519", bad[1], bad[2], bad[3])
		cmd.Env = append(cmd.Env, "SUDO_USER="+bad[0])
		if out, err := cmd.CombinedOutput(); err == nil || bytes.Contains(out, []byte("exp=")) {
			t.Errorf("%v accepted", bad)
		}
	}
}

// sshd serves the gateway's own configuration to ssh run by this test: run
// logs in as the current user with the key file key.
func (c *container) sshd() (run func(key, command string) (string, error)) {
	sshd, err := exec.LookPath("/usr/sbin/sshd")
	if err != nil || os.Getuid() == 0 {
		c.t.Skip("needs sshd, and a user it lets in")
	}
	host := filepath.Join(c.dir, "etc/ssh/keys/ssh_host_ed25519_key")
	os.Remove(host)
	c.write("etc/ssh/rcc_gateway_hostkey.pub", c.keygen(host)+"\n")
	for _, f := range []string{"rcc-gateway-cmd", "rcc-self-invite"} {
		b, _ := os.ReadFile(f)
		c.write("bin/"+f, c.inside(string(b)))
	}
	// As sudo of the image does it, for this one program.
	c.write("bin/sudo", "#!/bin/sh\nshift\nSUDO_USER=$(id -un) exec \"$@\"\n")
	b, _ := os.ReadFile("sshd_gateway_config")
	conf := strings.NewReplacer("ForceCommand ", "ForceCommand PATH="+c.dir+"/bin:$PATH ", "UsePAM yes", "UsePAM no\nStrictModes no").Replace(c.inside(string(b)))
	c.write("etc/ssh/sshd_gateway_config", conf)
	c.write("etc/ssh/sshd_gateway_users.conf", "")
	return func(key, command string) (string, error) {
		out, err := exec.Command("ssh", "-F", "none", "-i", key, "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "-o", "BatchMode=yes",
			"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
			"-o", "ProxyCommand="+sshd+" -i -f "+c.dir+"/etc/ssh/sshd_gateway_config 2>/dev/null", "gateway", command).CombinedOutput()
		return string(out), err
	}
}

// keygen makes a key pair in file and returns the public half, without its comment.
func (c *container) keygen(file string) string {
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", file).CombinedOutput(); err != nil {
		c.t.Skipf("ssh-keygen: %v %s", err, out)
	}
	b, _ := os.ReadFile(file + ".pub")
	return strings.Join(strings.Fields(string(b))[:2], " ")
}

// The key of an invite, used or not, gets nobody another invite: that one
// could get the next, and an invite would last for ever.
func TestOnlyDevicesInvite(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	c := newContainer(t)
	c.write("etc/remote-cc/gateway/users", me.Username+"\n")
	for _, d := range []string{"etc/ssh/keys", "etc/remote-cc/keys/" + me.Username} {
		os.MkdirAll(filepath.Join(c.dir, d), 0o755)
	}
	run := c.sshd()
	device, invite := filepath.Join(c.dir, "device"), filepath.Join(c.dir, "invite")
	keys := "etc/remote-cc/keys/" + me.Username + "/authorized_keys"
	enrolled := `from="*" ` + c.keygen(device) + " laptop\n"
	pub := c.keygen(invite)
	c.write("etc/remote-cc/invites/"+me.Username, `restrict,port-forwarding,permitopen="rcc-alice:22" `+pub+" rcc-invite-0123456789abcdef\n")
	c.write(keys, enrolled+`restrict,command="/usr/local/bin/rcc-enroll 0123456789abcdef" `+pub+" rcc-invite-0123456789abcdef\n")

	ask := "invite " + keyB + " 00000000000000aa 168"
	if out, err := run(invite, "hostkey"); err != nil {
		t.Fatalf("the invite's key does not get in: %v %s", err, out)
	}
	if out, err := run(invite, ask); err == nil {
		t.Errorf("an unused invite made another one: %s", out)
	}
	c.write(keys, enrolled)
	if out, err := run(invite, ask); err == nil || strings.Contains(c.read("etc/remote-cc/invites/"+me.Username), "00aa") {
		t.Errorf("a used invite made another one: %s", out)
	}
	if out, err := run(device, ask); err != nil || !strings.Contains(out, "exp=") {
		t.Errorf("a device could not invite another: %v %s", err, out)
	}
}

// rcc-claude turns away the sessions of a remote-cc that is too old or, up to
// 0.12, says no version, and nothing else.
func TestClaudeChecksVersion(t *testing.T) {
	c := newContainer(t)
	c.write("bin/claude", "#!/bin/sh\necho \"ran: $*\"\n")
	script, err := os.ReadFile("rcc-claude")
	if err != nil {
		t.Fatal(err)
	}
	gate := strings.ReplaceAll(c.inside(string(script)), "/proc/1/environ", c.dir+"/environ")
	run := func(env []string, args ...string) string {
		cmd := exec.Command("sh", append([]string{"-c", gate, "claude"}, args...)...)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	session := func(version string) []string { return []string{"RCC_SOCK=unix:/x", "RCC_CLIENT_VERSION=" + version} }
	const ran = "ran: -p a  b\n"
	c.write("environ", "PATH=/bin\x00")
	if out := run(session(""), "-p", "a  b"); out != ran {
		t.Errorf("no version required: %q", out)
	}
	c.write("environ", "PATH=/bin\x00RCC_REQUIRE_VERSION=0.13.2\x00")
	for version, says := range map[string]string{"": "an older one", "0.13.1": "0.13.1", "0.9.10": "0.9.10",
		"0.13.2": "", "0.13.10": "", "1.0.0": "", "dev": "", "0.12.0-3-gabcdef0": ""} {
		out := run(session(version), "-p", "a  b")
		if says == "" && out != ran || says != "" && !strings.Contains(out, "needs remote-cc 0.13.2 or newer, and this computer has "+says+"; run: remote-cc update") {
			t.Errorf("version %q: %q", version, out)
		}
	}
	if out := run(session(""), "auth", "status"); out != "ran: auth status\n" {
		t.Errorf("the account check of a session with --rcb: %q", out)
	}
	if out := run(nil, "--version"); out != "ran: --version\n" {
		t.Errorf("not in a session: %q", out)
	}
	os.Remove(filepath.Join(c.dir, "environ"))
	if out := run(session(""), "-p", "a  b"); out != ran {
		t.Errorf("without /proc/1/environ: %q", out)
	}
	// While the container waits to be replaced, /run has the newer word.
	c.write("run/rcc-require-version", "0.13.1\n")
	if out := run(session("0.13.1"), "-p", "a  b"); out != ran {
		t.Errorf("lowered: %q", out)
	}
	c.write("run/rcc-require-version", "")
	if out := run(session(""), "-p", "a  b"); out != ran {
		t.Errorf("taken back: %q", out)
	}
}

// The rule for user names is written in four languages; every program that
// makes a path or a config line of a name must apply the same one.
// (internal/scripts tests lib/docker.sh's valid_name against sshconf.)
func TestUserNameRule(t *testing.T) {
	const rule = `^[a-z][a-z0-9-]{0,30}$`
	for _, f := range []string{"rcc-gateway-sync", "rcc-self-invite", "../internal/sshconf/sshconf.go", "../internal/egress/sockets.go"} {
		if b, err := os.ReadFile(f); err != nil || !bytes.Contains(b, []byte(rule)) {
			t.Errorf("%s does not check names with %s (%v)", f, rule, err)
		}
	}
}
