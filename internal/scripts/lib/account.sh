# shellcheck shell=sh
# Claude accounts on the server: each named account is its own config dir
# (ACCT_DIR, used as CLAUDE_CONFIG_DIR); empty ACCT_DIR = the default config.

# shared_dir holds "claude", a symlink to the default config dir (DEFCFG).
# The shared items link through it rather than straight to DEFCFG: a
# session's mount namespace may cover ~/.claude (DEFCFG) with the account's
# dir, and there a link to ~/.claude/<item> would point at itself. That
# namespace mounts the real DEFCFG at shared_dir/claude (session/mount.sh).
shared_dir() { printf '%s\n' "$HOME/.local/share/rcc/shared"; }

# account_prep: create ACCT_DIR and link the user's shared preferences from
# DEFCFG. Existing entries are never replaced, so turning a link into a file
# un-shares that item; links straight to DEFCFG (from older versions) are
# moved to the shared_dir route.
account_prep() {
  [ -n "$ACCT_DIR" ] || return 0
  ( umask 077; mkdir -p "$ACCT_DIR" )
  sd=$(shared_dir)
  if [ "$(readlink "$sd/claude" 2>/dev/null)" != "$DEFCFG" ]; then
    mkdir -p "$sd"
    if [ -L "$sd/claude" ] || [ ! -e "$sd/claude" ]; then ln -sfn "$DEFCFG" "$sd/claude"; fi
  fi
  for f in settings.json CLAUDE.md keybindings.json skills agents commands plugins output-styles; do
    if [ -L "$ACCT_DIR/$f" ] && [ "$(readlink "$ACCT_DIR/$f")" = "$DEFCFG/$f" ]; then
      ln -sfn "$sd/claude/$f" "$ACCT_DIR/$f"
    elif [ ! -e "$ACCT_DIR/$f" ] && [ ! -L "$ACCT_DIR/$f" ] && [ -e "$DEFCFG/$f" ]; then
      ln -s "$sd/claude/$f" "$ACCT_DIR/$f"
    fi
  done
}

# rcb_guard: a remote-claude-browser profile's account (rcb-*) is used only
# inside its node's namespace (RCB_NODE), never with this container's network.
rcb_guard() {
  case "${ACCT_DIR##*/}" in
    rcb-*) [ -n "${RCB_NODE:-}" ] || { echo "rcc: account ${ACCT_DIR##*/} belongs to a remote-claude-browser profile; use --rcb" >&2; exit 2; } ;;
  esac
}

# rcb_env: parameters for rcc-shim's netexec stages (internal/netexec).
rcb_env() {
  export RCC_EGRESS_NODE="$RCB_NODE" RCC_EGRESS_GRANT="${RCB_GRANT:-}" RCC_EGRESS_RESOLV="$1" RCC_EGRESS_EXPECT_IP="${RCB_EXPECT_IP:-}" \
    RCC_EGRESS_TZ="${RCB_TZ:-}" RCC_EGRESS_EMAIL="${RCB_EMAIL:-}" RCC_EGRESS_LABEL="${RCB_LABEL:-}"
}

# account_env: select the account for claude processes started afterwards.
account_env() {
  [ -n "$ACCT_DIR" ] || return 0
  export CLAUDE_CONFIG_DIR="$ACCT_DIR"
  if [ -s "$ACCT_DIR/.rcc-oauth-token" ]; then
    CLAUDE_CODE_OAUTH_TOKEN=$(cat "$ACCT_DIR/.rcc-oauth-token"); export CLAUDE_CODE_OAUTH_TOKEN
  fi
}
