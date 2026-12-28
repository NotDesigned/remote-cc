# shellcheck shell=sh
# The pending-update worker (see "Deferred updates" in lib/docker.sh): runs
# in the background on the host, started by server update. Every few
# seconds it recreates the gateway if it is pending, each pending user
# container once no session runs in it, and the egress host once no --rcb
# session runs; it exits when nothing is pending.
: "${DIR:?}"
# shellcheck disable=SC2034 # read by lock_server
LOCK_WAIT=86400   # the update that started it may take long
load_server
cd "$DIR" || exit 3
exec 8>"$DIR/pending-worker.lock"
flock -n 8 || exit 0   # another worker runs
# Each round holds the server's lock, also while it finds that nothing is
# pending and exits: nobody marks anything in between.
say() { echo "$(date '+%F %T') $*"; }
while :; do
  lock_server
  retry=0
  if [ -f update-pending ]; then
    if recreate_gateway; then say "gateway: updated"; else say "gateway: recreating failed; will retry"; retry=1; fi
  fi
  for n in $(user_names); do
    [ -f "users/$n/update-pending" ] || continue
    # Cheap first look: a session daemon's process in the container.
    if docker top "rcc-$n" -eo args 2>/dev/null | grep -q -- '__rcc-daemon '; then continue; fi
    if claim_user "$n" >/dev/null; then
      if recreate_user "$n"; then say "rcc-$n: updated"; else say "rcc-$n: recreating failed; will retry"; retry=1; fi
    fi
  done
  if [ -f egress/update-pending ]; then
    if [ "$(egress_busy)" = 0 ]; then
      if recreate_egress; then
        say "egress host: updated"
      else
        say "egress host: recreating failed; will retry"; retry=1
      fi
    fi
  fi
  # Done once nothing is pending any more (busy ones and failures are).
  any_pending || { keep_exit_net; exit 0; }
  exec 7>&-
  if [ "$retry" = 1 ]; then sleep 60; else sleep 5; fi
done
