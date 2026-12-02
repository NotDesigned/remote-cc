# shellcheck shell=sh
# Prints the account's user settings (settings.json in its config dir, CFG)
# for `doctor`; nothing if there are none.
: "${CFG:?}"
cat "$CFG/settings.json" 2>/dev/null || true
