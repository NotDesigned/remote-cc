# shellcheck shell=sh
# The session's mount namespace (run by the daemon under unshare -m, see
# daemon_linux.go). Arguments:
#   $1 project dir (mount point)   $2 sshfs options
#   $3 history profile dir ("" = the account's own)
#   $4 the account's config dir (CLAUDE_CONFIG_DIR)
#   $5 ~/.claude to cover with $4 ("" = leave it; client.shadowHome)
#   $6 the default config dir (DEFCFG)   $7 lib/account.sh's shared_dir
#   $8 the session's own ide directory ("" = none)
#   $9 the session's notes for Claude (a file; missing or empty = none)
#   $10 the directory of Claude Code's managed CLAUDE.md and settings
# Binds the history profile over $4's projects/ and history.jsonl, and $8
# over $4/ide (the editors' lock files rcc forwards: this session's only),
# shows $4 at $5 and $9 in $10's CLAUDE.md, then becomes sshfs on stdio, mounting $1.
set -e
mkdir -p "$1"
if [ -n "$3" ]; then
  umask 077
  mkdir -p "$3/projects" "$4/projects"
  [ -e "$3/history.jsonl" ] || : > "$3/history.jsonl"
  [ -e "$4/history.jsonl" ] || : > "$4/history.jsonl"
  mount --bind "$3/projects" "$4/projects"
  mount --bind "$3/history.jsonl" "$4/history.jsonl"
fi

if [ -n "${8:-}" ]; then
  (umask 077 && mkdir -p "$8" "$4/ide") &&
    mount --bind "$8" "$4/ide" || echo "rcc: could not mount $8 at $4/ide" >&2
fi

# shadow_home: ~/.claude ($5) shows the account's config dir, so whatever
# Claude (or a process it starts here) writes there is what Claude Code
# reads. Only in this namespace: the real ~/.claude is kept as it is.
# Best effort: the session starts without it if anything is off.
shadow_home() {
  home=$1 cfg=$2 def=$3 shared=$4
  [ -n "$home" ] && [ -d "$cfg" ] || return 0
  [ -L "$home" ] && { echo "rcc: $home is a symlink; not covered" >&2; return 0; }
  # A top-level link into ~/.claude would point at itself once covered.
  for l in "$cfg"/* "$cfg"/.[!.]*; do
    [ -L "$l" ] || continue
    case $(readlink "$l") in
      "$home" | "$home"/*) echo "rcc: $l links into $home; $home not covered" >&2; return 0 ;;
    esac
  done
  # The shared items link to $shared/claude: there, the real DEFCFG (before
  # ~/.claude, which it usually is, gets covered).
  if [ -n "$shared" ] && [ -L "$shared/claude" ] && [ -d "$def" ]; then
    if ! { mount -t tmpfs -o mode=755,size=64k rcc-shared "$shared" &&
           mkdir "$shared/claude" && mount --bind "$def" "$shared/claude"; }; then
      umount -l "$shared" 2>/dev/null || true
      echo "rcc: could not mount $def at $shared/claude; $home not covered" >&2
      return 0
    fi
  fi
  if [ ! -e "$home" ]; then (umask 077 && mkdir "$home") || return 0; fi
  [ -d "$home" ] || return 0
  # --rbind: with the history profile bound inside $cfg (above).
  mount --rbind "$cfg" "$home" || echo "rcc: could not cover $home with $cfg" >&2
}
if [ -n "$5" ]; then shadow_home "$5" "$4" "$6" "$7"; fi
# show_notes: every Claude Code started in this namespace reads the managed
# CLAUDE.md, also one whose arguments rcc does not see (remote-control starts
# its sessions itself). Best effort, after what the deployer put there.
show_notes() {
  notes=$1 managed=$2 copy=$1.managed
  [ -s "$notes" ] || return 0
  rm -rf "$copy"
  { mkdir -p "$managed" "$copy" && cp -a "$managed/." "$copy/" &&
      { [ ! -s "$copy/CLAUDE.md" ] || printf '\n\n' >> "$copy/CLAUDE.md"; } &&
      cat "$notes" >> "$copy/CLAUDE.md" && mount --bind "$copy" "$managed"
  } || echo "rcc: could not add the session's notes to $managed/CLAUDE.md" >&2
}
show_notes "$9" "${10}"
exec sshfs -f -o "$2" ":$1" "$1"
