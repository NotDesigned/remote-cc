package agent

import (
	"strings"
	"testing"
)

// The session log (last.log) names each command; secrets in it stay out.
func TestSummarizeHidesSecrets(t *testing.T) {
	for _, c := range []string{
		"curl -H 'Authorization: Bearer abc123secret' x",
		"export GITHUB_TOKEN=abc123secret",
		"mysql --password=abc123secret",
		"echo sk-ant-abc123secret",
		"rcc rcb login --token rcck_abc123secret",
		"AWS_SECRET_ACCESS_KEY=abc123secret aws s3 ls",
		"tool --password abc123secret",
		"git push https://me:abc123secret@example.com/r.git",
		"curl -u me:abc123secret https://example.com",
		"echo ghp_abc123secret | gh auth login --with-token",
		"curl -d refresh_token=abc123secret -u client:pw https://example.com",
		"curl -H 'Authorization: Bearer abc123secret' -u me:pw https://example.com",
		"curl -H 'PRIVATE-TOKEN: abc123secret' https://example.com -u x:y",
	} {
		if s := summarize(c); strings.Contains(s, "abc123secret") {
			t.Errorf("%q -> %q", c, s)
		}
	}
	for _, c := range []string{"git status", "git push https://example.com/r.git", "ls -u a:b", "curl http://localhost:80/x@y"} {
		if s := summarize(c); s != c {
			t.Errorf("%q changed: %q", c, s)
		}
	}
}
