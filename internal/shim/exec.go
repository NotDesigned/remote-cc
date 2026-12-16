package shim

import (
	"fmt"
	"os"
	"strings"

	"remote-cc/internal/proto"
)

// Exec is `rcc-shim __rcc-exec [--env NAMES] -- PROGRAM [ARGS…]`: an MCP
// server that a program gave claude with --mcp-config, on the computer
// that program runs on. Claude Code on the server starts it as rcc rewrote
// the configuration (client.localMCP); this hands PROGRAM and ARGS to rcc
// there, with the variables NAMES (comma-separated; the ones the
// configuration sets) as Claude Code set them here, and relays stdin,
// stdout, stderr, signals and the exit code.
func Exec(args []string) int {
	var names string
	for len(args) > 0 && args[0] != "--" {
		if args[0] != "--env" || len(args) < 2 {
			return usageExec()
		}
		names, args = args[1], args[2:]
	}
	if len(args) < 2 {
		return usageExec()
	}
	env := map[string]string{}
	for _, k := range strings.Split(names, ",") {
		if v, ok := os.LookupEnv(k); ok && k != "" {
			env[k] = v
		}
	}
	c, nc, code := connect()
	if c == nil {
		return code
	}
	defer nc.Close()
	cwd, _ := os.Getwd()
	return exchange(c, start(proto.Start{Cwd: cwd, Env: env, Argv: args[1:], Exec: true}), "")
}

func usageExec() int {
	fmt.Fprintln(os.Stderr, "usage: rcc-shim __rcc-exec [--env NAMES] -- PROGRAM [ARGS...]")
	return 126
}
