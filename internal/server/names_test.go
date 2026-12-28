package server

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"remote-cc/internal/remote"
	"remote-cc/internal/sshconf"
)

// Every user command checks NAME before it reaches the server (the name
// becomes paths and lines there). The ssh binary here does not exist: a
// command that got as far as ssh would fail differently.
func TestUserCommandsCheckName(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c := Config{Target: remote.Target{SSH: "/nonexistent/ssh", Dest: "host"}}
	for name, err := range map[string]error{
		"rebuild": UserRebuild(c, "../x", false),
		"remove":  UserRemove(c, "../x", false, false),
		"invite":  UserInvite(c, "../x", "", 0),
		"config":  UserConfig(c, "../x", ""),
		"migrate": Migrate(c, "../x", "", false),
		"exit":    RequireExit(c, "../x", "on"),
	} {
		if err == nil || !strings.Contains(err.Error(), "invalid user name") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := UserInvite(c, "alice", "", 31*24*time.Hour); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("unbounded --ttl: %v", err)
	}
}

// --key files: key lines as written (trimmed), comments and other lines
// skipped; a missing file fails before anything connects.
func TestReadKeyFiles(t *testing.T) {
	_, pub, err := sshconf.NewKey("laptop")
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "keys.pub")
	body := "# " + strings.Fields(pub)[1] + "\n\n  " + pub + "  \nnot a key\n"
	if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if keys, err := readKeyFiles([]string{f}); err != nil || !reflect.DeepEqual(keys, []string{pub}) {
		t.Fatalf("%q %v", keys, err)
	}
	t.Setenv("HOME", t.TempDir())
	c := Config{Target: remote.Target{SSH: "/nonexistent/ssh", Dest: "host"}}
	missing := filepath.Join(t.TempDir(), "none.pub")
	for name, err := range map[string]error{
		"setup":    Setup(c, "", "", []string{missing}),
		"user add": UserAdd(c, "bob", []string{missing}, ""),
	} {
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
