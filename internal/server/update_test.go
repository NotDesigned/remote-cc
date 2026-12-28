package server

import (
	"os"
	"strings"
	"testing"

	"remote-cc/deploy"
	"remote-cc/internal/remote"
	"remote-cc/internal/scripts"
)

func TestPrintUpdatePending(t *testing.T) {
	var b strings.Builder
	printUpdate(&b, map[string]string{"gateway": "updated", "updated": "bob carol", "pending": "alice(2) dave(1)", "egress": "pending(3)"})
	out := b.String()
	for _, want := range []string{
		"gateway updated (running sessions reconnect",
		"updated: bob carol\n",
		"pending: alice has 2 active session(s); its container will update when its sessions end\n",
		"pending: dave has 1 active session(s)",
		"pending: the egress host has 3 --rcb session(s); it will update when they end\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	b.Reset()
	printUpdate(&b, map[string]string{"egress": "updated"})
	if b.String() != "egress host updated (new image or compose file)\n" {
		t.Errorf("egress updated: %q", b.String())
	}
}

func TestPrintUsersPending(t *testing.T) {
	var b strings.Builder
	printUsers(&b, "user=alice|running|2|1|10M|pending|no\nuser=bob|running|1|0|5M|-|no\negress=pending\nexit=off\n", "host")
	out := b.String()
	if !strings.Contains(out, "UPDATE") || !strings.Contains(out, "pending  no\n") {
		t.Errorf("no UPDATE column: %s", out)
	}
	if strings.Contains(out, "own") || strings.Contains(out, "not yet") {
		t.Errorf("notes on exits nobody set: %s", out)
	}
	if !strings.Contains(out, "gets the server update once its sessions end") || !strings.Contains(out, "egress host: an update waits") {
		t.Errorf("no pending notes: %s", out)
	}
	// An older server prints five fields.
	b.Reset()
	printUsers(&b, "user=alice|running|2|1|10M\n", "host")
	if strings.Contains(b.String(), "pending") || !strings.HasSuffix(b.String(), "10M   -       -\n") {
		t.Errorf("older server: %q", b.String())
	}
}

func TestPrintApplied(t *testing.T) {
	var b strings.Builder
	if err := printApplied(&b, map[string]string{"updated": "carol", "pending": "alice(2)", "failed": "", "later": "alice"}); err != nil {
		t.Error(err)
	}
	for _, want := range []string{"updated: carol\n", "pending: alice has 2 active", "not checked yet: alice; "} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("no %q in:\n%s", want, b.String())
		}
	}
	b.Reset()
	err := printApplied(&b, map[string]string{"updated": "carol", "pending": "alice(1)", "failed": "rcc-bob rcc-dave"})
	if err == nil || !strings.Contains(err.Error(), "rcc-bob rcc-dave") || !strings.Contains(b.String(), "updated: carol\npending: alice has 1") {
		t.Errorf("%v\n%s", err, b.String())
	}
}

func TestPrintUsersExit(t *testing.T) {
	var b strings.Builder
	printUsers(&b, "user=alice|running|2|1|10M|pending|yes, not yet\nuser=bob|running|1|0|5M|-|no (own)\nexit=on\nversion=0.13.0\n", "host")
	for _, want := range []string{"EXIT REQUIRED\n", "pending  yes, not yet\n", "no (own)\n", "the server's setting is on\n", "not yet: the container keeps the network it has",
		"only remote-cc 0.13.0 or newer may start sessions (server require-version); a pending container"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("no %q in:\n%s", want, b.String())
		}
	}
}

// Settings not given stay empty, so that running setup again keeps the
// server's own (server/init.sh). Nor is --image filled in: update keeps the
// configured one, and egress has another default.
func TestInitParamsLeaveSettingsOpen(t *testing.T) {
	c := Config{}
	c.defaults()
	if c.Image != "" || !strings.Contains(c.initParams(), "DEFAULT_IMAGE="+remote.Quote(defaultImage)+"\n") {
		t.Errorf("no --image: Image=%q, init %q", c.Image, c.initParams())
	}
	for _, k := range []string{"DATA", "PORT", "BIND", "GW", "NET", "IMAGE", "PUBLIC_HOST"} {
		if !strings.Contains(c.initParams(), k+"="+remote.Quote("")+"\n") {
			t.Errorf("%s is set: %q", k, c.initParams())
		}
	}
	c = Config{Name: "two", Port: 3000, Image: "reg/x:1"}
	for _, want := range []string{"IMAGE=" + remote.Quote("reg/x:1"), "PORT=" + remote.Quote("3000"), "GW=" + remote.Quote("two-gateway"), "NET=" + remote.Quote("two")} {
		if !strings.Contains(c.initParams(), want+"\n") {
			t.Errorf("no %s", want)
		}
	}
}

// sudo gets a script as one argument, which Linux limits to 128 KiB.
func TestScriptsFitOneArgument(t *testing.T) {
	c := Config{InstallDir: defaultInstallDir, Name: strings.Repeat("n", 100)}
	key := "ssh-rsa " + strings.Repeat("A", 1400)
	params := c.initParams() + c.addParams("alice", []string{key, key, key}) +
		remote.Vars("A", remote.Base64(deploy.ComposeGateway), "B", remote.Base64(deploy.ComposeUser), "C", remote.Base64(deploy.ComposeEgress)) + c.workerParam()
	entries, err := os.ReadDir("../scripts/server")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if n := len(params) + len(scripts.Host("server/"+e.Name())); n >= 128<<10 {
			t.Errorf("%s: up to %d bytes with its parameters", e.Name(), n)
		}
	}
}
