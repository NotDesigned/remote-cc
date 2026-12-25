package client

import (
	"encoding/json"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"remote-cc/internal/pathmap"
	live "remote-cc/internal/session"
)

// Some of what claude talks to may be on this computer's loopback: an API
// proxy (ANTHROPIC_BASE_URL, with RCC_FORWARD_AUTH), an MCP server over
// http from --mcp-config, the editor whose terminal runs it (the lock files
// in ~/.claude/ide). The session forwards those ports: the server's
// loopback leads to this computer's, at the same port so that the addresses
// stay as they are, unless another session there forwards it already (the
// daemon then changes the addresses: see session's Open.Ports). Not for a
// remote-claude-browser profile: its Claude Code runs in the node's network
// namespace, where nothing listens for rcc.

// loopbackPort is the port of a URL on the loopback (localhost, 127.0.0.1,
// ::1, written out as the daemon finds them: see session's remapPorts), or
// 0. Only a port written in the URL counts.
func loopbackPort(raw string) int {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return 0
	}
	if h := u.Hostname(); h != "localhost" && h != "127.0.0.1" && h != "::1" {
		return 0
	}
	n, _ := strconv.Atoi(u.Port())
	return n
}

// mcpLoopbackPorts are the loopback ports of cfg's MCP servers over the
// network (http, sse, ws).
func mcpLoopbackPorts(cfg []byte) []int {
	var c struct {
		Servers map[string]struct {
			URL string `json:"url"`
		} `json:"mcpServers"`
	}
	json.Unmarshal(cfg, &c)
	var ports []int
	for _, s := range c.Servers {
		if p := loopbackPort(s.URL); p != 0 {
			ports = append(ports, p)
		}
	}
	return ports
}

// ideLocks are the local editors' lock files for a claude started in cwd
// (here): those whose workspace holds cwd, and the one of the editor whose
// terminal runs it (CLAUDE_CODE_SSE_PORT), as long as it runs. They are
// rewritten for the server: no pid (Claude Code then checks that the port
// answers, not that the process runs there), workspace folders in the
// server's form. In that form they are compared, too: VS Code writes a
// Windows drive letter in lower case.
func ideLocks(goos, cwd string) map[int]json.RawMessage {
	dir, err := localConfigDir()
	if err != nil {
		return nil
	}
	paths, _ := filepath.Glob(filepath.Join(dir, "ide", "*.lock"))
	sse, _ := strconv.Atoi(os.Getenv(live.SSEPortEnv))
	cwd = pathmap.ToRemote(goos, cwd)
	locks := map[int]json.RawMessage{}
	for _, p := range paths {
		port, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(p), ".lock"))
		if err != nil || port <= 0 {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var lock map[string]any
		if json.Unmarshal(b, &lock) != nil {
			continue
		}
		var folders []any
		mine := port == sse
		if fs, ok := lock["workspaceFolders"].([]any); ok {
			for _, f := range fs {
				s, _ := f.(string)
				if s == "" {
					continue
				}
				folder := path.Clean(pathmap.ToRemote(goos, s))
				mine = mine || within(cwd, folder, "/")
				folders = append(folders, folder)
			}
		}
		if !mine || !listening(port) {
			continue
		}
		delete(lock, "pid")
		lock["runningInWindows"] = false
		lock["workspaceFolders"] = folders
		if b, err = json.Marshal(lock); err == nil {
			locks[port] = b
		}
	}
	return locks
}

// listening reports whether a program answers at port here. An editor that
// crashed leaves its lock file; the server's end of a forwarded port would
// answer for it.
func listening(port int) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// forwards settles the session's forwarded ports: mcp (from --mcp-config),
// the API proxy when its URL is passed on (env), and the editors' (ide).
// It adds CLAUDE_CODE_SSE_PORT to env when that editor's port is forwarded.
func forwards(env map[string]string, mcp []int, ide map[int]json.RawMessage) []int {
	ports := append([]int(nil), mcp...)
	if p := loopbackPort(env["ANTHROPIC_BASE_URL"]); p != 0 {
		ports = append(ports, p)
	}
	for p := range ide {
		ports = append(ports, p)
	}
	if v := os.Getenv(live.SSEPortEnv); v != "" {
		if p, _ := strconv.Atoi(v); ide[p] != nil {
			env[live.SSEPortEnv] = v
		}
	}
	slices.Sort(ports)
	return slices.Compact(ports)
}
