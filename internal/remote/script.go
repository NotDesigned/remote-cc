package remote

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"strings"
)

// wrap makes a script runnable by any login shell (bash, zsh, fish, …).
// Long scripts (server admin scripts carry compose files) are compressed:
// Windows refuses command lines over 32767 characters.
func wrap(script string) string {
	plain := `sh -c 'eval "$(printf %s ` + Base64(script) + ` | base64 -d)"'`
	if len(plain) <= maxPlainCommand {
		return plain
	}
	return `sh -c 'eval "$(printf %s ` + gzipBase64(script) + ` | base64 -d | gzip -dc)"'`
}

// stdinLoader runs the script sent as the first stdin line (gzipBase64);
// the rest of stdin is the script's. sh's read takes no more than that line.
const stdinLoader = `sh -c 'IFS= read -r rcc_s && eval "$(printf %s "$rcc_s" | base64 -d | gzip -dc)"'`

func gzipBase64(script string) string {
	var b bytes.Buffer
	w, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
	w.Write([]byte(script))
	w.Close()
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// maxPlainCommand is the longest command sent uncompressed.
const maxPlainCommand = 16 << 10

// Vars renders shell assignments KEY='value' for a script prologue.
func Vars(kv ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(kv); i += 2 {
		fmt.Fprintf(&b, "%s=%s\n", kv[i], Quote(kv[i+1]))
	}
	return b.String()
}

// SetArgs renders `set -- 'a' 'b'` (positional parameters for a script).
func SetArgs(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = Quote(a)
	}
	return strings.TrimSpace("set -- "+strings.Join(q, " ")) + "\n"
}

// Quote quotes s for POSIX sh.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func Base64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// Bool renders b as "1"/"0" for script parameters.
func Bool(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// ParseFacts parses key=value lines (other lines are ignored).
func ParseFacts(out []byte) map[string]string {
	m := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok && k != "" && !strings.ContainsAny(k, " \t") {
			m[k] = strings.TrimSpace(v)
		}
	}
	return m
}
