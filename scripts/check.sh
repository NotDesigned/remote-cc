#!/bin/sh
# Every check that needs no server, as CI runs it. Needs Go (go.mod), git and
# the shellcheck program.
set -eu
cd "$(dirname "$0")/.."
step() { printf '== %s\n' "$*" >&2; }

step gofmt
unformatted=$(gofmt -l .)
[ -z "$unformatted" ] || { echo "$unformatted"; exit 1; }
for os in linux darwin windows; do
  step "go vet ($os)"
  GOOS=$os go vet ./...
done
step staticcheck
go run honnef.co/go/tools/cmd/staticcheck@2025.1.1 ./...
step shellcheck
git ls-files -z --cached --others --exclude-standard |
  xargs -0 awk 'FNR == 1 && (/^#! *\/bin\/sh/ || FILENAME ~ /\.sh$/) { printf "%s%c", FILENAME, 0 } { nextfile }' |
  xargs -0 shellcheck -s sh
step actionlint
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.7
step "go test -race"
go test -race ./...
# Where a host's sh is bash, it evaluates what dash does not.
step "go test ./internal/scripts (bash)"
RCC_TEST_SH=bash go test ./internal/scripts
