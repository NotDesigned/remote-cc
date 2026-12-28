package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// server require-exit: the network of a user's container says whether they
// have a way out of their own (lib/docker.sh).

func requireExit(h *fakeHost, name, value string) (string, error) {
	h.t.Helper()
	return h.run("server/require-exit.sh", "", withWorker(h, []string{"NAME=" + name, "VALUE=" + value, "COMPOSE_B64=" + b64("user compose v2\n")})...)
}

func (h *fakeHost) netOf(container string) string {
	return strings.TrimSpace(h.read(filepath.Join(h.fake, "c", container, "netmode")))
}

// gatewayOnExitNet: users on the exit-only network are reachable.
func (h *fakeHost) gatewayOnExitNet() bool {
	return strings.Contains(h.read(filepath.Join(h.fake, "c/gw/networks")), "net-exit-only\n")
}

// upToDate brings everything to updateParams' files, so that the next server
// update has only what the test then breaks.
func (h *fakeHost) upToDate() {
	h.t.Helper()
	h.run("server/update.sh", "", updateParams()...)
	if out, err := h.run("server/update.sh", "", updateParams()...); err != nil || !strings.Contains(out, "uptodate=1") {
		h.t.Fatalf("%v %q", err, out)
	}
}

// exitNetLeft is what there still is of the exit-only network.
func (h *fakeHost) exitNetLeft() string {
	var left []string
	if exists(filepath.Join(h.fake, "net/net-exit-only")) {
		left = append(left, "the network")
	}
	if exists(filepath.Join(h.dir, "compose.override.yml")) {
		left = append(left, "the gateway's compose.override.yml")
	}
	if h.gatewayOnExitNet() {
		left = append(left, "the gateway on it")
	}
	return strings.Join(left, ", ")
}

func TestRequireExit(t *testing.T) {
	h := newFakeHost(t, "alice", "bob", "carol")
	setting := filepath.Join(h.dir, "require-exit")

	// Nobody would have a network without an egress host.
	if _, err := requireExit(h, "", "on"); err == nil || !strings.Contains(h.stderr, "no running egress host") || exists(setting) || h.composeLog() != "" {
		t.Fatalf("without an egress host: %v %q %q", err, h.stderr, h.composeLog())
	}
	egressHost(t, h, "sha:e1")
	h.write(filepath.Join(h.fake, "c/net-egress/running"), "looping")
	if _, err := requireExit(h, "alice", "on"); err == nil || exists(filepath.Join(h.dir, "users/alice/require-exit")) {
		t.Fatalf("with an egress host that does not stay up: %v", err)
	}
	h.write(filepath.Join(h.fake, "c/net-egress/running"), "true")
	h.write(filepath.Join(h.fake, "no-macvlan"), "")
	if _, err := requireExit(h, "", "on"); err == nil || exists(setting) || h.composeLog() != "" {
		t.Fatalf("without macvlan: %v %q", err, h.composeLog())
	}
	os.Remove(filepath.Join(h.fake, "no-macvlan"))
	h.write(filepath.Join(h.fake, "connect-fails"), "")
	if _, err := requireExit(h, "", "on"); err == nil || !strings.Contains(h.stderr, "nothing was changed") || exists(setting) || h.exitNetLeft() != "" {
		t.Fatalf("the gateway cannot join: %v %q, left: %s", err, h.stderr, h.exitNetLeft())
	}
	os.Remove(filepath.Join(h.fake, "connect-fails"))
	mine := filepath.Join(h.dir, "users/bob/compose.override.yml")
	h.write(mine, "services: {}\n")
	if _, err := requireExit(h, "", "on"); err == nil || exists(setting) || h.read(mine) != "services: {}\n" {
		t.Fatalf("over the deployer's own compose.override.yml: %v", err)
	}
	if _, err := requireExit(h, "bob", "off"); err != nil || !exists(mine) {
		t.Fatalf("off removed the deployer's file, or: %v", err)
	}
	if _, err := requireExit(h, "bob", "default"); err != nil {
		t.Fatal(err)
	}
	os.Remove(mine)

	// carol keeps her own way out; alice's sessions are not cut off.
	if out, err := requireExit(h, "carol", "off"); err != nil || h.composeLog() != "" {
		t.Fatalf("a setting that changes nothing: %v %q %q", err, out, h.composeLog())
	}
	h.write(filepath.Join(h.fake, "c/rcc-alice/sessions"), "2\n")
	out, err := requireExit(h, "", "on")
	if err != nil || !strings.Contains(out, "updated= bob\n") || !strings.Contains(out, "pending= alice(2)\n") {
		t.Fatalf("%v %q", err, out)
	}
	if n := h.read(filepath.Join(h.fake, "net/net-exit-only")); !strings.Contains(n, "-d macvlan --internal") {
		t.Errorf("the network: %q", n)
	}
	if h.netOf("rcc-bob") != "net-exit-only" || !h.gatewayOnExitNet() {
		t.Errorf("bob is on %q, gateway connected %v", h.netOf("rcc-bob"), h.gatewayOnExitNet())
	}
	if log := h.composeLog(); strings.Contains(log, "alice") || strings.Contains(log, "carol") {
		t.Errorf("recreated: %q", log)
	}
	if !strings.Contains(h.read(filepath.Join(h.fake, "exec.log")), "rcc-alice touch -f /run/rcc-exit-required") {
		t.Error("alice's container does not turn new sessions without --rcb away")
	}
	if !strings.Contains(h.read(filepath.Join(h.fake, "worker.log")), "pending-worker.sh") {
		t.Error("no worker was started for alice")
	}
	list, _ := h.run("server/user-list.sh", "")
	for _, want := range []string{"|pending|yes, not yet\n", "|-|yes\n", "|-|no (own)\n", "\nexit=on\n"} {
		if !strings.Contains(list, want) {
			t.Errorf("server user list has no %q: %q", want, list)
		}
	}

	// Her sessions end: the worker moves her.
	h.write(filepath.Join(h.fake, "c/rcc-alice/sessions"), "0\n")
	if out, err := h.run("server/pending.sh", ""); err != nil || h.netOf("rcc-alice") != "net-exit-only" {
		t.Fatalf("worker: %v %q, alice is on %q", err, out, h.netOf("rcc-alice"))
	}

	// A new gateway is connected again, and everything else leaves the users where they are.
	newImage(h)
	if out, err := h.run("server/update.sh", "", updateParams()...); err != nil || !h.gatewayOnExitNet() ||
		h.netOf("rcc-alice") != "net-exit-only" || h.netOf("rcc-carol") != "net" {
		t.Fatalf("server update: %v %q, gateway connected %v, alice on %q, carol on %q", err, out, h.gatewayOnExitNet(), h.netOf("rcc-alice"), h.netOf("rcc-carol"))
	}
	for _, c := range []struct {
		script string
		params []string
	}{
		{"server/user-rebuild.sh", []string{"NAME=alice", "FORCE=0"}},
		{"server/user-add.sh", []string{"NAME=dave", "KEYS_B64=", "COMPOSE_B64=" + b64("user compose\n")}},
	} {
		if out, err := h.run(c.script, "", c.params...); err != nil {
			t.Fatalf("%s: %v %q", c.script, err, out)
		}
	}
	for _, u := range []string{"alice", "dave"} {
		if h.netOf("rcc-"+u) != "net-exit-only" {
			t.Errorf("%s is on %q", u, h.netOf("rcc-"+u))
		}
	}

	// Off again, but for one user.
	if out, err := requireExit(h, "bob", "on"); err != nil || h.composeLog() != "" {
		t.Fatalf("bob: %v %q %q", err, out, h.composeLog())
	}
	if out, err := requireExit(h, "", "off"); err != nil || h.netOf("rcc-alice") != "net" || h.netOf("rcc-bob") != "net-exit-only" {
		t.Fatalf("off: %v %q, alice on %q, bob on %q", err, out, h.netOf("rcc-alice"), h.netOf("rcc-bob"))
	}
	if out, err := requireExit(h, "bob", "default"); err != nil || h.netOf("rcc-bob") != "net" || exists(filepath.Join(h.dir, "users/bob/require-exit")) {
		t.Fatalf("bob's own setting dropped: %v %q, he is on %q", err, out, h.netOf("rcc-bob"))
	}
	if _, err := requireExit(h, "nobody", "on"); err == nil {
		t.Error("a user who does not exist")
	}
}

// Once no user needs the network, the gateway leaves it, without being made
// again: a gateway that names a network that is gone would not start.
func TestExitNetworkGoes(t *testing.T) {
	h := newFakeHost(t, "alice", "bob")
	egressHost(t, h, "sha:e1")
	set := func(name, value string) {
		t.Helper()
		if out, err := requireExit(h, name, value); err != nil {
			t.Fatalf("%s %s: %v %q", name, value, err, out)
		}
	}
	set("", "on")
	if o := h.read(filepath.Join(h.dir, "compose.override.yml")); !strings.Contains(o, "exit-only:\n        priority: -1\n") {
		t.Errorf("it may become the gateway's main network: %q", o)
	}
	set("bob", "off")
	if h.exitNetLeft() == "" {
		t.Fatal("gone while alice is on it")
	}
	h.write(filepath.Join(h.fake, "c/rcc-alice/sessions"), "1\n")
	set("", "off")
	if !h.gatewayOnExitNet() {
		t.Fatal("alice's running session lost the gateway")
	}
	h.write(filepath.Join(h.fake, "c/rcc-alice/sessions"), "0\n")
	if out, err := h.run("server/pending.sh", ""); err != nil || h.netOf("rcc-alice") != "net" || h.exitNetLeft() != "" {
		t.Fatalf("worker: %v %q, alice on %q, left: %s", err, out, h.netOf("rcc-alice"), h.exitNetLeft())
	}
	if log := h.composeLog(); strings.Contains(log, h.dir+" compose up") {
		t.Errorf("the gateway was made again: %q", log)
	}
	// By the setting itself, and with the last user who needed it.
	set("", "on")
	set("", "off")
	if left := h.exitNetLeft(); left != "" {
		t.Errorf("off left %s", left)
	}
	set("alice", "on")
	if out, err := h.run("server/user-remove.sh", "", "NAME=alice", "PURGE=0", "FORCE=0"); err != nil {
		t.Fatalf("%v %q", err, out)
	}
	if left := h.exitNetLeft(); left != "" {
		t.Errorf("server user remove left %s", left)
	}
	// A gateway whose main network it is has to be made again.
	set("bob", "on")
	h.container("gw", map[string]string{"netmode": "net-exit-only\n"})
	set("bob", "off")
	if left := h.exitNetLeft(); left != "" || h.netOf("gw") != "net" {
		t.Errorf("left %s; the gateway's main network is %q", left, h.netOf("gw"))
	}
}

// The network was removed while nothing ran on it: server update makes what
// needs it start again, and forgets it if nobody does.
func TestUpdateWithoutExitNetwork(t *testing.T) {
	for _, needed := range []bool{true, false} {
		h := newFakeHost(t, "alice")
		egressHost(t, h, "sha:e1")
		if out, err := requireExit(h, "", "on"); err != nil {
			t.Fatalf("%v %q", err, out)
		}
		h.upToDate()
		h.container("gw", map[string]string{"running": "false\n", "lost-network": ""})
		h.container("rcc-alice", map[string]string{"running": "false\n", "lost-network": ""})
		os.Remove(filepath.Join(h.fake, "net/net-exit-only"))
		if !needed {
			os.Remove(filepath.Join(h.dir, "require-exit"))
			os.Remove(filepath.Join(h.dir, "users/alice/compose.override.yml"))
			h.container("rcc-alice", map[string]string{"netmode": "net\n"})
			os.Remove(filepath.Join(h.fake, "c/rcc-alice/lost-network"))
		}
		out, err := h.run("server/update.sh", "", updateParams()...)
		if err != nil {
			t.Fatalf("needed %v: %v %q", needed, err, out)
		}
		for _, c := range []string{"gw", "rcc-alice"} {
			if strings.TrimSpace(h.read(filepath.Join(h.fake, "c", c, "running"))) != "true" {
				t.Errorf("needed %v: %s does not run", needed, c)
			}
		}
		if needed && (!h.gatewayOnExitNet() || h.netOf("rcc-alice") != "net-exit-only") || !needed && h.exitNetLeft() != "" {
			t.Errorf("needed %v: alice on %q, there is: %s", needed, h.netOf("rcc-alice"), h.exitNetLeft())
		}
	}
}

// One user's container cannot be replaced: the others are still reported.
func TestSettingReportsFailures(t *testing.T) {
	h := newFakeHost(t, "alice", "bob", "carol")
	egressHost(t, h, "sha:e1")
	h.write(filepath.Join(h.fake, "c/rcc-alice/sessions"), "1\n")
	h.write(filepath.Join(h.fake, "compose-fails"), "users/bob")
	for script, params := range map[string][]string{"server/require-exit.sh": {"NAME=", "VALUE=on"}, "server/require-version.sh": {"VERSION=0.13.0"}} {
		out, err := h.run(script, "", withWorker(h, append(params, "COMPOSE_B64="+b64("user compose\n")))...)
		if err != nil || !strings.Contains(out, "updated= carol\npending= alice(1)\nfailed= rcc-bob\n") {
			t.Errorf("%s: %v %q", script, err, out)
		}
		if !exists(filepath.Join(h.dir, "users/bob/update-pending")) {
			t.Errorf("%s: bob is not tried again", script)
		}
	}
}

// Changed back while sessions run: the container is not taken for one that
// is about to lose its network any more.
func TestRequireExitTakenBack(t *testing.T) {
	h := newFakeHost(t, "alice")
	egressHost(t, h, "sha:e1")
	h.write(filepath.Join(h.fake, "c/rcc-alice/sessions"), "1\n")
	for _, v := range []string{"on", "off"} {
		if out, err := requireExit(h, "alice", v); err != nil || !strings.Contains(out, "pending= alice(1)") {
			t.Fatalf("%s: %v %q", v, err, out)
		}
	}
	if log := h.read(filepath.Join(h.fake, "exec.log")); strings.LastIndex(log, "rm -f /run/rcc-exit-required") < strings.LastIndex(log, "touch -f /run/rcc-exit-required") {
		t.Errorf("the mark is left: %q", log)
	}
	if exists(filepath.Join(h.dir, "users/alice/compose.override.yml")) {
		t.Error("she would still get the other network")
	}
}

// server update puts right what does not match the setting: a user whom an
// older remote-cc added, or a gateway made by hand.
func TestUpdateRestoresExit(t *testing.T) {
	h := newFakeHost(t, "alice")
	egressHost(t, h, "sha:e1")
	if out, err := requireExit(h, "", "on"); err != nil {
		t.Fatalf("%v %q", err, out)
	}
	h.upToDate()
	h.container("rcc-alice", map[string]string{"netmode": "net\n"})
	os.Remove(filepath.Join(h.dir, "users/alice/compose.override.yml"))
	os.Remove(filepath.Join(h.fake, "c/gw/networks"))
	if list, _ := h.run("server/user-list.sh", ""); !strings.Contains(list, "|-|yes, not yet\n") {
		t.Errorf("server user list: %q", list)
	}
	out, err := h.run("server/update.sh", "", updateParams()...)
	if err != nil || strings.Contains(out, "uptodate=1") || h.netOf("rcc-alice") != "net-exit-only" || !h.gatewayOnExitNet() {
		t.Fatalf("%v %q, alice on %q, gateway connected %v", err, out, h.netOf("rcc-alice"), h.gatewayOnExitNet())
	}
	if out, _ := h.run("server/update.sh", "", updateParams()...); !strings.Contains(out, "uptodate=1") {
		t.Errorf("not up to date after that: %q", out)
	}
}

// server remove takes the setting, the network and its files along.
func TestRemoveExit(t *testing.T) {
	h := newFakeHost(t, "alice")
	egressHost(t, h, "sha:e1")
	if out, err := requireExit(h, "", "on"); err != nil {
		t.Fatalf("%v %q", err, out)
	}
	if out, err := h.run("server/remove.sh", "", "PURGE=0"); err != nil {
		t.Fatalf("%v %q", err, out)
	}
	left, _ := filepath.Glob(filepath.Join(h.dir, "[^.]*"))
	if len(left) != 0 || exists(filepath.Join(h.fake, "net/net-exit-only")) {
		t.Errorf("left behind: %q", left)
	}
}

// server require-version: every container gets the oldest version it lets in,
// and one with sessions is told at once.
func TestRequireVersion(t *testing.T) {
	h := newFakeHost(t, "alice", "bob")
	set := func(v string) (string, error) {
		return h.run("server/require-version.sh", "", withWorker(h, []string{"VERSION=" + v, "COMPOSE_B64=" + b64("user compose v2\n")})...)
	}
	envOf := func(u string) string { return strings.TrimSpace(h.read(filepath.Join(h.fake, "c/rcc-"+u, "env"))) }
	setting, gw := filepath.Join(h.dir, "require-version"), filepath.Join(h.fake, "c/gw")

	h.write(filepath.Join(gw, "old-image"), "")
	if _, err := set("0.13.0"); err == nil || !strings.Contains(h.stderr, "run server update first") || exists(setting) {
		t.Fatalf("an image that cannot check: %v %q", err, h.stderr)
	}
	os.Remove(filepath.Join(gw, "old-image"))
	h.write(filepath.Join(gw, "release"), "0.13.2\n")
	for _, v := range []string{"0.13.3", "0.14.0", "1.0.0"} {
		if _, err := set(v); err == nil || !strings.Contains(h.stderr, "runs remote-cc 0.13.2") || exists(setting) || h.composeLog() != "" {
			t.Fatalf("%s, newer than the server: %v %q", v, err, h.stderr)
		}
	}
	h.write(filepath.Join(h.fake, "c/rcc-alice/sessions"), "1\n")
	for _, v := range []string{"0.13.2", "0.13.0"} {
		out, err := set(v)
		if err != nil || !strings.Contains(out, "updated= bob\n") || !strings.Contains(out, "pending= alice(1)\n") || envOf("bob") != "RCC_REQUIRE_VERSION="+v {
			t.Fatalf("%s: %v %q, bob has %q", v, err, out, envOf("bob"))
		}
		if m := h.read(filepath.Join(h.fake, "c/rcc-alice/fs/rcc-require-version")); m != v+"\n" {
			t.Errorf("alice's sessions are checked for %q", m)
		}
	}
	// Her container has the check; one that waits for the image with it has not.
	for old, want := range map[bool]string{false: "later=\n", true: "later= alice\n"} {
		if old {
			h.write(filepath.Join(h.fake, "c/rcc-alice/old-image"), "")
		}
		if out, err := set("0.13.0"); err != nil || !strings.HasSuffix(out, want) {
			t.Errorf("old image %v: %v %q", old, err, out)
		}
	}
	if list, _ := h.run("server/user-list.sh", ""); !strings.Contains(list, "\nversion=0.13.0\n") {
		t.Errorf("server user list: %q", list)
	}
	// Beside the other setting, and kept by it and by server update.
	egressHost(t, h, "sha:e1")
	if out, err := requireExit(h, "bob", "on"); err != nil || envOf("bob") != "RCC_EXIT_REQUIRED=1\nRCC_REQUIRE_VERSION=0.13.0" || h.netOf("rcc-bob") != "net-exit-only" {
		t.Fatalf("with an exit: %v %q, bob has %q", err, out, envOf("bob"))
	}
	// Any version again, also for alice, whose sessions still run.
	if out, err := set(""); err != nil || envOf("bob") != "RCC_EXIT_REQUIRED=1" || exists(setting) || exists(filepath.Join(h.dir, "users/alice/compose.override.yml")) {
		t.Fatalf("off: %v %q, bob has %q", err, out, envOf("bob"))
	}
	if m := h.read(filepath.Join(h.fake, "c/rcc-alice/fs/rcc-require-version")); m != "" {
		t.Errorf("alice's sessions are still checked for %q", m)
	}
	// An image of the deployer's own that does not say its release.
	h.write(filepath.Join(gw, "release"), "claude-2.1.330\n")
	if out, err := set("0.13.0"); err != nil {
		t.Fatalf("%v %q", err, out)
	}
	// A new user has it from the start.
	if out, err := h.run("server/user-add.sh", "", "NAME=carol", "KEYS_B64=", "COMPOSE_B64="+b64("user compose\n")); err != nil || envOf("carol") != "RCC_REQUIRE_VERSION=0.13.0" {
		t.Errorf("carol: %v %q, has %q", err, out, envOf("carol"))
	}
}

// A server that never required an exit has nothing of it.
func TestNoExitNetworkByDefault(t *testing.T) {
	h := newFakeHost(t, "alice")
	newImage(h)
	if out, err := h.run("server/update.sh", "", updateParams()...); err != nil {
		t.Fatalf("%v %q", err, out)
	}
	if exists(filepath.Join(h.fake, "net")) || exists(filepath.Join(h.dir, "compose.override.yml")) || h.gatewayOnExitNet() || h.netOf("rcc-alice") != "net" {
		t.Errorf("alice is on %q", h.netOf("rcc-alice"))
	}
}

// The probe tells the client that a session needs --rcb: by the network the
// container was made for, or because it is about to lose its own.
func TestProbeExitRequired(t *testing.T) {
	d := t.TempDir()
	environ := filepath.Join(d, "environ")
	probe := func() bool {
		t.Helper()
		out, err := exec.Command("sh", "-c", strings.NewReplacer("/proc/1/environ", environ, "/run/rcc-", d+"/rcc-").Replace(Get("client/probe.sh"))).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(out), "\nexit_required=1\n")
	}
	if probe() {
		t.Error("a container that does not say what it is")
	}
	for env, want := range map[string]bool{
		"PATH=/bin\x00HOME=/root\x00":                        false,
		"PATH=/bin\x00RCC_EXIT_REQUIRED=1\x00HOME=/root\x00": true,
	} {
		os.WriteFile(environ, []byte(env), 0o600)
		if probe() != want {
			t.Errorf("%q: exit required %v", env, !want)
		}
	}
	os.WriteFile(environ, []byte("PATH=/bin\x00"), 0o600)
	os.WriteFile(filepath.Join(d, "rcc-exit-required"), nil, 0o600)
	if !probe() {
		t.Error("a container that waits to be replaced")
	}
}
