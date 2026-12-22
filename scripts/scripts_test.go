//go:build linux

// Package scripts tests the release scripts and install.sh with stand-ins for
// gh, curl and go, and a repository of their own.
package scripts

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const testChangelog = `# 更新日志

> 读者：升级的人

## 未发布

### 新增

无

### 变更

- 改了会话，见 [断线](docs/usage.md#断线)。
- 第二条，见 [RCB](https://example.com/x)。

### 移除

无

### 升级步骤

更新客户端。

## 1.2.0（2026-01-02）

### 新增

- 旧的。

### 变更

无

### 移除

无

### 升级步骤

无
`

const unchanged = `# 更新日志

## 未发布

### 新增

无

### 变更

无

### 移除

无

### 升级步骤

无
`

// repo is a checkout of main with a remote, holding copies of the scripts.
type repo struct {
	t        *testing.T
	dir, bin string
}

func newRepo(t *testing.T, changelog string) *repo {
	t.Helper()
	root := t.TempDir()
	r := &repo{t, filepath.Join(root, "repo"), filepath.Join(root, "bin")}
	for _, f := range []string{"release.sh", "ci-passed.sh", "claude-code.sh"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		r.write("scripts/"+f, string(b))
	}
	r.write("CHANGELOG.md", changelog)
	r.write("deploy/Dockerfile", "FROM x\nARG CLAUDE_VERSION=2.1.355\nRUN y\n")
	r.tool("go", `echo "$*" >> "${LOG}go"; [ ! -f "${LOG}go-fails" ]`)
	r.tool("sleep", `echo "$1" >> "${LOG}sleep"`)
	for _, c := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-qm", "x"}, {"tag", "v1.2.0"},
		{"init", "-q", "--bare", filepath.Join(root, "origin")}, {"remote", "add", "origin", filepath.Join(root, "origin")},
		{"push", "-q", "origin", "main"}, {"fetch", "-q"}} {
		r.git(c...)
	}
	return r
}

func (r *repo) write(p, s string) {
	r.t.Helper()
	p = filepath.Join(r.dir, p)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) read(p string) string {
	b, _ := os.ReadFile(filepath.Join(r.dir, p))
	return string(b)
}

func (r *repo) tool(name, body string) {
	os.MkdirAll(r.bin, 0o755)
	if err := os.WriteFile(filepath.Join(r.bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		r.t.Fatal(err)
	}
}

// log is what the stand-in name was called with.
func (r *repo) log(name string) string {
	b, _ := os.ReadFile(filepath.Join(r.bin, "log-"+name))
	return string(b)
}

func (r *repo) run(env []string, name string, args ...string) (string, error) {
	c := exec.Command(name, args...)
	c.Dir = r.dir
	c.Env = append(os.Environ(), "PATH="+r.bin+":"+os.Getenv("PATH"), "LOG="+r.bin+"/log-",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GITHUB_REPOSITORY=o/r")
	c.Env = append(c.Env, env...)
	b, err := c.CombinedOutput()
	return string(b), err
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	out, err := r.run(nil, "git", args...)
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(out)
}

func TestReleaseNotes(t *testing.T) {
	r := newRepo(t, strings.Replace(testChangelog, "## 未发布", "## 1.3.0（2026-02-03）", 1))
	out, err := r.run(nil, "sh", "scripts/release.sh", "notes", "v1.3.0")
	want := `### 变更

- 改了会话，见 [断线](https://github.com/o/r/blob/v1.3.0/docs/usage.md#断线)。
- 第二条，见 [RCB](https://example.com/x)。

### 升级步骤

更新客户端。
`
	if err != nil || out != want {
		t.Errorf("%v\n%s", err, out)
	}
	for _, tag := range []string{"v1.3", "v1.3.1", "v1.2"} {
		if out, err := r.run(nil, "sh", "scripts/release.sh", "notes", tag); err == nil {
			t.Errorf("notes for %s: %q", tag, out)
		}
	}
}

func TestPrepareRelease(t *testing.T) {
	r := newRepo(t, testChangelog)
	base := r.git("rev-parse", "HEAD")
	refused := func(why, version string) {
		t.Helper()
		if out, err := r.run(nil, "sh", "scripts/release.sh", version); err == nil {
			t.Errorf("%s: released\n%s", why, out)
		}
		if r.git("rev-parse", "main") != base || r.git("tag", "-l") != "v1.2.0" || r.git("status", "--porcelain", "-uno") != "" {
			t.Fatalf("%s: something was changed", why)
		}
	}
	for _, v := range []string{"1.2.0", "1.1.9", "1.3", "1.3.x", "x"} {
		refused("version "+v, v)
	}
	r.write("extra", "x")
	refused("uncommitted file", "1.3.0")
	os.Remove(filepath.Join(r.dir, "extra"))
	os.WriteFile(filepath.Join(r.bin, "log-go-fails"), nil, 0o644)
	refused("failing document check", "1.3.0")
	os.Remove(filepath.Join(r.bin, "log-go-fails"))
	r.git("switch", "-qc", "other")
	refused("another branch", "1.3.0")
	r.git("switch", "-q", "main")

	// 1.10.0 is newer than 1.2.0.
	out, err := r.run(nil, "sh", "scripts/release.sh", "v1.10.0")
	if err != nil || !strings.Contains(out, "git push --atomic origin main v1.10.0") {
		t.Fatalf("%v\n%s", err, out)
	}
	log := r.read("CHANGELOG.md")
	if !strings.Contains(log, "## 未发布\n\n### 新增\n\n无\n\n### 变更\n\n无\n\n### 移除\n\n无\n\n### 升级步骤\n\n无\n\n## 1.10.0（20") ||
		!strings.Contains(log, "）\n\n### 新增\n\n无\n\n### 变更\n\n- 改了会话") {
		t.Errorf("CHANGELOG.md:\n%s", log)
	}
	if r.git("rev-list", "-1", "v1.10.0") != r.git("rev-parse", "HEAD") || r.git("log", "-1", "--format=%s") != "Release 1.10.0" ||
		r.git("status", "--porcelain") != "" || r.git("rev-parse", "origin/main") != base {
		t.Error("want one tagged commit, not pushed")
	}
	if !strings.Contains(r.log("go"), "internal/docs") {
		t.Error("the documents were not checked")
	}

	r = newRepo(t, unchanged)
	base = r.git("rev-parse", "HEAD")
	refused("nothing to release", "1.3.0")
}

func TestPublish(t *testing.T) {
	r := newRepo(t, strings.Replace(testChangelog, "## 未发布", "## 1.3.0（2026-02-03）", 1))
	r.tool("gh", `echo "$*" >> "${LOG}gh"; [ "$2" != view ] || [ -f "${LOG}released" ]`)
	all := []string{"rcc-linux-amd64", "rcc-linux-arm64", "rcc-darwin-amd64", "rcc-darwin-arm64", "rcc-windows-amd64.exe", "rcc-windows-arm64.exe",
		"SHA256SUMS", "THIRD_PARTY_LICENSES.txt", "LICENSE.txt"}
	for _, f := range all[1:] {
		r.write("dist/"+f, "x")
	}
	if out, err := r.run(nil, "sh", "scripts/release.sh", "publish", "v1.3.0"); err == nil || r.log("gh") != "" {
		t.Errorf("published without %s: %s", all[0], out)
	}
	r.write("dist/"+all[0], "x")
	if out, err := r.run(nil, "sh", "scripts/release.sh", "publish", "v1.3.0"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(r.log("gh"), "release create v1.3.0 ") || !strings.Contains(r.read("dist/notes.md"), "改了会话") {
		t.Errorf("gh: %s\nnotes: %s", r.log("gh"), r.read("dist/notes.md"))
	}
	for _, f := range all {
		if !strings.Contains(r.log("gh"), "dist/"+f+" ") {
			t.Errorf("%s not uploaded", f)
		}
	}
	// Run again: the same release, not a second one.
	os.WriteFile(filepath.Join(r.bin, "log-released"), nil, 0o644)
	os.Remove(filepath.Join(r.bin, "log-gh"))
	if out, err := r.run(nil, "sh", "scripts/release.sh", "publish", "v1.3.0"); err != nil || strings.Contains(r.log("gh"), "create") || !strings.Contains(r.log("gh"), "upload") {
		t.Errorf("%v %s\n%s", err, out, r.log("gh"))
	}
}

func TestGate(t *testing.T) {
	r := newRepo(t, testChangelog)
	// Each call answers with the next of the states; the last one stays.
	r.tool("gh", `n=$(cat "${LOG}n" 2>/dev/null || echo 0); echo $((n+1)) > "${LOG}n"
i=0; IFS='|'; for s in $STATES; do last=$s; [ "$i" != "$n" ] || break; i=$((i+1)); done
[ "$last" != error ] || exit 1
[ "$last" = none ] || echo "$last" | tr ' ' '\n'`)
	for _, c := range []struct {
		states string
		ok     bool
		calls  string
	}{
		{"success", true, "1"},
		{"failure success", true, "1"},
		{"none|running|running|success", true, "4"},
		{"error|success", true, "2"},
		{"failure", false, "1"},
		{"failure running|failure cancelled", false, "2"},
		{"none", false, "10"},
		{"running", false, "80"},
	} {
		os.Remove(filepath.Join(r.bin, "log-n"))
		out, err := r.run([]string{"STATES=" + c.states, "GITHUB_SHA=abc", "GITHUB_REF=refs/heads/main"}, "sh", "scripts/ci-passed.sh")
		if (err == nil) != c.ok || strings.TrimSpace(r.log("n")) != c.calls {
			t.Errorf("%s: %v after %s calls\n%s", c.states, err, r.log("n"), out)
		}
	}
	// A tag needs its release notes too.
	for tag, ok := range map[string]bool{"v1.2.0": true, "v9.9.9": false} {
		if out, err := r.run([]string{"STATES=success", "GITHUB_SHA=abc", "GITHUB_REF=refs/tags/" + tag, "GITHUB_REF_NAME=" + tag}, "sh", "scripts/ci-passed.sh"); (err == nil) != ok {
			t.Errorf("%s: %v\n%s", tag, err, out)
		}
	}
}

func TestClaudeCodeUpdate(t *testing.T) {
	propose := func(r *repo, stable string, env ...string) (string, error) {
		r.tool("curl", `printf '%s\n' '`+stable+`'`)
		return r.run(env, "sh", "scripts/claude-code.sh")
	}
	fresh := func() *repo {
		r := newRepo(t, testChangelog)
		r.tool("gh", `printf '%s\n' "$*" >> "${LOG}gh"
case "$*" in
  *"--state all"*) echo "$HAVE" ;;
  *"--state open"*) printf 'claude-code-2.1.356\nclaude-code-2.1.360\n' ;;
  "pr create"*) exit "${CREATE:-0}" ;;
esac`)
		return r
	}
	for _, stable := range []string{"2.1.355", "2.1.352", "2.0.999", "1.9.9", "not a version", "2.1.360\nx", "2.1.360/../x", "2.1.360.1", ""} {
		r := fresh()
		out, err := propose(r, stable)
		if plain := strings.Trim(stable, "0123456789.") == "" && strings.Count(stable, ".") == 2; (err == nil) != plain {
			t.Errorf("%q: %v %s", stable, err, out)
		}
		if r.log("gh") != "" || r.git("branch", "-a") != "* main\n  remotes/origin/main" || r.git("status", "--porcelain") != "" {
			t.Errorf("%q changed something: %s", stable, r.log("gh"))
		}
	}

	r := fresh()
	if out, err := propose(r, "2.1.360"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	diff := r.git("diff", "-U0", "main", "origin/claude-code-2.1.360")
	for _, want := range []string{"\n-ARG CLAUDE_VERSION=2.1.355\n+ARG CLAUDE_VERSION=2.1.360", "\n+- 服务端镜像里的 Claude Code 升级到 2.1.360。", "\n+部署者执行 `remote-cc server update`"} {
		if !strings.Contains(diff, want) {
			t.Errorf("no %q in\n%s", want, diff)
		}
	}
	if n := strings.Count(diff, "\n-") - strings.Count(diff, "\n--- "); n != 1 {
		t.Errorf("%d lines removed, want only the old pin:\n%s", n, diff)
	}
	gh := r.log("gh")
	if i, j := strings.Index(gh, "workflow run ci.yml --ref claude-code-2.1.360"), strings.Index(gh, "pr create --base main --head claude-code-2.1.360"); i < 0 || j < i {
		t.Errorf("gh: %s", gh)
	}
	if !strings.Contains(gh, "pr close claude-code-2.1.356") || strings.Contains(gh, "pr close claude-code-2.1.360") {
		t.Errorf("superseded pull requests: %s", gh)
	}

	// Merged but not released yet: the entry is replaced, not repeated.
	r.git("switch", "-q", "main")
	r.git("reset", "-q", "--hard", "claude-code-2.1.360")
	r.git("push", "-q", "origin", "main")
	if out, err := propose(r, "2.1.361"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	log := r.read("CHANGELOG.md")
	if strings.Count(log, "升级到") != 1 || !strings.Contains(log, "升级到 2.1.361") || strings.Count(log, "remote-cc server update") != 1 {
		t.Errorf("CHANGELOG.md:\n%s", log)
	}

	// Closed by somebody: not opened again.
	r = fresh()
	if out, err := propose(r, "2.1.360", "HAVE=7"); err != nil || strings.Contains(r.log("gh"), "create") {
		t.Errorf("%v %s", err, out)
	}
	// Not allowed to open pull requests: says so.
	r = fresh()
	if out, err := propose(r, "2.1.360", "CREATE=1"); err == nil || !strings.Contains(out, "compare/claude-code-2.1.360") {
		t.Errorf("%v %s", err, out)
	}
}

func TestInstall(t *testing.T) {
	src, err := os.ReadFile("../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	run := func(script, sum string) (home, out string, err error) {
		r := &repo{t, t.TempDir(), filepath.Join(t.TempDir(), "bin")}
		program := "#!/bin/sh\necho v1.2.3\n"
		if sum == "" {
			sum = fmt.Sprintf("%x", sha256.Sum256([]byte(program)))
		}
		r.write("program", program)
		r.write("sums", sum+"  rcc-linux-amd64\n"+sum+"  rcc-linux-arm64\n")
		r.tool("curl", `echo "$*" >> "${LOG}curl"
for a; do case "$out" in next) out=$a ;; esac; [ "$a" != -o ] || out=next; url=$a; done
case "$url" in */SHA256SUMS) cp sums "$out" ;; *) cp program "$out" ;; esac`)
		c := exec.Command("sh")
		c.Stdin = strings.NewReader(script) // curl … | sh
		c.Dir = r.dir
		c.Env = append(os.Environ(), "PATH="+r.bin+":"+os.Getenv("PATH"), "LOG="+r.bin+"/log-", "HOME="+r.dir, "RCC_INSTALL_DIR="+r.dir+"/bin")
		b, err := c.CombinedOutput()
		return r.dir, string(b) + r.log("curl"), err
	}
	home, out, err := run(string(src), "")
	if b, _ := os.ReadFile(home + "/bin/remote-cc"); err != nil || !strings.Contains(string(b), "v1.2.3") {
		t.Errorf("not installed: %v\n%s", err, out)
	}
	home, out, err = run(string(src), strings.Repeat("0", 64))
	if _, serr := os.Stat(home + "/bin/remote-cc"); err == nil || serr == nil || !strings.Contains(out, "checksum mismatch") {
		t.Errorf("installed a file with a wrong checksum: %v\n%s", err, out)
	}
	// A download cut short runs nothing.
	lines := strings.SplitAfter(string(src), "\n")
	for n := 1; n < len(lines)-1; n += 5 {
		if home, out, _ := run(strings.Join(lines[:n], ""), ""); strings.Contains(out, "download") || strings.Contains(out, "http") {
			t.Fatalf("the first %d lines ran: %s", n, out)
		} else if _, err := os.Stat(home + "/bin"); err == nil {
			t.Fatalf("the first %d lines installed something", n)
		}
	}
}
