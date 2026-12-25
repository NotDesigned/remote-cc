package client

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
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

// mirrorScript sends the conversations in a project's folder (D) as a tar
// stream: ID.jsonl, and the files of ID/ (its subagents, large results). The
// rest is not history: memory/ is what Claude Code remembers of the project,
// here and there apart. Its stdin lists the files that are here already
// ("SIZE ./PATH"; a transcript only grows); they are left out. tar ends with
// 1 when another session wrote to a file meanwhile: it is sent as it was.
const mirrorScript = `cd "$D" 2>/dev/null || exit 0
{ cat; echo; find . -type f \( -name '*.jsonl' ! -path './*/*' -o -path './????????-????-????-????-????????????/*' \) -printf '%s %p\n'; } |
  awk '$0 == "" { there = 1; next } !there { here[$0]; next } !($0 in here) { sub(/^[0-9]+ /, ""); print }' |
  tar -cf - -T -
[ $? -le 1 ]`

// mirrorHistory copies the transcripts of the session's working directory
// (projects/<slug> of the history profile, or of the account) from the
// server into the local Claude Code's projects/<slug>.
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
	c := s.conn.Script(false, []string{"-o", "ConnectTimeout=10"}, remote.Vars("D", src)+mirrorScript)
	c.Stdin = strings.NewReader(sizes(dst))
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	c.Stderr = io.Discard
	if err := c.Start(); err != nil {
		return err
	}
	n, err := s.untar(out, dst)
	out.Close() // after a failure here, the server's side must not wait to send the rest
	if werr := c.Wait(); err == nil && werr != nil {
		err = werr
	}
	s.conn.Logf("history mirror: %d file(s) from %s to %s", n, src, dst)
	return err
}

// sizes lists the files under dir as mirrorScript reads them.
func sizes(dir string) string {
	var b strings.Builder
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			rel, _ := filepath.Rel(dir, p)
			fmt.Fprintf(&b, "%d ./%s\n", fi.Size(), filepath.ToSlash(rel))
		}
		return nil
	})
	return b.String()
}

// untar writes the regular files of a tar stream under dst, nothing outside
// it. A transcript only grows: one here that the server's does not begin
// with went on here, and is kept.
func (s *session) untar(r io.Reader, dst string) (int, error) {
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
		if h.Typeflag != tar.TypeReg || name == "." || name == ".." || strings.HasPrefix(name, "../") || path.IsAbs(name) {
			continue
		}
		p := filepath.Join(dst, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return n, err
		}
		// Of its own: another run may be copying the same file.
		f, err := os.CreateTemp(filepath.Dir(p), filepath.Base(p)+".rcc-*")
		if err != nil {
			return n, err
		}
		_, err = io.Copy(f, tr)
		goesOn := false
		if err == nil {
			goesOn, err = beginsWith(f, p)
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil && goesOn {
			err = os.Rename(f.Name(), p)
		}
		if err != nil || !goesOn {
			os.Remove(f.Name())
		}
		if err != nil {
			return n, err
		}
		if !goesOn {
			s.conn.Logf("history mirror: %s went on here; kept", p)
			continue
		}
		os.Chtimes(p, time.Now(), h.ModTime)
		n++
	}
}

// beginsWith reports whether f begins with all of the file at p (which may
// be missing).
func beginsWith(f *os.File, p string) (bool, error) {
	old, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer old.Close()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	a, b := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		n, err := old.Read(a)
		if _, ferr := io.ReadFull(f, b[:n]); ferr != nil || !bytes.Equal(a[:n], b[:n]) {
			return false, nil
		}
		if err == io.EOF {
			return true, nil
		}
		if err != nil {
			return false, err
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
