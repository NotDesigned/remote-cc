package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"remote-cc/internal/sshconf"
)

// What the scripts, as root on the host, must withstand: containers whose
// root is a user, runs cut short, and two admins at once.

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// What a user's container prints is data: never evaluated (bash's arithmetic
// runs a[$(command)]), never a reason to stop, never a second line of facts.
func TestContainerOutputIsData(t *testing.T) {
	for _, shell := range []string{"sh", "bash"} {
		if _, err := exec.LookPath(shell); err != nil {
			continue
		}
		t.Run(shell, func(t *testing.T) {
			h := newFakeHost(t, "alice", "bob")
			h.sh = shell
			egressHost(t, h, "sha:e2")
			pwned := filepath.Join(h.fake, "pwned")
			for _, evil := range []string{`x[$(touch ` + pwned + `)]`, `08`, `1 2`, "3\ngwkey=evil", "\x1b[2J"} {
				h.write(filepath.Join(h.fake, "c/rcc-alice/evil"), "cat <<'E'\n"+evil+"\nE\n")
				h.container("net-egress", map[string]string{"image": "sha:e1"})
				out, err := h.run("server/update.sh", "", updateParams()...)
				if err != nil || !strings.Contains(out, "egress=") {
					t.Errorf("%q: alice stopped the update: %v %q", evil, err, out)
				}
				list, err := h.run("server/user-list.sh", "")
				if err != nil || strings.Contains(out+list, "evil") || strings.Contains(out+list, "\x1b") {
					t.Errorf("%q reached the admin: %v %q %q", evil, err, out, list)
				}
				if exists(pwned) {
					t.Fatalf("%q ran on the host", evil)
				}
			}
		})
	}
}

// A user's container that never answers holds up nobody else.
func TestHungContainer(t *testing.T) {
	h := newFakeHost(t, "alice", "bob")
	real, err := exec.LookPath("timeout")
	if err != nil {
		t.Skip("needs timeout")
	}
	h.tool("timeout", "shift; exec "+real+" 0.3 \"$@\"\n")
	h.write(filepath.Join(h.fake, "c/rcc-alice/evil"), "exec sleep 20\n")
	newImage(h)
	start := time.Now()
	out, err := h.run("server/update.sh", "", updateParams()...)
	if err != nil || !strings.Contains(out, "updated=bob\n") || !strings.Contains(out, "pending=alice(?)\n") {
		t.Errorf("update: %v %q", err, out)
	}
	if out, err := h.run("server/user-list.sh", ""); err != nil || !strings.Contains(out, "user=bob|") {
		t.Errorf("list: %v %q", err, out)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Errorf("took %v", d)
	}
}

// The scripts accept exactly the user names the CLI does.
func TestValidName(t *testing.T) {
	for _, name := range []string{"a", "alice-2", strings.Repeat("a", 31), strings.Repeat("a", 32), "", "Alice",
		"root", "staff", "2a", "-a", "a_b", "a b", "../x", "alice\n../../etc", "x\n", "é"} {
		want := sshconf.ValidUser(name) == nil
		cmd := exec.Command("sh", "-c", "docker() { :; }\n"+Get("lib/docker.sh")+"\nvalid_name \"$1\"", "sh", name)
		if got := cmd.Run() == nil; got != want {
			t.Errorf("%q: %v, want %v", name, got, want)
		}
	}
}

// An image nobody can get changes nothing: not the gateway's settings, not
// the users'.
func TestUpdateToMissingImageChangesNothing(t *testing.T) {
	h := newFakeHost(t, "alice")
	p := updateParams()
	p[0] = "IMAGE=srv:typo"
	if out, err := h.run("server/update.sh", "", p...); err == nil {
		t.Errorf("succeeded: %q", out)
	}
	for _, f := range []string{".env", "users/alice/.env"} {
		if strings.Contains(h.read(filepath.Join(h.dir, f)), "typo") {
			t.Errorf("%s now names an image that does not exist", f)
		}
	}
	if h.composeLog() != "" {
		t.Errorf("compose ran: %q", h.composeLog())
	}
}

// After a restore the gateway's list names users that have no container yet.
func TestUpdateSkipsUsersWithoutContainer(t *testing.T) {
	h := newFakeHost(t, "alice", "bob")
	os.RemoveAll(filepath.Join(h.dir, "users/alice"))
	os.RemoveAll(filepath.Join(h.fake, "c/rcc-alice"))
	newImage(h)
	out, err := h.run("server/update.sh", "", updateParams()...)
	if err != nil || !strings.Contains(out, "updated=bob\n") {
		t.Errorf("%v %q", err, out)
	}
}

// A recreate that failed, or was cut short, is made up for by the next
// update, though the new compose file is already in place.
func TestFailedRecreateIsRetried(t *testing.T) {
	for _, c := range []struct{ what, dir, params string }{
		{"gateway", "", "COMPOSE_GW_B64=" + b64("gw compose v2\n")},
		{"user", "users/alice", "COMPOSE_USER_B64=" + b64("user compose v2\n")},
	} {
		t.Run(c.what, func(t *testing.T) {
			h := newFakeHost(t, "alice")
			h.write(filepath.Join(h.fake, "compose-fails"), filepath.Join(h.dir, c.dir))
			p := append(updateParams(), c.params)
			if out, err := h.run("server/update.sh", "", p...); err == nil {
				t.Fatalf("a failed recreate succeeded: %q", out)
			}
			os.Remove(filepath.Join(h.fake, "compose-fails"))
			out, err := h.run("server/update.sh", "", p...)
			if err != nil || !strings.Contains(h.composeLog(), filepath.Join(h.dir, c.dir)+" compose up") {
				t.Errorf("not retried: %v %q / %q", err, out, h.composeLog())
			}
			if out, _ := h.run("server/update.sh", "", p...); !strings.Contains(out, "uptodate=1") {
				t.Errorf("not settled after that: %q", out)
			}
		})
	}
}

// A user whose container is missing (their server user add failed, or a
// recreate was cut short) gets one, wherever they are in the list.
func TestUpdateMakesMissingContainers(t *testing.T) {
	for _, shell := range []string{"dash", "bash", "busybox"} {
		if _, err := exec.LookPath(shell); err != nil {
			continue
		}
		for _, missing := range []string{"alice", "bob"} {
			h := newFakeHost(t, "alice", "bob")
			h.sh = shell
			os.RemoveAll(filepath.Join(h.fake, "c/rcc-"+missing))
			out, err := h.run("server/update.sh", "", updateParams()...)
			if err != nil || !strings.Contains(out, "updated="+missing+"\n") || !strings.Contains(out, "after=2.0.0\n") {
				t.Errorf("%s, no rcc-%s: %v %q", shell, missing, err, out)
			}
		}
	}
}

// A container that ends again and again, which Docker reports as running: the
// gateway is not up to date, and a user's is not busy.
func TestUpdateReplacesLoopingContainers(t *testing.T) {
	h := newFakeHost(t, "alice")
	h.container("gw", map[string]string{"running": "looping"})
	if out, err := h.run("server/update.sh", "", updateParams()...); err != nil || !strings.Contains(out, "gateway=updated") ||
		!strings.Contains(h.composeLog(), h.dir+" compose up -d --force-recreate") {
		t.Errorf("gateway: %v %q / %q", err, out, h.composeLog())
	}
	h.container("gw", map[string]string{"running": "true"})
	h.container("rcc-alice", map[string]string{"running": "looping"})
	newImage(h)
	if out, err := h.run("server/update.sh", "", updateParams()...); err != nil || !strings.Contains(out, "updated=alice\n") {
		t.Errorf("user: %v %q", err, out)
	}
}

// server egress with a new token whose recreate failed: the container still
// runs with the old token, so running it again must recreate it.
func TestEgressTokenAfterFailedRecreate(t *testing.T) {
	h := newFakeHost(t, "alice")
	egressHost(t, h, "sha:e1")
	h.write(filepath.Join(h.fake, "compose-fails"), "")
	h.run("server/egress.sh", "rcch_new\n", egressParams()...)
	os.Remove(filepath.Join(h.fake, "compose-fails"))
	if out, err := h.run("server/egress.sh", "rcch_new\n", egressParams()...); err != nil || !strings.Contains(out, "recreated=1") {
		t.Errorf("the egress host keeps the old token: %v %q", err, out)
	}
}

// Users left pending get their worker even when the egress host fails.
func TestWorkerStartsDespiteEgressFailure(t *testing.T) {
	h := newFakeHost(t, "alice")
	egressHost(t, h, "sha:e2")
	h.write(filepath.Join(h.fake, "c/rcc-alice/sessions"), "1\n")
	newImage(h)
	h.write(filepath.Join(h.fake, "compose-fails"), "/egress")
	if out, err := h.run("server/update.sh", "", withWorker(h, updateParams())...); err == nil {
		t.Errorf("the failure went unreported: %q", out)
	}
	if h.read(filepath.Join(h.fake, "worker.log")) == "" {
		t.Error("no worker: alice stays pending")
	}
}

func TestEgressReportsFailedAttach(t *testing.T) {
	h := newFakeHost(t, "alice", "bob")
	egressHost(t, h, "sha:e1")
	for _, u := range []string{"alice", "bob"} {
		h.container("rcc-"+u, map[string]string{"egress": "/elsewhere"})
	}
	h.write(filepath.Join(h.fake, "compose-fails"), "users/alice")
	out, err := h.run("server/egress.sh", "rcch_old\n", egressParams()...)
	if err == nil || !strings.Contains(h.stderr, "rcc-alice") || !strings.Contains(out, "attached= bob\n") {
		t.Errorf("%v %q %q", err, out, h.stderr)
	}
}

// Adding a key to a user must not cut off their sessions, even when their
// container is behind the server's image.
func TestUserAddKeepsSessions(t *testing.T) {
	h := newFakeHost(t, "alice")
	h.write(filepath.Join(h.fake, "c/rcc-alice/sessions"), "1\n")
	newImage(h)
	params := withWorker(h, []string{"NAME=alice", "KEYS_B64=" + b64(testKey+" laptop"), "COMPOSE_B64=" + b64("user compose\n")})
	out, err := h.run("server/user-add.sh", "", params...)
	if err != nil || !strings.Contains(out, "keys=1\n") {
		t.Fatalf("%v %q", err, out)
	}
	if log := h.composeLog(); strings.Contains(log, "users/alice") {
		t.Errorf("recreated during a session: %q", log)
	}
	if !exists(filepath.Join(h.dir, "users/alice/update-pending")) || h.read(filepath.Join(h.fake, "worker.log")) == "" {
		t.Error("the update is not left to the worker")
	}
	// Idle: brought up to date at once.
	h.write(filepath.Join(h.fake, "c/rcc-alice/sessions"), "0\n")
	if _, err := h.run("server/user-add.sh", "", params...); err != nil || !strings.Contains(h.composeLog(), "users/alice compose up") {
		t.Errorf("idle: %v %q", err, h.composeLog())
	}
}

// Two admins at once lose neither one's user.
func TestConcurrentUserAdd(t *testing.T) {
	h := newFakeHost(t, "alice")
	mktemp, _ := exec.LookPath("mktemp")
	h.tool("mktemp", "sleep 0.2; exec "+mktemp+" \"$@\"\n") // widens the race
	var wg sync.WaitGroup
	for _, u := range []string{"bob", "carol", "dave"} {
		cmd := h.command("server/user-add.sh", "NAME="+u, "KEYS_B64=", "COMPOSE_B64="+b64("user compose\n"))
		h.container("rcc-"+u, map[string]string{"image": "sha:1", "wd": filepath.Join(h.dir, "users", u)})
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s: %v\n%s", u, err, out)
			}
		}()
	}
	wg.Wait()
	for _, u := range []string{"alice", "bob", "carol", "dave"} {
		if users := h.read(filepath.Join(h.data, "gateway/etc/users")); !strings.Contains(users, u+"\n") {
			t.Errorf("%s was lost: %q", u, users)
		}
	}
}

// Every server script changes the server under its lock, but for those that
// only read (or lock by themselves).
func TestServerScriptsLock(t *testing.T) {
	unlocked := map[string]bool{"user-list.sh": true, "user-info.sh": true}
	entries, _ := files.ReadDir("server")
	for _, e := range entries {
		if locks := strings.Contains(Get("server/"+e.Name()), "\nlock_server\n") ||
			strings.Contains(Get("server/"+e.Name()), "\n  lock_server\n"); locks == unlocked[e.Name()] {
			t.Errorf("server/%s: lock_server %v, listed as unlocked %v", e.Name(), locks, unlocked[e.Name()])
		}
	}
}

// The gateway may write its list of users: a symlink there never sends the
// host's write elsewhere, not even into a directory.
func TestUserListSymlinkToDirectory(t *testing.T) {
	h := newFakeHost(t, "alice", "bob")
	victim := filepath.Join(filepath.Dir(h.data), "cron.d")
	os.MkdirAll(victim, 0o755)
	users := filepath.Join(h.data, "gateway/etc/users")
	os.Remove(users)
	if err := os.Symlink(victim, users); err != nil {
		t.Fatal(err)
	}
	h.run("server/user-add.sh", "", "NAME=carol", "KEYS_B64=", "COMPOSE_B64="+b64("user compose\n"))
	if left, _ := os.ReadDir(victim); len(left) != 0 {
		t.Errorf("wrote %s into a host directory", left[0].Name())
	}
	if h.read(users) != "carol\n" {
		t.Errorf("users: %q", h.read(users))
	}
}

// server remove deletes what remote-cc made, not a directory it shares.
func TestRemoveKeepsOtherFiles(t *testing.T) {
	h := newFakeHost(t, "alice")
	egressHost(t, h, "sha:e1")
	h.write(filepath.Join(h.data, "users/alice/root/x"), "x")
	mine := []string{filepath.Join(h.data, "mine/photo"), filepath.Join(h.dir, "mine/notes")}
	for _, f := range mine {
		h.write(f, "x")
	}
	if _, err := h.run("server/remove.sh", "", "PURGE=1"); err != nil {
		t.Fatal(err)
	}
	for _, f := range mine {
		if !exists(f) {
			t.Errorf("deleted %s", f)
		}
	}
	for _, d := range []string{h.data, h.dir} {
		if left, _ := os.ReadDir(d); len(left) != 1 {
			t.Errorf("left in %s: %v", d, left)
		}
	}
	// Without anything else there, the directories go too.
	h = newFakeHost(t, "alice")
	if _, err := h.run("server/remove.sh", "", "PURGE=1"); err != nil || exists(h.data) || exists(h.dir) {
		t.Errorf("%v, data left %v, install dir left %v", err, exists(h.data), exists(h.dir))
	}
}

// What a removal kept can be deleted later, and a deletion that was cut short
// can be run again.
func TestPurgeAfterRemove(t *testing.T) {
	h := newFakeHost(t, "alice", "bob")
	egressHost(t, h, "sha:e1")
	login := filepath.Join(h.data, "users/bob/root/login")
	h.write(login, "x")
	remove := func(purge string) error {
		_, err := h.run("server/user-remove.sh", "", "NAME=bob", "FORCE=0", "PURGE="+purge)
		return err
	}
	if err := remove("0"); err != nil || !exists(login) {
		t.Fatalf("%v, data kept %v", err, exists(login))
	}
	os.RemoveAll(filepath.Join(h.fake, "c/rcc-bob"))
	if err := remove("1"); err != nil || exists(filepath.Join(h.data, "users/bob")) {
		t.Errorf("purging a removed user: %v", err)
	}
	if err := remove("1"); err == nil {
		t.Error("removed a user who was never there")
	}

	alice := filepath.Join(h.data, "users/alice/root/login")
	h.write(alice, "x")
	if _, err := h.run("server/remove.sh", "", "PURGE=0"); err != nil || !exists(alice) {
		t.Fatalf("%v, data kept %v", err, exists(alice))
	}
	if exists(filepath.Join(h.dir, "egress/token")) {
		t.Error("the egress host's token was kept")
	}
	if _, err := h.run("server/update.sh", "", updateParams()...); err == nil {
		t.Error("a removed server was updated")
	}
	// A server set up since then over the kept data has it now.
	mounts := filepath.Join(h.fake, "mounts", strings.ReplaceAll(h.data+"/gateway/ssh", "/", "_"))
	h.container("two-gateway", map[string]string{"wd": h.dir + "2"})
	h.write(mounts, "two-gateway\n")
	if _, err := h.run("server/remove.sh", "", "PURGE=1"); err == nil || !exists(alice) || !strings.Contains(h.stderr, "two-gateway") {
		t.Errorf("another server's data: purged %v, %v %q", !exists(alice), err, h.stderr)
	}
	os.Remove(mounts)
	h.write(filepath.Join(h.fake, "compose-fails"), "") // there is nothing for compose to do
	if _, err := h.run("server/remove.sh", "", "PURGE=1"); err != nil || exists(h.data) || exists(h.dir) {
		t.Errorf("purging a removed server: %v, data left %v, install dir left %v", err, exists(h.data), exists(h.dir))
	}
	if _, err := h.run("server/remove.sh", "", "PURGE=1"); err == nil {
		t.Error("removed a server that was never there")
	}
}

func initParams(more ...string) []string {
	return append([]string{"DATA=", "PORT=", "BIND=", "IMAGE=", "DEFAULT_IMAGE=srv:default", "GW=", "NET=", "PUBLIC_HOST=", "COMPOSE_B64=" + b64("gw compose\n")}, more...)
}

// Running server setup again keeps what the first run chose, unless told
// otherwise: the default data directory would be a server without users.
func TestSetupAgainKeepsSettings(t *testing.T) {
	if !exists("/dev/fuse") {
		t.Skip("needs /dev/fuse")
	}
	h := newFakeHost(t, "alice")
	env := filepath.Join(h.dir, ".env")
	h.write(env, strings.ReplaceAll(h.read(env), "RCC_GATEWAY", "RCC_PORT=3000\nRCC_PUBLISH=127.0.0.1:3000:22\nRCC_GATEWAY"))
	check := func(out string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains("\n"+h.read(env)+out, "\n"+w+"\n") {
				t.Errorf("no %s in %q / %q", w, h.read(env), out)
			}
		}
	}
	out, err := h.run("server/init.sh", "", initParams()...)
	if err != nil {
		t.Fatal(err)
	}
	check(out, "RCC_IMAGE=srv:1", "RCC_DATA="+h.data, "RCC_PORT=3000", "RCC_PUBLISH=127.0.0.1:3000:22", "RCC_GATEWAY=gw", "RCC_NETWORK=net", "port=3000", "bind=127.0.0.1")
	out, err = h.run("server/init.sh", "", initParams("PORT=4000")...)
	if err != nil {
		t.Fatal(err)
	}
	check(out, "RCC_PUBLISH=127.0.0.1:4000:22", "port=4000")
	out, err = h.run("server/init.sh", "", initParams("BIND=0.0.0.0")...)
	if err != nil {
		t.Fatal(err)
	}
	check(out, "RCC_PUBLISH=4000:22", "bind=")
	// The address users connect to, for the invites of every later command.
	if _, err := h.run("server/init.sh", "", initParams("PUBLIC_HOST=cc.example.com")...); err != nil {
		t.Fatal(err)
	}
	if out, err = h.run("server/init.sh", "", initParams()...); err != nil {
		t.Fatal(err)
	}
	check(out, "RCC_PUBLIC_HOST=cc.example.com", "host=cc.example.com")
	invite := []string{"NAME=alice", "ID=0123456789abcdef", "PUB=" + testKey, "TTL=1"}
	if out, err = h.run("server/user-invite.sh", "", invite...); err != nil {
		t.Fatal(err)
	}
	check(out, "host=cc.example.com")
	if out, err := h.run("server/init.sh", "", append(initParams("DATA="+h.data+"2"), "DIR="+h.dir+"2")...); err != nil ||
		!strings.Contains(h.read(filepath.Join(h.dir+"2", ".env")), "RCC_IMAGE=srv:default\n") {
		t.Errorf("a new server's image: %v %q", err, out)
	}
}

// A second server on the host needs directories of its own: taking the first
// one's over would leave its users behind.
func TestSetupKeepsToItsServer(t *testing.T) {
	if !exists("/dev/fuse") {
		t.Skip("needs /dev/fuse")
	}
	h := newFakeHost(t, "alice")
	env := h.read(filepath.Join(h.dir, ".env"))
	for _, p := range [][]string{{"GW=two-gateway", "NET=two", "PORT=2223"}, {"DATA=" + h.data + "2"}} {
		if _, err := h.run("server/init.sh", "", initParams(p...)...); err == nil || h.composeLog() != "" ||
			h.read(filepath.Join(h.dir, ".env")) != env || !strings.Contains(h.stderr, "--install-dir") {
			t.Errorf("%v took the server over: %v %q", p, err, h.stderr)
		}
	}
	// In a directory of its own, but over the first one's data.
	mounted := h.data + "/gateway/ssh"
	h.write(filepath.Join(h.fake, "mounts", strings.ReplaceAll(mounted, "/", "_")), "gw\n")
	second := append(initParams("GW=two-gateway", "NET=two", "DATA="+h.data), "DIR="+h.dir+"2")
	if _, err := h.run("server/init.sh", "", second...); err == nil || !strings.Contains(h.stderr, "--data") {
		t.Errorf("two servers share their data: %v %q", err, h.stderr)
	}
	// Its own name and data are no change, nor are any once it was removed.
	if _, err := h.run("server/init.sh", "", initParams("GW=net-gateway", "NET=net", "DATA="+h.data)...); err != nil {
		t.Error(err)
	}
	h.run("server/remove.sh", "", "PURGE=0")
	os.RemoveAll(filepath.Join(h.fake, "mounts"))
	if _, err := h.run("server/init.sh", "", initParams("GW=two-gateway", "NET=two")...); err != nil {
		t.Error(err)
	}
}

// A data directory given with a slash at its end, as servers have it from
// older versions: Docker reports the mounts without the double slash.
func TestDataDirWithSlash(t *testing.T) {
	h := newFakeHost(t, "alice")
	env := filepath.Join(h.dir, ".env")
	h.write(env, strings.Replace(h.read(env), h.data+"\n", h.data+"/\n", 1))
	h.run("server/update.sh", "", updateParams()...)
	if out, err := h.run("server/update.sh", "", updateParams()...); err != nil || !strings.Contains(out, "uptodate=1") {
		t.Errorf("never up to date: %v %q", err, out)
	}
	if out, err := h.run("server/init.sh", "", initParams("DATA="+h.data)...); err != nil {
		t.Errorf("setup takes it for another directory: %v %q", err, out)
	}
}
