package deploy

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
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
		"/usr/sbin/", "").Replace(script)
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

// The gateway half of a user's own invites: at most 5 at a time, also when
// asked for at once.
func TestSelfInviteLimit(t *testing.T) {
	c := newContainer(t)
	c.write("etc/remote-cc/gateway/users", "alice\n")
	key := strings.Fields(keyA)[1]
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
