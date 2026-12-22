#!/bin/sh
# Opens a pull request that raises the Claude Code version pinned in
# deploy/Dockerfile to Claude Code's stable, so that CI tests it before a
# release ships it. Only ever up: the pin may be ahead of stable.
# Run daily by .github/workflows/claude-code.yml, on a checkout of main.
set -eu
cd "$(dirname "$0")/.."
new=$(curl -fsSL --retry 3 https://downloads.claude.ai/claude-code-releases/stable)
case "$new" in *[!0-9.]*|*.*.*.*) new= ;; [0-9]*.[0-9]*.[0-9]*) ;; *) new= ;; esac
[ -n "$new" ] || { echo "::error::stable is not a version" >&2; exit 1; }
old=$(sed -n 's/^ARG CLAUDE_VERSION=//p' deploy/Dockerfile)
if [ "$new" = "$old" ] || [ "$(printf '%s\n%s\n' "$old" "$new" | sort -V | tail -1)" != "$new" ]; then
  echo "pinned: $old, stable: $new: nothing to do"
  exit 0
fi
branch=claude-code-$new
if [ -n "$(gh pr list --state all --head "$branch" --json number --jq '.[].number')" ]; then
  echo "$new already has a pull request"   # maybe closed: then somebody decided against it
  exit 0
fi

# changelog PART DROP LINE: add LINE to PART of 「未发布」, instead of 「无」
# and of the lines there that begin with DROP.
changelog() {
  awk -v part="### $1" -v drop="$2" -v line="$3" '
    function flush() {
      if (!on) return
      gsub(/^\n+|\n+$/, "", text)
      printf "\n%s%s\n\n", (text == "" ? "" : text (line ~ /^- / ? "\n" : "\n\n")), line
      on = 0; text = ""
    }
    /^## / { unreleased = ($0 == "## 未发布") }
    /^##/ { flush(); on = unreleased && $0 == part; print; next }
    !on { print; next }
    $0 != "无" && index($0, drop) != 1 { text = text $0 "\n" }
    END { flush() }' CHANGELOG.md > CHANGELOG.md.new
  mv CHANGELOG.md.new CHANGELOG.md
}
sed -i "s/^ARG CLAUDE_VERSION=.*/ARG CLAUDE_VERSION=$new/" deploy/Dockerfile
changelog 变更 "- 服务端镜像里的 Claude Code 升级到 " "- 服务端镜像里的 Claude Code 升级到 $new。"
# shellcheck disable=SC2016 # the backticks are Markdown
upgrade='部署者执行 `remote-cc server update`，换上新的 Claude Code。'
changelog 升级步骤 "$upgrade" "$upgrade"

git switch -q -c "$branch"
git -c user.name='github-actions[bot]' -c user.email='41898282+github-actions[bot]@users.noreply.github.com' \
  commit -qm "build: Claude Code $new" deploy/Dockerfile CHANGELOG.md
git push -q --force origin "$branch"
# What GITHUB_TOKEN pushes or opens starts no workflow; this does.
gh workflow run ci.yml --ref "$branch"
gh pr create --base main --head "$branch" --title "build: Claude Code $new" --body "## 说明

Claude Code 的 stable 是 $new，镜像里固定的是 $old。改动见 <https://github.com/anthropics/claude-code/blob/main/CHANGELOG.md>。

## 影响的文档

\`CHANGELOG.md\` 的「未发布」已经加上两行，合并前看一下「升级步骤」和其他条目有没有矛盾，需要时写上使用者会注意到的变化。

## 验证

本提交的 CI 用新版本构建镜像，检查登录链接，并用它运行端到端测试。" || {
  echo "::error::$branch is pushed, but its pull request could not be opened. Settings → Actions → General must allow GitHub Actions to create pull requests; or open it by hand: https://github.com/$GITHUB_REPOSITORY/compare/$branch?expand=1"
  exit 1
}
# The newer one replaces those still open.
gh pr list --state open --json headRefName --jq '.[].headRefName | select(startswith("claude-code-"))' | while IFS= read -r b; do
  [ "$b" = "$branch" ] || gh pr close "$b" --delete-branch --comment "Claude Code $new 的 PR 代替了它。"
done
