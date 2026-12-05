package remote

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// The shared connection's socket is named the same whether the ssh binary
// is given or left to its default, and as earlier versions named it:
// StopMaster (device join, device remove) must find a master that an
// earlier rcc started, or its old authentication goes on being used.
func TestControlPathName(t *testing.T) {
	dir, err := os.UserCacheDir()
	if err != nil {
		t.Skip(err)
	}
	sum := sha256.Sum256([]byte("ssh\x00me@host\x00-p\x002222"))
	want := filepath.Join(dir, "rcc", "cm", hex.EncodeToString(sum[:8]))
	if len(want) > 100 {
		t.Skip("cache directory too long for a socket path")
	}
	for _, ssh := range []string{"", "ssh"} {
		tg := Target{SSH: ssh, Dest: "me@host", Args: []string{"-p", "2222"}}
		if got := controlPathName(tg); got != want {
			t.Errorf("SSH %q: %s, want %s", ssh, got, want)
		}
	}
}
