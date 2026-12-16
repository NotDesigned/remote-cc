package client

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"remote-cc/internal/pathmap"
)

// Claude Code on the server reads the files and directories its arguments
// name, but a program that runs claude names them on this computer. So
// before the session starts, rcc turns them into something the server has:
//
//   - --settings, --agents, --mcp-config, --system-prompt-file name files
//     (or hold JSON): rcc reads them here and writes their contents into
//     the session's directory on the server (argFile), the argument then
//     naming that copy. (Claude Code starts an MCP server that runs as a
//     command through CLAUDE_CODE_SHELL_PREFIX: it runs here, as it would
//     without rcc.)
//   - --append-system-prompt-file: its text becomes --append-system-prompt
//     (merged with remote-cc's own by withSystemPrompt).
//   - --add-dir and --plugin-dir name directories (a plugin may be a .zip:
//     its directory): they are mounted at the same path, like the project.
//
// A file or directory that does not exist here is left as it is: it may be
// one on the server.

// argFile is a file written into the session's directory on the server
// before claude starts.
type argFile struct {
	Name    string // under RUN
	Content []byte
}

// argsEnv is what rewriteArgs needs.
type argsEnv struct {
	Cwd  string // the directory relative paths are relative to (here)
	Run  string // the session's directory on the server
	GOOS string // this computer's system (path forms)
}

// rewritten is rewriteArgs' result.
type rewritten struct {
	Args  []string
	Files []argFile
	Dirs  []string // directories here (native, absolute) to mount
	MCP   [][]byte // the MCP configurations (--mcp-config), as read
}

// fileFlags take one file or JSON; variadicFlags take values up to the next
// option (as claude reads them); dirFlags name directories.
var (
	fileFlags     = map[string]bool{"--settings": true, "--agents": true, "--system-prompt-file": true, "--append-system-prompt-file": true}
	variadicFlags = map[string]bool{"--mcp-config": true, "--add-dir": true}
	dirFlags      = map[string]bool{"--add-dir": true, "--plugin-dir": true}
)

// rewriteArgs changes claude's arguments as described above.
func rewriteArgs(args []string, e argsEnv) (rewritten, error) {
	if e.GOOS == "" {
		e.GOOS = runtime.GOOS
	}
	var r rewritten
	n := 0 // files written
	file := func(base string, content []byte) string {
		n++
		name := fmt.Sprintf("arg-%d-%s", n, base)
		r.Files = append(r.Files, argFile{Name: name, Content: content})
		return e.Run + "/" + name
	}
	// value rewrites one value of flag.
	value := func(flag, v string) (string, error) {
		switch {
		case flag == "--mcp-config":
			b, isFile, err := e.readJSONOrFile(v)
			if err != nil || b == nil {
				return v, err
			}
			r.MCP = append(r.MCP, b)
			if !isFile && len(mcpLoopbackPorts(b)) == 0 {
				return v, nil
			}
			// A file, or one whose loopback ports the daemon may change.
			return file("mcp.json", b), nil
		case flag == "--settings" || flag == "--agents":
			b, isFile, err := e.readJSONOrFile(v)
			if err != nil || !isFile {
				return v, err
			}
			return file(strings.TrimPrefix(flag, "--")+".json", b), nil
		case flag == "--system-prompt-file":
			b, err := e.read(v)
			if err != nil || b == nil {
				return v, err
			}
			return file("system-prompt.txt", b), nil
		case dirFlags[flag]:
			p := e.abs(v)
			fi, err := os.Stat(p)
			if err != nil {
				return v, nil
			}
			if real, err := filepath.EvalSymlinks(p); err == nil {
				p = real
			}
			dir := p
			if !fi.IsDir() {
				dir = filepath.Dir(p) // a plugin .zip
			}
			r.Dirs = append(r.Dirs, dir)
			return pathmap.ToRemote(e.GOOS, p), nil
		}
		return v, nil
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			r.Args = append(r.Args, args[i:]...)
			break
		}
		flag, inline, hasInline := strings.Cut(a, "=")
		if !strings.HasPrefix(a, "--") || !(fileFlags[flag] || variadicFlags[flag] || dirFlags[flag]) {
			r.Args = append(r.Args, a)
			continue
		}
		if flag == "--append-system-prompt-file" {
			v := inline
			if !hasInline {
				if i+1 >= len(args) {
					r.Args = append(r.Args, a)
					continue
				}
				i++
				v = args[i]
			}
			b, err := e.read(v)
			if err != nil {
				return r, err
			}
			if b == nil {
				r.Args = append(r.Args, flag, v)
				continue
			}
			r.Args = append(r.Args, "--append-system-prompt", string(b))
			continue
		}
		var vals []string
		switch {
		case hasInline:
			vals = []string{inline}
		case variadicFlags[flag]:
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				vals = append(vals, args[i])
			}
		case i+1 < len(args):
			i++
			vals = []string{args[i]}
		}
		if len(vals) == 0 {
			r.Args = append(r.Args, a)
			continue
		}
		out := []string{flag}
		for _, v := range vals {
			nv, err := value(flag, v)
			if err != nil {
				return r, err
			}
			out = append(out, nv)
		}
		if hasInline {
			r.Args = append(r.Args, flag+"="+out[1])
		} else {
			r.Args = append(r.Args, out...)
		}
	}
	return r, nil
}

// abs is p relative to e.Cwd, cleaned.
func (e argsEnv) abs(p string) string {
	if strings.HasPrefix(p, "~/") || p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(e.Cwd, p)
	}
	return filepath.Clean(p)
}

// read reads the file p names here; nil when there is no such file.
func (e argsEnv) read(p string) ([]byte, error) {
	b, err := os.ReadFile(e.abs(p))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", p, err)
	}
	return b, nil
}

// readJSONOrFile is v's JSON: v itself when it is JSON (as claude tells
// them apart: it starts with "{"), else the file it names here (nil when
// there is none).
func (e argsEnv) readJSONOrFile(v string) (b []byte, isFile bool, err error) {
	if strings.HasPrefix(strings.TrimSpace(v), "{") {
		return []byte(v), false, nil
	}
	b, err = e.read(v)
	return b, b != nil, err
}
