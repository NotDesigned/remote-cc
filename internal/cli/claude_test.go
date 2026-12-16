package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"remote-cc/internal/rcb"
)

// isolate gives the test its own config and home directories.
func isolate(t *testing.T) string {
	home := t.TempDir()
	if d, err := filepath.EvalSymlinks(home); err == nil {
		home = d
	}
	for _, v := range []string{"XDG_CONFIG_HOME", "HOME", "APPDATA", "USERPROFILE", "XDG_DATA_HOME", "LOCALAPPDATA"} {
		t.Setenv(v, home)
	}
	for _, v := range []string{"RCC_HOST", "RCC_RCB", "RCC_ACCOUNT", "RCC_PROFILE", "RCC_REAL_CLAUDE"} {
		t.Setenv(v, "")
	}
	return home
}

// Where claude runs: RCC_HOST, else what host use or rcb use set for the
// directory or a parent; the RCC_* variables override the rest.
func TestStandInTarget(t *testing.T) {
	home := isolate(t)
	proj := filepath.Join(home, "proj")
	sub := filepath.Join(proj, "sub")
	os.MkdirAll(sub, 0o755)
	t.Chdir(sub)
	if u, err := standInTarget(); err != nil || u.Server != "" {
		t.Fatalf("nothing set: %+v %v", u, err)
	}
	if err := rcb.Remember(proj, rcb.Use{Server: "s-cc", Account: "work", History: "h"}); err != nil {
		t.Fatal(err)
	}
	if u, _ := standInTarget(); u != (rcb.Use{Server: "s-cc", Account: "work", History: "h"}) {
		t.Errorf("host use on the parent: %+v", u)
	}
	t.Setenv("RCC_ACCOUNT", "other")
	t.Setenv("RCC_RCB", "p1")
	if u, _ := standInTarget(); u != (rcb.Use{Server: "s-cc", Account: "other", History: "h", Profile: "p1"}) {
		t.Errorf("overridden: %+v", u)
	}
	t.Setenv("RCC_HOST", "x-cc")
	if u, _ := standInTarget(); u.Server != "x-cc" || u.History != "" {
		t.Errorf("RCC_HOST: %+v", u)
	}
	t.Setenv("RCC_HOST", "local")
	if u, _ := standInTarget(); u.Server != "" {
		t.Errorf("RCC_HOST=local: %+v", u)
	}
}

// host use remembers HOST, account and history for the directory; --clear
// forgets it.
func TestHostUse(t *testing.T) {
	home := isolate(t)
	t.Chdir(home)
	if code := Main([]string{"remote-cc", "host", "use", "--account", "a", "--profile", "p", "s-cc"}, "dev"); code != 0 {
		t.Fatalf("host use: %d", code)
	}
	if u, dir, ok := rcb.Lookup(home); !ok || dir != home || u != (rcb.Use{Server: "s-cc", Account: "a", History: "p"}) {
		t.Errorf("remembered %+v %q %v", u, dir, ok)
	}
	if code := Main([]string{"remote-cc", "host", "use", "--clear"}, "dev"); code != 0 {
		t.Fatalf("--clear: %d", code)
	}
	if _, _, ok := rcb.Lookup(home); ok {
		t.Error("still set after --clear")
	}
	if code := Main([]string{"remote-cc", "host", "use"}, "dev"); code != 2 {
		t.Errorf("no HOST: exit %d", code)
	}
}

// The mount is the git repository's top, never the home directory.
func TestProjectRoot(t *testing.T) {
	home := isolate(t)
	repo := filepath.Join(home, "repo")
	deep := filepath.Join(repo, "a", "b")
	os.MkdirAll(deep, 0o755)
	os.Mkdir(filepath.Join(repo, ".git"), 0o755)
	if got := projectRoot(deep); got != repo {
		t.Errorf("in a repository: %s", got)
	}
	plain := filepath.Join(home, "plain", "x")
	os.MkdirAll(plain, 0o755)
	os.Mkdir(filepath.Join(home, ".git"), 0o755) // dotfiles in git
	if got := projectRoot(plain); got != plain {
		t.Errorf("only home is a repository: %s", got)
	}
}

// The local claude is the first one on PATH that is not rcc.
func TestRealClaude(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links")
	}
	isolate(t)
	exe, _ := os.Executable()
	mine, theirs, copy := t.TempDir(), t.TempDir(), t.TempDir()
	os.Symlink(exe, filepath.Join(mine, "claude"))
	os.WriteFile(filepath.Join(copy, "claude"), []byte("ELF…"+standInMarker+"…"), 0o755)
	os.WriteFile(filepath.Join(theirs, "claude"), []byte("#!/bin/sh\n"), 0o755)
	t.Setenv("PATH", strings.Join([]string{mine, copy, theirs}, string(os.PathListSeparator)))
	if got := realClaude(); got != filepath.Join(theirs, "claude") {
		t.Errorf("got %q", got)
	}
	t.Setenv("RCC_REAL_CLAUDE", "/x/claude")
	if got := realClaude(); got != "/x/claude" {
		t.Errorf("RCC_REAL_CLAUDE: %q", got)
	}
}

// claude install links claude to this program, and replaces another
// program's claude only with --force.
func TestInstallStandIn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links")
	}
	dir := t.TempDir()
	dst, err := installStandIn(dir, false)
	if err != nil || !isStandIn(dst) {
		t.Fatalf("%s %v", dst, err)
	}
	if _, err := installStandIn(dir, false); err != nil {
		t.Errorf("again: %v", err)
	}
	other := t.TempDir()
	os.WriteFile(filepath.Join(other, "claude"), []byte("#!/bin/sh\n"), 0o755)
	if _, err := installStandIn(other, false); err == nil {
		t.Error("replaced another claude")
	}
	if _, err := installStandIn(other, true); err != nil {
		t.Errorf("--force: %v", err)
	}
}

func TestContainsMarker(t *testing.T) {
	big := strings.Repeat("x", 1<<20-5) + standInMarker + "tail" // across a read boundary
	if !containsMarker(strings.NewReader(big)) || containsMarker(strings.NewReader("remote-cc stands in")) {
		t.Error("marker")
	}
}
