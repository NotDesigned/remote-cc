package server

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"remote-cc/internal/remote"
	"remote-cc/internal/sshconf"
)

// fakeSSH answers as a server whose scripts did their work. It keeps the
// address and the user it was given, as .env and the container do.
const fakeSSH = `#!/bin/sh
for last; do :; done
case " $* " in
*" -G "*) echo "hostname 10.0.0.5"; exit ;;
*" hostname ") echo "rcc-$(cat "$SRV/user")"; exit ;;
esac
script=$(head -1 | base64 -d | gzip -dc)
param() { printf '%s\n' "$script" | sed -n "s/^$1='\(.*\)'\$/\1/p" | head -1; }
case "$script" in
*"docker network create \"\$NET\""*)
  [ -z "$(param PUBLIC_HOST)" ] || param PUBLIC_HOST > "$SRV/host" ;;
*"add_user_keys \"\$NAME\""*) param NAME > "$SRV/user" ;;
esac
echo "port=$(cat "$SRV/port" 2>/dev/null || echo 2222)"
echo bind=127.0.0.1
echo "host=$(cat "$SRV/host" 2>/dev/null)"
echo gwkey=$KEY
echo ukey=$KEY
echo exp=203001010000
`

// printed is what fn prints to stdout.
func printed(t *testing.T, fn func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	out := make(chan string)
	go func() { b, _ := io.ReadAll(r); out <- string(b) }()
	if err := fn(); err != nil {
		t.Errorf("%v", err)
	}
	w.Close()
	return <-out
}

// What setup was told once holds for the commands after it, without saying it
// again: the ones setup itself suggests, and setup.
func TestSetupIsRemembered(t *testing.T) {
	for _, p := range []string{"sh", "gzip", "base64", "ssh-keygen"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("needs " + p)
		}
	}
	bin, srv, home := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(fakeSSH), 0o755); err != nil {
		t.Fatal(err)
	}
	_, pub, _ := sshconf.NewKey("")
	for k, v := range map[string]string{"HOME": home, "USERPROFILE": home, "SRV": srv, "KEY": pub, "PATH": bin + ":" + os.Getenv("PATH")} {
		t.Setenv(k, v)
	}
	server := func() Config {
		return Config{Target: remote.Target{Dest: "root@10.0.0.5", Args: []string{"-p", "2200"}}, InstallDir: "/opt/two"}
	}
	first := server()
	first.PublicHost = "cc.example.com"
	out := printed(t, func() error { return Setup(first, "alice", "", nil) })
	if want := "server user add -p 2200 --install-dir /opt/two root@10.0.0.5 <name>"; !strings.Contains(out, want) {
		t.Errorf("no %q in %s", want, out)
	}
	host, err := sshconf.Lookup("cc-cc")
	if err != nil || host.Host != "cc.example.com" || host.User != "alice" {
		t.Fatalf("%+v %v", host, err)
	}
	out = printed(t, func() error { return UserInvite(server(), "bob", "", DefaultInviteTTL) })
	if iv := inviteIn(t, out); iv.Host != "cc.example.com" {
		t.Errorf("an invite for %s", iv.Host)
	}
	printed(t, func() error { return Setup(server(), "", "", nil) })
	if again, err := sshconf.Lookup("cc-cc"); err != nil || again != host {
		t.Errorf("setup again turned %+v into %+v (%v)", host, again, err)
	}
	// Another server on the same machine, by its port: alice is the first one's.
	if err := os.WriteFile(filepath.Join(srv, "port"), []byte("2223"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := printed(t, func() error { return Setup(server(), "", "", nil) }); !strings.Contains(out, "you are user owner") {
		t.Errorf("the user of another server was taken: %s", out)
	}
	if hosts, _ := os.ReadFile(filepath.Join(home, ".ssh/remote-cc/config")); strings.Count(string(hosts), " begin\n") != 1 {
		t.Errorf("more than one HOST: %s", hosts)
	}
}

func inviteIn(t *testing.T, out string) (iv sshconf.Invite) {
	t.Helper()
	i := strings.Index(out, "rcc1.")
	if i < 0 {
		t.Fatalf("no invite: %s", out)
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(strings.Fields(out[i:])[0], "rcc1."))
	if err != nil || json.Unmarshal(b, &iv) != nil {
		t.Fatalf("%v in %s", err, out)
	}
	return iv
}
