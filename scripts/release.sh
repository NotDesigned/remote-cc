#!/bin/sh
# Releases. The release notes are the version's section of CHANGELOG.md.
#   scripts/release.sh X.Y.Z           dates the section, commits and tags here, and says what to push
#   scripts/release.sh notes vX.Y.Z    prints the version's release notes (for the workflows)
#   scripts/release.sh publish vX.Y.Z  publishes dist/ as the tag's GitHub release (release.yml)
set -eu
cd "$(dirname "$0")/.."
die() { echo "release: $*" >&2; exit 1; }

# notes HEADING TAG: the CHANGELOG section named HEADING, without its empty
# parts (「无」), its links pointing at TAG.
notes() {
  awk -v name="## $1" '
    function part() {
      sub(/\n+$/, "", text)
      if (text != "") { printf "%s%s%s\n", gap, head, text; gap = "\n" }
      text = ""; head = ""
    }
    /^## / { on = ($0 == name || index($0, name "（") == 1); next }
    !on || $0 == "" && text == "" || $0 == "无" { next }
    /^### / { part(); head = $0 "\n\n"; next }
    { text = text $0 "\n" }
    END { part() }' CHANGELOG.md |
    sed -E "s#\]\(([^):\#][^):]*)\)#](https://github.com/${GITHUB_REPOSITORY:-NotDesigned/remote-cc}/blob/$2/\1)#g"
}

tag_notes() {
  n=$(notes "${1#v}" "$1")
  [ -n "$n" ] || die "CHANGELOG.md has no section for $1"
  printf '%s\n' "$n"
}

publish() {
  tag=$1
  for os in linux darwin windows; do for arch in amd64 arm64; do
    ext=; [ "$os" != windows ] || ext=.exe
    [ -f "dist/rcc-$os-$arch$ext" ] || die "dist has no rcc-$os-$arch$ext"
  done; done
  tag_notes "$tag" > dist/notes.md
  set -- dist/rcc-* dist/SHA256SUMS dist/THIRD_PARTY_LICENSES.txt dist/LICENSE.txt
  if gh release view "$tag" >/dev/null 2>&1; then   # this workflow, run again
    gh release upload "$tag" --clobber "$@"
    gh release edit "$tag" --draft=false --notes-file dist/notes.md   # a draft if it was cut short
  else
    # gh keeps it a draft until every file is up: "latest" never lacks one.
    gh release create "$tag" "$@" --title "$tag" --notes-file dist/notes.md --verify-tag
  fi
}

prepare() {
  case "$1" in *[!0-9.]*|.*|*.|*..*|*.*.*.*) die "not a version: $1" ;; *.*.*) ;; *) die "not a version: $1" ;; esac
  git fetch -q --tags origin main
  [ "$(git symbolic-ref -q --short HEAD)" = main ] || die "not on main"
  [ -z "$(git status --porcelain)" ] || die "there are uncommitted changes"
  [ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ] || die "main is not origin/main; push or pull first"
  last=$(git tag -l 'v[0-9]*' | sed 's/^v//' | sort -V | tail -1)
  { [ "$1" != "$last" ] && [ "$(printf '%s\n%s\n' "$1" "$last" | sort -V | tail -1)" = "$1" ]; } || die "$1 is not newer than $last"
  [ -n "$(notes 未发布 main)" ] || die "nothing to release: 「未发布」 is empty"
  awk -v dated="## $1（$(date +%F)）" '
    $0 == "## 未发布" {
      print
      n = split("新增 变更 移除 升级步骤", part, " ")
      for (i = 1; i <= n; i++) printf "\n### %s\n\n无\n", part[i]
      print "\n" dated
      next
    }
    { print }' CHANGELOG.md > CHANGELOG.md.new
  mv CHANGELOG.md.new CHANGELOG.md
  # Docs that changed since CI checked them, and the links to the other repository.
  RCC_TEST_RCB_LINKS=1 go test -count=1 ./internal/docs || { git checkout -q CHANGELOG.md; die "the documents are not ready"; }
  git commit -qm "Release $1" CHANGELOG.md
  git tag -a "v$1" -m "v$1"
  git show --stat --format='%h %s' HEAD
  tag_notes "v$1"
  cat <<END

Not published yet. CI cannot check these (undo: git tag -d v$1 && git reset --hard origin/main):
  - README's 「上手」 works as written, on a new server
  - if the interface with RCB changed, the notes name the RCB version it needs

Then:  git push --atomic origin main v$1
The workflows wait for CI on this commit, then publish the binaries and images.
END
}

case "${1:-}" in
  notes) tag_notes "${2:?tag}" ;;
  publish) publish "${2:?tag}" ;;
  ''|-*) sed -n '2,5s/^# //p' "$0"; exit 2 ;;
  *) prepare "${1#v}" ;;
esac
