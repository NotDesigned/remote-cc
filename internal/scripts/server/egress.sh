# shellcheck shell=sh
# Installs or updates the egress host: one container that redeems session
# grants with remote-claude-browser (URL) using the host token (first stdin
# line) and runs each granted node in a network namespace of its own. Each
# user gets <data>/egress/users/<user>, where it serves that user's socket.
: "${DIR:?}" "${URL:?}" "${EIMAGE?}" "${COMPOSE_B64:?}" "${COMPOSE_USER_B64:?}"
lock_server
load_server
IFS= read -r TOKEN || true
case "$TOKEN" in
  rcch_*) ;;
  '') echo "rcc: no host token given" >&2; exit 2 ;;
  *) echo "rcc: that is not a host token (they start with rcch_)" >&2; exit 2 ;;
esac
e="$DIR/egress"
owned_by "$NET-egress" "$e"
umask 077
mkdir -p "$e" "$DATA/egress/state" "$DATA/egress/users"
eimage=${EIMAGE:-ghcr.io/notdesigned/remote-cc-egress:latest}
# The daemon reads its token, URL and image only at start: recreate it when
# any of them, the compose file or the image behind the tag changed.
old=$(cat "$e/token" "$e/compose.yml" "$e/.env" 2>/dev/null || true)
# Limits an admin set in .env (RCC_EGRESS_MAX_NODES…) survive a reinstall.
limits=$(grep '^RCC_EGRESS_MAX_NODES' "$e/.env" 2>/dev/null || true)
recreate=0
[ ! -f "$e/update-pending" ] || recreate=1
mark_pending egress   # until it runs with what is written now
printf '%s\n' "$TOKEN" > "$e/token"
printf '%s' "$COMPOSE_B64" | base64 -d > "$e/compose.yml"
cat > "$e/.env" <<ENV
RCC_EGRESS_NAME=$NET-egress
RCC_EGRESS_DATA=$DATA/egress
RCC_EGRESS_RCB_URL=$URL
RCC_EGRESS_IMAGE=$eimage
COMPOSE_PROJECT_NAME=$NET-egress
ENV
[ -z "$limits" ] || printf '%s\n' "$limits" >> "$e/.env"
for n in $(user_names); do
  mkdir -p "$DATA/egress/users/$n"
done
# If this ends here, the worker carries on with what was written.
start_worker
# compose --pull missing never fetches a newer :latest; pull it here.
latest=$(pull_image "$eimage")
if [ "$old" != "$(cat "$e/token" "$e/compose.yml" "$e/.env")" ] ||
  [ "$(docker inspect -f '{{.Image}}' "$NET-egress" 2>/dev/null)" != "$latest" ] ||
  ! running "$NET-egress"; then
  recreate=1
fi
[ "$recreate" = 1 ] || rm -f "$e/update-pending"
# Users whose container lacks this user's own egress mount (it predates the
# egress host, or an older setup mounted another dir) get it now, unless a
# session is running there: then it gets it once its sessions end.
user_compose=$(printf '%s' "$COMPOSE_USER_B64" | base64 -d)
unattached=""
for n in $(user_names); do
  want="$DATA/egress/users/$n"
  [ "$(egress_src "rcc-$n")" = "$want" ] && continue
  [ -d "$DIR/users/$n" ] || continue
  env_set "$DIR/users/$n/.env" RCC_EGRESS_DIR "$want"
  stage_user "$n" "$user_compose"
  unattached="$unattached $n"
done
start_worker
if [ "$recreate" = 1 ]; then
  recreate_egress
  echo "recreated=1"
  # The daemon exits at once on a bad configuration; give it the time to.
  sleep 2
fi
if ! running "$NET-egress"; then
  docker logs --tail 20 "$NET-egress" >&2 || true
  echo "rcc: the egress container is not running" >&2; exit 4
fi
for n in $unattached; do renew_user "$n"; done
# shellcheck disable=SC2154 # set by renew_user (lib/docker.sh)
echo "attached=$updated"
# shellcheck disable=SC2154
echo "busy=$pending"
if [ -n "$failed" ]; then echo "rcc: recreating failed:$failed (see the docker output above)" >&2; exit 4; fi
