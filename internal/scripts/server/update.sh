# shellcheck shell=sh
# Starts stopped containers, pulls the images and recreates the gateway, user
# and egress containers only when the image or compose files changed (or a
# user's egress mount is missing or wrong). Never cuts a session off (unless
# FORCE): the gateway is recreated anyway (sessions reconnect), busy users
# and a busy egress host stay pending and are recreated by the worker
# (WORKER_B64, server/pending.sh) once their sessions end.
: "${DIR:?}" "${IMAGE?}" "${FORCE:?}" "${COMPOSE_GW_B64:?}" "${COMPOSE_USER_B64:?}" "${COMPOSE_EGRESS_B64:?}"
want=$IMAGE   # load_server sets IMAGE to the configured one
lock_server
load_server
cd "$DIR" || exit 3
image=${want:-$IMAGE}
latest=$(pull_image "$image")
[ -n "$latest" ] || { echo "rcc: cannot get image $image; nothing was changed" >&2; exit 4; }
env_set .env RCC_IMAGE "$image"
grep -q '^COMPOSE_PROJECT_NAME=' .env || env_set .env COMPOSE_PROJECT_NAME "$NET"
# A user without a dir here has no container: their data was restored, but
# server user add has not run for them yet.
users=$(for n in $(user_names); do if [ -d "users/$n" ]; then echo "$n"; fi; done)
first=$(printf '%s\n' "$users" | head -1)
# Fix every user's .env before deciding anything: older versions and
# migrations left out lines, and an up-to-date server must not skip this.
# Only the files change; running containers are left alone.
for n in $users; do
  env_set "users/$n/.env" COMPOSE_PROJECT_NAME "rcc-$n"
  env_set "users/$n/.env" RCC_NETWORK "$NET"
  # The egress host serves each user only in their own dir: anything else
  # would be shared or dead.
  env_set "users/$n/.env" RCC_EGRESS_DIR "$DATA/egress/users/$n"
  mkdir -p "$DATA/egress/users/$n"
  # Users run the server's image (a new one with --image).
  env_set "users/$n/.env" RCC_IMAGE "$image"
done
keep_exit_net || true   # somebody may have removed it, or left it behind
# The egress host (server egress), if installed, keeps its token, URL and .env.
ename=""
if [ -f egress/.env ]; then
  ename=$(sed -n 's/^RCC_EGRESS_NAME=//p' egress/.env); ename=${ename:-$NET-egress}
  eimage=$(sed -n 's/^RCC_EGRESS_IMAGE=//p' egress/.env); eimage=${eimage:-ghcr.io/notdesigned/remote-cc-egress:latest}
fi
containers="$GW $(for n in $users; do echo "rcc-$n"; done) $ename"
# Containers that exist but were stopped (docker stop, or they crashed past
# their restart policy) are started first: that needs no recreate.
started=""; up=""
for c in $containers; do
  [ "$(docker inspect -f '{{.State.Running}}' "$c" 2>/dev/null)" = false ] || continue
  if docker start "$c" >/dev/null; then
    started="$started $c"
    [ "$c" = "$ename" ] || up="$up $c"   # the egress host runs no sshd
  fi
done
if [ -n "$started" ]; then
  # shellcheck disable=SC2086 # one name per word
  wait_up $up || exit 4
  echo "started=${started# }"
fi
echo "before=$(claude_version "rcc-$first")"
gw_new=$(printf '%s' "$COMPOSE_GW_B64" | base64 -d); user_new=$(printf '%s' "$COMPOSE_USER_B64" | base64 -d)
gw_changed=0
{ [ ! -f update-pending ] && running "$GW" && [ "$(docker inspect -f '{{.Image}}' "$GW" 2>/dev/null)" = "$latest" ] && [ "$gw_new" = "$(cat compose.yml)" ]; } || gw_changed=1
changed=""
for n in $users; do
  # One that could not be started above is made again.
  { running "rcc-$n" && user_current "$n" "$user_new" "$latest"; } || changed="$changed $n"
done
egress_changed=0
if [ -n "$ename" ]; then
  elatest=$(pull_image "$eimage")
  egress_new=$(printf '%s' "$COMPOSE_EGRESS_B64" | base64 -d)
  { [ ! -f egress/update-pending ] && [ "$(docker inspect -f '{{.Image}}' "$ename" 2>/dev/null)" = "$elatest" ] &&
    [ "$egress_new" = "$(cat egress/compose.yml 2>/dev/null)" ]; } || egress_changed=1
fi
if [ "$gw_changed" = 0 ] && [ -z "$changed" ] && [ "$egress_changed" = 0 ]; then echo "uptodate=1"; exit 0; fi
ids() { for c in $containers; do docker inspect -f '{{.Id}}' "$c" 2>/dev/null || true; done; }   # some may be missing
ids0=$(ids)
# The background worker of rcc 0.9.2 and older does not take the server's lock: it
# would recreate the marked containers a second time.
systemctl --no-ask-password stop "rcc-pending-$NET" >/dev/null 2>&1 || true
if [ "$gw_changed" = 1 ]; then
  mark_pending .
  printf '%s\n' "$gw_new" | replace_file "$DIR/compose.yml"
fi
for n in $changed; do stage_user "$n" "$user_new"; done
if [ "$egress_changed" = 1 ]; then
  mark_pending egress
  printf '%s\n' "$egress_new" | replace_file "$DIR/egress/compose.yml"
fi
start_worker
# Even while sessions run: they reconnect.
if [ "$gw_changed" = 1 ]; then
  recreate_gateway
  echo "gateway=updated"
fi
for n in $changed; do renew_user "$n"; done
[ -z "$updated" ] || echo "updated=${updated# }"
[ -z "$pending" ] || echo "pending=${pending# }"
# The egress host: recreating it cuts --rcb sessions off their node.
egress_status=0
if [ "$egress_changed" = 1 ]; then
  busy=0
  [ "$FORCE" = 1 ] || busy=$(egress_busy)
  if [ "$busy" != 0 ]; then
    echo "egress=pending($busy)"
  elif recreate_egress; then
    echo "egress=updated"
  else
    egress_status=$?
  fi
fi
keep_exit_net || true   # its last user may have left it now
# Images still used by a pending container are kept.
docker image prune -f --filter "label=org.opencontainers.image.source=https://github.com/NotDesigned/remote-cc" >/dev/null 2>&1 || true
echo "after=$(claude_version "$GW")"
if [ "$ids0" != "$(ids)" ]; then echo "recreated=1"; fi
[ "$egress_status" = 0 ] || failed="$failed the egress host"
if [ -n "$failed" ]; then
  echo "rcc: recreating failed:$failed (see the docker output above); it is retried in the background and by the next server update" >&2
  [ "$egress_status" = 0 ] || exit "$egress_status"
  exit 4
fi
