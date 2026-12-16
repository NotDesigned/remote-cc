package client

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
//     naming that copy. MCP servers that run as a command (stdio) are
//     rewritten to run here (localMCP), as they would without rcc.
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
	// MCP rewrites an MCP configuration (nil: left as it is).
	MCP func(cfg []byte) ([]byte, error)
}

// rewritten is rewriteArgs' result.
type rewritten struct {
	Args  []string
	Files []argFile
	Dirs  []string // directories here (native, absolute) to mount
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
			if e.MCP != nil {
				if b, err = e.MCP(b); err != nil {
					return v, fmt.Errorf("--mcp-config %s: %w", v, err)
				}
			} else if !isFile {
				return v, nil
			}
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

// localMCP rewrites the MCP servers of cfg (an --mcp-config) that run as a
// command (stdio) to run on this computer: on the server, the command
// becomes rcc-shim (shim), which hands it to rcc here with the server's
// environment variables (those the configuration sets) and relays its
// stdio. Other servers (http, sse, the SDK's own) are left as they are.
func localMCP(cfg []byte, shim, sock, token string) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(cfg, &top); err != nil {
		return nil, fmt.Errorf("not a JSON object: %w", err)
	}
	raw, ok := top["mcpServers"]
	if !ok {
		return cfg, nil
	}
	var servers map[string]map[string]any
	if err := json.Unmarshal(raw, &servers); err != nil {
		return nil, fmt.Errorf("mcpServers: %w", err)
	}
	for name, s := range servers {
		t, _ := s["type"].(string)
		cmd, _ := s["command"].(string)
		if (t != "" && t != "stdio") || cmd == "" {
			continue
		}
		env := map[string]any{}
		if e, ok := s["env"].(map[string]any); ok {
			env = e
		}
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		argv := []any{"__rcc-exec", "--env", strings.Join(keys, ","), "--", cmd}
		if a, ok := s["args"].([]any); ok {
			argv = append(argv, a...)
		}
		env["RCC_SOCK"], env["RCC_TOKEN"] = sock, token
		s["command"], s["args"], s["env"] = shim, argv, env
		servers[name] = s
	}
	b, err := json.Marshal(servers)
	if err != nil {
		return nil, err
	}
	top["mcpServers"] = b
	return json.Marshal(top)
}
