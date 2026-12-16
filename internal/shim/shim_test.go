package shim

import (
	"reflect"
	"testing"
)

func TestForwardEnv(t *testing.T) {
	env := []string{
		"PATH=/usr/bin", "HOME=/root", "TERM=xterm-256color",
		"CLAUDECODE=1", "CLAUDE_CODE_ENTRYPOINT=cli", "__CLAUDE_X=1", "__ref=v",
		"CLAUDE_CODE_SHELL_PREFIX=/x/rcc-shim", "RCC_TOKEN=t", "RCC_EGRESS_GRANT=g",
		// The server account's credentials stay on the server.
		"CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN=r",
		"ANTHROPIC_API_KEY=k", "ANTHROPIC_AUTH_TOKEN=a",
	}
	got := forwardEnv(env, "echo $__ref $ANTHROPIC_API_KEY")
	for _, k := range []string{"TERM", "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "__CLAUDE_X", "__ref"} {
		if _, ok := got[k]; !ok {
			t.Errorf("%s not forwarded", k)
		}
	}
	for _, k := range []string{"PATH", "HOME", "CLAUDE_CODE_SHELL_PREFIX", "RCC_TOKEN", "RCC_EGRESS_GRANT",
		"CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s forwarded", k)
		}
	}
}

// An MCP server's configured env (what the shim's environment adds to its
// parent's, Claude Code's) goes along; the server's own variables and
// credentials do not.
func TestAddedEnv(t *testing.T) {
	parent := []string{"PATH=/srv/bin", "HOME=/root", "KEEP=same", "CHANGED=old"}
	own := []string{"PATH=/x", "HOME=/root", "KEEP=same", "CHANGED=new", "MCP_SECRET=s3", "ANTHROPIC_API_KEY=k",
		"RCC_TOKEN=t", "LD_PRELOAD=/x.so", "_=/usr/bin/x", "CLAUDE_CODE_SHELL_PREFIX=/p"}
	got := addedEnv(own, parent)
	want := map[string]string{"CHANGED": "new", "MCP_SECRET": "s3"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if addedEnv(own, nil) != nil {
		t.Error("no parent environment: nothing added")
	}
}
