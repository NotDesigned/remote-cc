//go:build linux

package session

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// mountEnv is a fake server home for mount.sh: the default config dir
// (~/.claude) with shared items, a named account prepared by
// lib/account.sh's account_prep, and a history profile. mount.sh runs in a
// user + mount namespace (unshare -rm, no root needed) and ends in a stub
// sshfs that runs checks inside the namespace.
type mountEnv struct {
	t                                       *testing.T
	dir, home, def, acct, prof, shared, bin string
}

func newMountEnv(t *testing.T) *mountEnv {
	if err := exec.Command("unshare", "-rm", "true").Run(); err != nil {
		t.Skipf("no user namespaces here: %v", err)
	}
	d := t.TempDir()
	e := &mountEnv{t: t, dir: d, home: filepath.Join(d, "root"), prof: filepath.Join(d, "prof"), bin: filepath.Join(d, "bin")}
	e.def = filepath.Join(e.home, ".claude")
	e.acct = filepath.Join(e.home, ".local/share/rcc/accounts/m-1")
	e.shared = filepath.Join(e.home, ".local/share/rcc/shared")
	e.write(e.def+"/settings.json", "shared-settings")
	e.write(e.def+"/skills/s1/SKILL.md", "shared-skill")
	e.write(e.def+"/keybindings.json", "shared-keys")
	e.write(e.acct+"/.credentials.json", "acct-only")
	// An older rcc linked straight to the default config dir.
	if err := os.Symlink(e.def+"/keybindings.json", e.acct+"/keybindings.json"); err != nil {
		t.Fatal(err)
	}
	e.sh(`. "$1"; account_prep`, filepath.Join("..", "scripts", "lib", "account.sh"))
	return e
}

func (e *mountEnv) write(p, s string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *mountEnv) read(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

func (e *mountEnv) env() []string {
	return append(os.Environ(), "HOME="+e.home, "ACCT_DIR="+e.acct, "DEFCFG="+e.def, "PATH="+e.bin+":"+os.Getenv("PATH"))
}

func (e *mountEnv) sh(script string, args ...string) {
	e.t.Helper()
	cmd := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	cmd.Env = e.env()
	if out, err := cmd.CombinedOutput(); err != nil {
		e.t.Fatalf("%v: %s", err, out)
	}
}

// mount runs mount.sh; checks run inside the namespace instead of sshfs.
// It returns what the checks printed and mount.sh's messages.
func (e *mountEnv) mount(homeCfg, checks string) (out, msgs string) {
	e.t.Helper()
	e.write(e.bin+"/sshfs", "#!/bin/sh\nset -e\n"+checks+"\n")
	os.Chmod(e.bin+"/sshfs", 0o755)
	cmd := daemonConfig{Run: filepath.Join(e.dir, "run"), Root: filepath.Join(e.dir, "proj"), Prof: e.prof, Cfg: e.acct,
		HomeCfg: homeCfg, DefCfg: e.def, Shared: e.shared, Managed: filepath.Join(e.dir, "managed")}.mountCmd("-r")
	cmd.Env = append(append(cmd.Env, e.env()...), "ACCT="+e.acct)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		e.t.Fatalf("mount.sh: %v\nout: %s\nstderr: %s", err, b, stderr.String())
	}
	return string(b), stderr.String()
}

func TestAccountPrepLinksThroughSharedDir(t *testing.T) {
	e := newMountEnv(t)
	for _, f := range []string{"settings.json", "skills", "keybindings.json"} {
		l, err := os.Readlink(e.acct + "/" + f)
		if err != nil || l != e.shared+"/claude/"+f {
			t.Errorf("%s -> %q (%v), want the shared dir route", f, l, err)
		}
	}
	if l, _ := os.Readlink(e.shared + "/claude"); l != e.def {
		t.Errorf("shared/claude -> %q", l)
	}
	if got := e.read(e.acct + "/keybindings.json"); got != "shared-keys" {
		t.Errorf("outside a session the links work: %q", got)
	}
	if _, err := os.Lstat(e.acct + "/CLAUDE.md"); err == nil {
		t.Error("linked an item the default config dir does not have")
	}
	// A file of the account's own is never replaced; running again changes nothing.
	os.Remove(e.acct + "/settings.json")
	e.write(e.acct+"/settings.json", "own")
	e.sh(`. "$1"; account_prep; account_prep`, filepath.Join("..", "scripts", "lib", "account.sh"))
	if got := e.read(e.acct + "/settings.json"); got != "own" {
		t.Errorf("own settings replaced: %q", got)
	}
}

func TestMountCoversHomeClaude(t *testing.T) {
	e := newMountEnv(t)
	out, msgs := e.mount(e.def, `
cat "$HOME/.claude/.credentials.json"; echo
cat "$HOME/.claude/settings.json"; echo
cat "$ACCT/settings.json"; echo
cat "$HOME/.claude/skills/s1/SKILL.md"; echo
cat "$HOME/.claude/keybindings.json"; echo
[ "$(stat -c %d:%i "$HOME/.claude")" = "$(stat -c %d:%i "$ACCT")" ] && echo same-dir
echo mine > "$HOME/.claude/CLAUDE.md"
mkdir -p "$HOME/.claude/agents/a1"
echo hist > "$HOME/.claude/projects/marker"
echo new-skill > "$HOME/.claude/skills/s2.md"
`)
	want := "acct-only\nshared-settings\nshared-settings\nshared-skill\nshared-keys\nsame-dir\n"
	if out != want {
		t.Fatalf("inside the session:\n%s\nwant:\n%s\nmessages: %s", out, want, msgs)
	}
	// Writes to ~/.claude went to the account (CLAUDE.md, agents), to the
	// history profile (projects/), and through shared links to the default
	// config dir (skills/).
	if e.read(e.acct+"/CLAUDE.md") != "mine\n" || !isDir(e.acct+"/agents/a1") {
		t.Error("writes to ~/.claude did not reach the account's config dir")
	}
	if e.read(e.prof+"/projects/marker") != "hist\n" {
		t.Error("~/.claude/projects is not the history profile's")
	}
	if e.read(e.def+"/skills/s2.md") != "new-skill\n" {
		t.Error("a shared item written through ~/.claude did not reach the shared dir")
	}
	// The real ~/.claude is untouched outside the namespace.
	if _, err := os.Stat(e.def + "/CLAUDE.md"); err == nil {
		t.Error("the account's CLAUDE.md appeared in the real ~/.claude")
	}
	if _, err := os.Stat(e.def + "/.credentials.json"); err == nil {
		t.Error("the account's files appeared in the real ~/.claude")
	}
	if fi, err := os.Lstat(e.shared + "/claude"); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Error("the shared dir's link changed outside the namespace")
	}
}

// The notes are for every Claude Code started in the session, also the ones
// remote-control starts itself, and for no other session.
func TestMountShowsNotes(t *testing.T) {
	e := newMountEnv(t)
	managed := e.dir + "/managed"
	show := `cat "` + managed + `/CLAUDE.md" "` + managed + `/managed-settings.json" 2>/dev/null || true`
	e.write(e.dir+"/run/notes.md", "where things run\n")
	if out, msgs := e.mount("", show); out != "where things run\n" {
		t.Fatalf("no managed directory before: %q, messages: %s", out, msgs)
	}
	e.write(managed+"/CLAUDE.md", "the deployer's")
	e.write(managed+"/managed-settings.json", "settings")
	if out, msgs := e.mount("", show); out != "the deployer's\n\nwhere things run\nsettings" {
		t.Fatalf("with the deployer's own files: %q, messages: %s", out, msgs)
	}
	if got := e.read(managed + "/CLAUDE.md"); got != "the deployer's" {
		t.Errorf("changed outside the session: %q", got)
	}
	os.Remove(e.dir + "/run/notes.md")
	if out, _ := e.mount("", show); out != "the deployer'ssettings" {
		t.Errorf("without notes: %q", out)
	}
}

func TestMountCreatesMissingHomeClaude(t *testing.T) {
	e := newMountEnv(t)
	// No default config dir at all: nothing is shared, ~/.claude is made.
	os.RemoveAll(e.def)
	out, msgs := e.mount(e.def, `cat "$HOME/.claude/.credentials.json"`)
	if out != "acct-only" {
		t.Fatalf("%q, messages: %s", out, msgs)
	}
	if fi, err := os.Stat(e.def); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("mount point: %v %v", fi, err)
	}
}

func TestMountLeavesHomeClaude(t *testing.T) {
	e := newMountEnv(t)
	// HOMECFG "" (the default account, …): ~/.claude stays itself.
	if out, _ := e.mount("", `ls -A "$HOME/.claude" | tr '\n' ' '`); out != "keybindings.json settings.json skills " {
		t.Fatalf("no HOMECFG: %q", out)
	}
	// A top-level link of the account's own into ~/.claude would loop: not covered.
	os.Remove(e.acct + "/CLAUDE.md")
	os.Symlink(e.def+"/CLAUDE.md", e.acct+"/CLAUDE.md")
	out, msgs := e.mount(e.def, `[ -e "$HOME/.claude/.credentials.json" ] && echo covered || echo left; cat "$ACCT/settings.json"`)
	if out != "left\nshared-settings" || !strings.Contains(msgs, "links into") {
		t.Fatalf("loop guard: %q, messages: %s", out, msgs)
	}
	// A symlinked ~/.claude is left alone.
	os.Remove(e.acct + "/CLAUDE.md")
	os.Rename(e.def, e.def+".real")
	os.Symlink(e.def+".real", e.def)
	out, msgs = e.mount(e.def, `[ -e "$HOME/.claude/.credentials.json" ] && echo covered || echo left`)
	if out != "left\n" || !strings.Contains(msgs, "symlink") {
		t.Fatalf("symlink: %q, messages: %s", out, msgs)
	}
}

func TestMountWithoutProfile(t *testing.T) {
	e := newMountEnv(t)
	e.prof = ""
	out, msgs := e.mount(e.def, `cat "$HOME/.claude/settings.json"`)
	if out != "shared-settings" {
		t.Fatalf("%q, messages: %s", out, msgs)
	}
}

// mount.sh and mountCmd name the same parameters: the script does not start
// without one of them.
func TestMountParameters(t *testing.T) {
	cmd := daemonConfig{Run: "/r", Root: "/p", Cfg: "/c", Managed: "/m"}.mountCmd()
	set := map[string]bool{}
	for _, kv := range cmd.Env[len(os.Environ()):] {
		k, _, _ := strings.Cut(kv, "=")
		set[k] = true
	}
	declared := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^: "\$\{([A-Z_]+):?\?\}"`).FindAllStringSubmatch(mountScript, -1) {
		declared[m[1]] = true
	}
	if len(declared) == 0 || !maps.Equal(set, declared) {
		t.Errorf("mountCmd sets %v, mount.sh takes %v", set, declared)
	}
	for _, m := range regexp.MustCompile(`\$\{?([A-Z_]+)`).FindAllStringSubmatch(mountScript, -1) {
		if !declared[m[1]] {
			t.Errorf("mount.sh uses $%s without declaring it", m[1])
		}
	}
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// The session's own ide directory (the editors' lock files rcc forwards)
// is the account's ide directory, and ~/.claude/ide, in the session only.
func TestMountIDEDir(t *testing.T) {
	e := newMountEnv(t)
	e.write(filepath.Join(e.dir, "run", "ide", "4242.lock"), "lock")
	e.write(e.acct+"/ide/1.lock", "the container's own")
	out, _ := e.mount(e.def, `
cat "$ACCT/ide/4242.lock"; echo
cat "$HOME/.claude/ide/4242.lock"; echo
ls "$ACCT/ide"`)
	if out != "lock\nlock\n4242.lock\n" {
		t.Errorf("in the session: %q", out)
	}
	if _, err := os.Stat(e.acct + "/ide/4242.lock"); err == nil {
		t.Error("the lock file shows outside the session")
	}
}
