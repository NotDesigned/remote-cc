# shellcheck shell=sh
# One "user=name|state|keys|sessions|size|update|exit" line per user, then
# "egress=pending" while the egress host waits for an update, "exit=on" or off,
# the server's require-exit, and "version=X.Y.Z", its require-version ("": any).
# exit: whether the user must use an exit;
# "(own)": by a setting of their own; "not yet": their container is still on
# the other network. Restarts the
# pending-update worker (WORKER_B64, see lib/docker.sh) if updates wait and
# it is not running (after a reboot, say).
: "${DIR:?}"
load_server
for n in $(user_names); do
  st=$(docker inspect -f '{{.State.Status}}' "rcc-$n" 2>/dev/null || echo missing)
  # Counted inside the container (see lib/docker.sh); "-" while it is stopped.
  keys=-
  if running "rcc-$n"; then keys=$(count_keys "rcc-$n"); fi
  size=$(du -sh "$DATA/users/$n" 2>/dev/null | cut -f1)
  upd=-
  if [ -f "$DIR/users/$n/update-pending" ]; then upd=pending; fi
  if must_exit "$n"; then ex=yes; else ex=no; fi
  if [ -f "$DIR/users/$n/require-exit" ]; then ex="$ex (own)"; fi
  if [ "$st" != missing ] && ! on_user_net "$n"; then ex="$ex, not yet"; fi
  echo "user=$n|$st|$keys|$(active_sessions "rcc-$n")|$size|$upd|$ex"
done
if [ -f "$DIR/egress/update-pending" ]; then echo "egress=pending"; fi
echo "exit=$(cat "$DIR/require-exit" 2>/dev/null || echo off)"
echo "version=$(required_version)"
start_worker
