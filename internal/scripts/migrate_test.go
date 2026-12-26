package scripts

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// singleHost is a host with a single-container deployment, as rcc 0.4.0 left it.
func singleHost(t *testing.T) *fakeHost {
	h := newFakeHost(t)
	os.RemoveAll(h.dir)
	os.RemoveAll(h.data)
	h.write(filepath.Join(h.dir, "compose.yml"), "single compose\n")
	h.write(filepath.Join(h.dir, ".env"), "RCC_NAME=old\nRCC_DATA="+h.data+"\nRCC_PORT=2200\n")
	h.write(filepath.Join(h.data, "root/.claude/login"), "credentials")
	h.write(filepath.Join(h.data, "root/.ssh/authorized_keys"), "# mine\n"+testKey+" laptop\n")
	h.write(filepath.Join(h.data, "ssh/ssh_host_ed25519_key"), "host key")
	h.container("old", map[string]string{"wd": h.dir})
	h.container("gw", map[string]string{"wd": h.dir})
	return h
}

func migrateParams() []string {
	return []string{"NAME=owner", "IMAGE=srv:1", "FORCE=0", "GW=gw", "NET=net",
		"PUBLIC_HOST=cc.example.com", "COMPOSE_GW_B64=" + b64("gw compose\n"), "COMPOSE_USER_B64=" + b64("user compose\n")}
}

func TestMigrate(t *testing.T) {
	h := singleHost(t)
	tar := filepath.Join(h.fake, "tar.log")
	h.tool("tar", "umask >> "+tar+"; exec "+"/usr/bin/env PATH=/usr/bin:/bin tar \"$@\"\n")
	out, err := h.run("server/migrate.sh", "", migrateParams()...)
	if err != nil || !strings.Contains(out, "port=2200\n") {
		t.Fatalf("%v %q", err, out)
	}
	for f, want := range map[string]string{
		filepath.Join(h.data, "users/owner/root/.claude/login"):   "credentials",
		filepath.Join(h.data, "gateway/ssh/ssh_host_ed25519_key"): "host key",
		filepath.Join(h.data, "keys/owner/authorized_keys"):       testKey + " laptop\n",
		filepath.Join(h.data, "gateway/etc/users"):                "owner\n",
		filepath.Join(h.dir, "compose.yml"):                       "gw compose\n",
		filepath.Join(h.dir, "users/owner/compose.yml"):           "user compose\n",
	} {
		if got := h.read(f); got != want {
			t.Errorf("%s: %q, want %q", f, got, want)
		}
	}
	// The backup holds every login: nobody else may read it, not even while
	// it is being written.
	if m := h.read(tar); m != "0077\n" {
		t.Errorf("the backup is written with umask %q", m)
	}
}

// A failed migration restores the old deployment, also when the admin's
// connection is gone and nothing reads what the script prints.
func TestMigrateRollsBackUnattended(t *testing.T) {
	h := singleHost(t)
	h.write(filepath.Join(h.fake, "compose-fails"), "users/owner")
	h.tool("mv", "sleep 0.2; exec /bin/mv \"$@\"\n")
	cmd := h.command("server/migrate.sh", migrateParams()...)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, r)
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	for i := 0; i < 500 && !strings.Contains(h.composeLog(), "down"); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	r.Close() // the old deployment is stopped by now
	if cmd.Wait() == nil {
		t.Error("succeeded")
	}
	if h.read(filepath.Join(h.data, "root/.claude/login")) != "credentials" || h.read(filepath.Join(h.dir, "compose.yml")) != "single compose\n" {
		t.Fatal("not restored")
	}
	if log := strings.TrimSpace(h.composeLog()); !strings.HasSuffix(log, h.dir+" compose up -d") {
		t.Errorf("the old deployment is not started again: %q", log)
	}
	if exists(filepath.Join(h.dir, "multi-user")) {
		t.Error("still marked as a multi-user server")
	}
}
