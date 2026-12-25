package client

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"remote-cc/internal/remote"
	"remote-cc/internal/scripts"
)

// projectSlug is the name Claude Code gives a working directory's folder
// under projects/: every UTF-16 unit that is not an ASCII letter or digit
// becomes "-" (/home/me/proj: -home-me-proj; C:\me\proj: C--me-proj), and a
// name over 200 is cut there and gets a hash of the path.
func projectSlug(dir string) string {
	units := utf16.Encode([]rune(dir))
	b := make([]byte, len(units))
	var hash int32
	for i, u := range units {
		hash = hash*31 + int32(u)
		b[i] = '-'
		if u >= 'a' && u <= 'z' || u >= 'A' && u <= 'Z' || u >= '0' && u <= '9' {
			b[i] = byte(u)
		}
	}
	if len(b) <= 200 {
		return string(b)
	}
	return string(b[:200]) + "-" + strconv.FormatInt(max(int64(hash), -int64(hash)), 36)
}

// localConfigDir is the local Claude Code's configuration directory.
func localConfigDir() (string, error) {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".claude"), err
}

// mirrorHistory copies the transcripts of the session's working directory
// (projects/<slug> of the history profile, or of the account) from the
// server into the local Claude Code's projects/<slug>, file by file: files
// there that are not on the server are kept.
func (s *session) mirrorHistory() error {
	base := s.ccfg
	if s.prof != "" {
		base = s.prof
	}
	src := base + "/projects/" + projectSlug(s.cwd)
	cfg, err := localConfigDir()
	if err != nil {
		return err
	}
	dst := filepath.Join(cfg, "projects", projectSlug(s.localCwd))
	c := s.conn.Script(false, []string{"-o", "ConnectTimeout=10"}, remote.Vars("D", src)+`cd "$D" 2>/dev/null || exit 0
exec tar -cf - .`)
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	c.Stderr = io.Discard
	if err := c.Start(); err != nil {
		return err
	}
	n, err := untar(out, dst)
	out.Close() // after a failure here, the server's side must not wait to send the rest
	if werr := c.Wait(); err == nil && werr != nil {
		err = werr
	}
	s.conn.Logf("history mirror: %d file(s) from %s to %s", n, src, dst)
	return err
}

// untar writes the regular files and directories of a tar stream under
// dst, nothing outside it.
func untar(r io.Reader, dst string) (int, error) {
	tr := tar.NewReader(r)
	n := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if name == "." || name == ".." || strings.HasPrefix(name, "../") || path.IsAbs(name) {
			continue
		}
		p := filepath.Join(dst, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o700); err != nil {
				return n, err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return n, err
			}
			f, err := os.OpenFile(p+".rcc-tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				return n, err
			}
			_, err = io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err == nil {
				err = os.Rename(p+".rcc-tmp", p)
			}
			if err != nil {
				os.Remove(p + ".rcc-tmp")
				return n, err
			}
			os.Chtimes(p, time.Now(), h.ModTime)
			n++
		}
	}
}

// ClaudeVersion is `claude --version` of the container's Claude Code,
// without a session (programs ask it before anything else). It is kept for
// a few minutes.
func ClaudeVersion(t remote.Target) (string, error) {
	cache := ""
	if d, err := os.UserCacheDir(); err == nil {
		cache = filepath.Join(d, "rcc", "claude-version-"+projectSlug(t.Dest))
		if fi, err := os.Stat(cache); err == nil && time.Since(fi.ModTime()) < versionKeep {
			if b, err := os.ReadFile(cache); err == nil && len(b) > 0 {
				return strings.TrimSpace(string(b)), nil
			}
		}
	}
	conn, err := remote.Open(t)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	f, err := conn.Facts(scripts.Get("client/probe.sh") + "\n" + `[ -z "$c" ] || echo "claude_version=$("$c" --version 2>/dev/null | head -n 1)"`)
	if err != nil {
		return "", err
	}
	v := f["claude_version"]
	if v == "" {
		return "", fmt.Errorf("claude was not found on %s", t.Dest)
	}
	if cache != "" {
		os.MkdirAll(filepath.Dir(cache), 0o700)
		os.WriteFile(cache, []byte(v+"\n"), 0o600)
	}
	return v, nil
}

// versionKeep is how long ClaudeVersion's answer is kept.
var versionKeep = 10 * time.Minute
