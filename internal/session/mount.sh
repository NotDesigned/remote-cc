# shellcheck shell=sh
# The session's mount namespace (run by the daemon under unshare -m, see
# mount_linux.go, which sets the variables below). Binds the history profile
# over the account's projects/ and history.jsonl, and the editors' lock files
# rcc forwards over its ide directory (this session's only), shows the
# account's config dir at ~/.claude and the session's notes in the managed
# CLAUDE.md, then becomes sshfs on stdio, mounting the project directory.
set -eu
: "${R:?}"           # project directory (mount point)
: "${SSHFS_OPTS:?}"
: "${PROF?}"         # history profile directory ("" = the account's own)
: "${CFG:?}"         # the account's config dir (CLAUDE_CONFIG_DIR)
: "${HOMECFG?}"      # ~/.claude to cover with CFG ("" = leave it; client.shadowHome)
: "${DEFCFG?}"       # the default config dir
: "${SHARED?}"       # lib/account.sh's shared_dir
: "${IDE:?}"         # the session's own ide directory
: "${NOTES:?}"       # the session's notes for Claude (a file; missing or empty = none)
: "${MANAGED:?}"     # the directory of Claude Code's managed CLAUDE.md and settings

mkdir -p "$R"
if [ -n "$PROF" ]; then
  umask 077
  mkdir -p "$PROF/projects" "$CFG/projects"
  [ -e "$PROF/history.jsonl" ] || : > "$PROF/history.jsonl"
  [ -e "$CFG/history.jsonl" ] || : > "$CFG/history.jsonl"
  mount --bind "$PROF/projects" "$CFG/projects"
  mount --bind "$PROF/history.jsonl" "$CFG/history.jsonl"
fi

(umask 077 && mkdir -p "$IDE" "$CFG/ide") &&
  mount --bind "$IDE" "$CFG/ide" || echo "rcc: could not mount $IDE at $CFG/ide" >&2

# shadow_home: ~/.claude (HOMECFG) shows the account's config dir, so whatever
# Claude (or a process it starts here) writes there is what Claude Code
# reads. Only in this namespace: the real ~/.claude is kept as it is.
# Best effort: the session starts without it if anything is off.
shadow_home() {
  [ -n "$HOMECFG" ] && [ -d "$CFG" ] || return 0
  [ -L "$HOMECFG" ] && { echo "rcc: $HOMECFG is a symlink; not covered" >&2; return 0; }
  # A top-level link into ~/.claude would point at itself once covered.
  for l in "$CFG"/* "$CFG"/.[!.]*; do
    [ -L "$l" ] || continue
    case $(readlink "$l") in
      "$HOMECFG" | "$HOMECFG"/*) echo "rcc: $l links into $HOMECFG; $HOMECFG not covered" >&2; return 0 ;;
    esac
  done
  # The shared items link to $SHARED/claude: there, the real DEFCFG (before
  # ~/.claude, which it usually is, gets covered).
  if [ -n "$SHARED" ] && [ -L "$SHARED/claude" ] && [ -d "$DEFCFG" ]; then
    if ! { mount -t tmpfs -o mode=755,size=64k rcc-shared "$SHARED" &&
           mkdir "$SHARED/claude" && mount --bind "$DEFCFG" "$SHARED/claude"; }; then
      umount -l "$SHARED" 2>/dev/null || true
      echo "rcc: could not mount $DEFCFG at $SHARED/claude; $HOMECFG not covered" >&2
      return 0
    fi
  fi
  if [ ! -e "$HOMECFG" ]; then (umask 077 && mkdir "$HOMECFG") || return 0; fi
  [ -d "$HOMECFG" ] || return 0
  # --rbind: with the history profile bound inside CFG (above).
  mount --rbind "$CFG" "$HOMECFG" || echo "rcc: could not cover $HOMECFG with $CFG" >&2
}
shadow_home

# show_notes: every Claude Code started in this namespace reads the managed
# CLAUDE.md, also one whose arguments rcc does not see (remote-control starts
# its sessions itself). Best effort, after what the deployer put there.
show_notes() {
  copy=$NOTES.managed
  [ -s "$NOTES" ] || return 0
  rm -rf "$copy"
  { mkdir -p "$MANAGED" "$copy" && cp -a "$MANAGED/." "$copy/" &&
      { [ ! -s "$copy/CLAUDE.md" ] || printf '\n\n' >> "$copy/CLAUDE.md"; } &&
      cat "$NOTES" >> "$copy/CLAUDE.md" && mount --bind "$copy" "$MANAGED"
  } || echo "rcc: could not add the session's notes to $MANAGED/CLAUDE.md" >&2
}
show_notes
exec sshfs -f -o "$SSHFS_OPTS" ":$R" "$R"
