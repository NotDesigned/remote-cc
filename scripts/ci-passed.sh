#!/bin/sh
# Waits until CI has passed on the commit being published ($GITHUB_SHA): a tag
# is pushed together with main, while CI still runs there. Fails if CI does,
# or if a tag has no release notes. Everything that publishes waits for this
# (.github/workflows/gate.yml).
set -eu
cd "$(dirname "$0")/.."
case "${GITHUB_REF:-}" in refs/tags/*) scripts/release.sh notes "$GITHUB_REF_NAME" >/dev/null ;; esac
runs="repos/$GITHUB_REPOSITORY/actions/workflows/ci.yml/runs?head_sha=$GITHUB_SHA&per_page=100"
try=0
while [ $((try += 1)) -le 80 ]; do
  states=$(gh api "$runs" --jq '.workflow_runs[] | .conclusion // "running"') || states=running
  if printf '%s\n' "$states" | grep -qx success; then exit 0; fi
  if [ -n "$states" ] && ! printf '%s\n' "$states" | grep -qx running; then break; fi
  # No run at all may only mean that it has not been created yet.
  if [ -z "$states" ] && [ "$try" -ge 10 ]; then break; fi
  sleep 30
done
echo "::error::CI has not passed on $GITHUB_SHA; nothing was published. Fix it, or rerun CI and then this workflow."
exit 1
