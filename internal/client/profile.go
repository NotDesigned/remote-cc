package client

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"remote-cc/internal/atomicfile"
	"remote-cc/internal/remote"
)

var (
	profileRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	nonHostRe = regexp.MustCompile(`[^a-z0-9_-]+`) // sanitizeHost: runs a profile name leaves out
)

func validProfile(p string) bool {
	return profileRe.MatchString(p) && p != "." && p != ".."
}

// machineProfile returns this computer's default history profile (and
// Claude account): "<hostname>-<8 hex>", generated once and stored in the
// user config dir, so two computers never collide even if they share a
// hostname. The first one is made under the file's lock: two sessions
// starting at once on a new computer must not each pick their own.
func machineProfile() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	f := filepath.Join(dir, "rcc", "profile")
	if b, err := os.ReadFile(f); err == nil {
		if p := strings.TrimSpace(string(b)); validProfile(p) {
			return p, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
		return "", err
	}
	var p string
	err = atomicfile.Update(f, 0o600, func(old []byte) ([]byte, error) {
		if p = strings.TrimSpace(string(old)); validProfile(p) {
			return old, nil // another rcc made it first; Update leaves it alone
		}
		p = sanitizeHost() + "-" + remote.RandHex(4)
		return []byte(p + "\n"), nil
	})
	if err != nil {
		return "", err
	}
	return p, nil
}

func sanitizeHost() string {
	h, _ := os.Hostname()
	h = strings.ToLower(h)
	if i := strings.IndexByte(h, '.'); i > 0 {
		h = h[:i]
	}
	h = nonHostRe.ReplaceAllString(h, "-")
	h = strings.Trim(h, "-")
	if len(h) > 40 {
		h = h[:40]
	}
	if h == "" {
		h = "host"
	}
	return h
}
