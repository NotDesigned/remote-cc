package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// launch runs client/launch.sh with a stand-in nsenter that prints its
// arguments and the environment claude would get, one item per line.
func launch(t *testing.T, env ...string) (string, int) {
	t.Helper()
	root := t.TempDir()
	run, bin := filepath.Join(root, "run"), filepath.Join(root, "bin")
	os.MkdirAll(run, 0o700)
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(run, "pid"), []byte("4242\n"), 0o600)
	os.WriteFile(filepath.Join(run, "token"), []byte("tok\n"), 0o600)
	os.WriteFile(filepath.Join(bin, "nsenter"), []byte(`#!/bin/sh
for a in "$@"; do echo "arg $a"; done
for k in RCC_ROOT RCC_SOCK RCC_TOKEN RCC_EGRESS_NODE IS_SANDBOX CLAUDE_CONFIG_DIR; do
  eval "v=\${$k-unset}"; echo "env $k=$v"
done
`), 0o755)
	cmd := exec.Command("sh", "-c", Client("client/launch.sh"), "sh", "--resume", "x y")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "R=/home/me/proj", "RUN="+run,
		"CACHE=/c", "SHIM_SHA=abc", "CLAUDE=/usr/bin/claude", "ACCT_DIR=")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.Output()
	if ee, ok := err.(*exec.ExitError); ok {
		return string(out), ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(out), 0
}

func TestLaunchRunsClaude(t *testing.T) {
	inner := []string{"-t", "4242", "-m", "--", "sh", "-c", `cd "$1" && shift && exec "$@"`, "sh", "/home/me/proj"}
	args := func(argv ...string) string {
		var b strings.Builder
		for _, a := range append(append([]string(nil), inner...), argv...) {
			b.WriteString("arg " + a + "\n")
		}
		return b.String()
	}
	out, code := launch(t, "SANDBOX=1")
	if code != 0 || !strings.HasPrefix(out, args("/usr/bin/claude", "--resume", "x y")) {
		t.Fatalf("plain session: exit %d\n%s", code, out)
	}
	for _, want := range []string{"env RCC_ROOT=/home/me/proj\n", "env RCC_SOCK=unix:", "env RCC_TOKEN=tok\n", "env IS_SANDBOX=1\n", "env RCC_EGRESS_NODE=unset\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("plain session lacks %q:\n%s", want, out)
		}
	}
	// --remote-git: the git shim is off, the rg shim still needs the root.
	if out, _ := launch(t, "LOCAL_GIT=0"); !strings.Contains(out, "env RCC_ROOT=/home/me/proj\n") {
		t.Errorf("--remote-git:\n%s", out)
	}
	// --rcb: claude runs only through netexec, which enters the node.
	out, code = launch(t, "RCB_NODE=n1", "ACCT_DIR=/acct/rcb-p1")
	if code != 0 || !strings.HasPrefix(out, args("/c/shims/abc/rcc-shim", "__rcc-netexec", "--", "/usr/bin/claude", "--resume", "x y")) {
		t.Fatalf("--rcb session: exit %d\n%s", code, out)
	}
	for _, want := range []string{"env RCC_EGRESS_NODE=n1\n", "env CLAUDE_CONFIG_DIR=/acct/rcb-p1\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("--rcb session lacks %q:\n%s", want, out)
		}
	}
	// An rcb account never runs outside its node.
	if out, code := launch(t, "ACCT_DIR=/acct/rcb-p1"); code != 2 || strings.Contains(out, "arg ") {
		t.Errorf("rcb account without a node: exit %d\n%s", code, out)
	}
}
