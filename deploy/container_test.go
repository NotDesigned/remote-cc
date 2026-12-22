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
	s := strings.NewReplacer("/etc/remote-cc", c.dir+"/etc/remote-cc", "/run/", c.dir+"/run/").Replace(string(b))
	cmd := exec.Command("sh", append([]string{"-c", s, script}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(c.dir, "bin")+":"+os.Getenv("PATH"))
	return cmd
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
