package client

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"remote-cc/internal/pathmap"
	"remote-cc/internal/scripts"
)

// write makes the file p with its directories.
func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// client/session.sh and the client agree on the "being replaced" mark.
func TestUpdatingMark(t *testing.T) {
	if !strings.Contains(scripts.Get("client/session.sh"), `echo "`+updatingMark+`" >&2; exit 75`) {
		t.Fatal("client/session.sh does not print the mark the client looks for")
	}
	if !updating("Warning: something\n" + updatingMark + "\n") {
		t.Error("mark not recognised")
	}
	if updating("rcc: rcc-shim is missing on the server\n") {
		t.Error("other start failures are not updates")
	}
}

// A --ttl longer than the gateway allows is an error, not a shorter invite.
func TestDeviceInviteTooLong(t *testing.T) {
	if err := DeviceInvite("no-such-cc", 720*time.Hour); err == nil || !strings.Contains(err.Error(), "at most 168h") {
		t.Errorf("%v", err)
	}
}

// A project on a Windows network path is refused with the reason: the server
// knows no path that begins with two slashes, and with one it is another
// directory here.
func TestNetworkPathRefused(t *testing.T) {
	for _, p := range []string{`\\wsl.localhost\Ubuntu\home\me\proj`, `\\nas\share\proj`} {
		remote := pathmap.ToRemote("windows", p)
		if back := pathmap.ToLocal("windows", path.Clean(remote)); back == p {
			t.Errorf("%s now survives the way to the server and back: no need to refuse it", p)
		}
		s := &session{facts: map[string]string{"home": "/root"}, remote: remote, cwd: remote}
		if err := s.mounts(nil); err == nil || !strings.Contains(err.Error(), "network path") {
			t.Errorf("%s: %v", p, err)
		}
	}
}
