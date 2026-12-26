# shellcheck shell=sh
# Installs or refreshes the gateway of a multi-user server. A parameter that is
# empty keeps what this server already has, else takes the default.
: "${DIR:?}" "${DATA?}" "${PORT?}" "${BIND?}" "${IMAGE?}" "${DEFAULT_IMAGE:?}" "${GW?}" "${NET?}" "${PUBLIC_HOST?}" "${COMPOSE_B64:?}"
if [ -f "$DIR/compose.yml" ] && [ ! -f "$DIR/multi-user" ]; then
  echo "rcc: $DIR holds a single-container deployment; convert it with 'server migrate --user NAME'" >&2
  exit 3
fi
[ -e /dev/fuse ] || modprobe fuse 2>/dev/null || true
[ -e /dev/fuse ] || { echo "rcc: /dev/fuse is missing on this host (users' containers need it)" >&2; exit 3; }
umask 022
mkdir -p "$DIR"
lock_server
have() { sed -n "s/^$1=//p" "$DIR/.env" 2>/dev/null || true; }
publish=$(have RCC_PUBLISH)   # PORT:22 or ADDRESS:PORT:22
old_port=$(have RCC_PORT)
PORT=${PORT:-${old_port:-2222}}
[ -n "$BIND" ] || { BIND=${publish%":$old_port:22"}; [ "$BIND" != "$publish" ] || BIND=""; }
old_data=$(have RCC_DATA | clean_path)
old_net=$(have RCC_NETWORK); old_net=${old_net:-remote-cc}
DATA=${DATA:-${old_data:-/var/lib/remote-cc}}
NET=${NET:-$old_net}
# Taking another name or data dir would leave this server's users and its old
# gateway behind.
if [ -f "$DIR/multi-user" ] && [ -n "$old_data" ] && { [ "$NET" != "$old_net" ] || [ "$DATA" != "$old_data" ]; }; then
  echo "rcc: $DIR already holds the server $old_net, with its data in $old_data; another server needs its own --install-dir, --data and --port ('server remove' first to replace this one)" >&2
  exit 3
fi
GW=${GW:-$(have RCC_GATEWAY)}; GW=${GW:-$NET-gateway}
IMAGE=${IMAGE:-$(have RCC_IMAGE)}; IMAGE=${IMAGE:-$DEFAULT_IMAGE}
PUBLIC_HOST=${PUBLIC_HOST:-$(have RCC_PUBLIC_HOST)}
case "$BIND" in
  0.0.0.0|"*") BIND="" ;;   # an explicit 0.0.0.0 would make Docker skip IPv6
esac
owned_by "$GW" "$DIR"
for c in $(docker ps -a --filter "volume=$DATA/gateway/ssh" --format '{{.Names}}'); do
  [ "$(compose_dir "$c")" = "$DIR" ] || { echo "rcc: $DATA holds the data of another server (its gateway: $c); this one needs its own --data" >&2; exit 3; }
done
mkdir -p "$DATA/gateway/ssh" "$DATA/gateway/etc" "$DATA/keys" "$DATA/users" "$DATA/invites"
chmod 700 "$DATA/gateway/ssh" "$DATA/users"
touch "$DIR/multi-user"
# gateway/etc is writable in the gateway: never touch a symlink there.
{ [ -f "$DATA/gateway/etc/users" ] && [ ! -L "$DATA/gateway/etc/users" ]; } || set_users < /dev/null
printf '%s' "$COMPOSE_B64" | base64 -d | replace_file "$DIR/compose.yml"
replace_file "$DIR/.env" <<ENV
RCC_PORT=$PORT
RCC_PUBLISH=${BIND:+$BIND:}$PORT:22
RCC_DATA=$DATA
RCC_IMAGE=$IMAGE
RCC_GATEWAY=$GW
RCC_NETWORK=$NET
RCC_PUBLIC_HOST=$PUBLIC_HOST
COMPOSE_PROJECT_NAME=$NET
ENV
docker network inspect "$NET" >/dev/null 2>&1 || docker network create "$NET" >/dev/null
cd "$DIR" || exit 3
docker compose up -d --pull missing --quiet-pull >&2
rm -f update-pending
wait_up "$GW" || { docker compose logs --tail 30 >&2; exit 4; }
echo "gwkey=$(hostkey "$GW")"
echo "port=$PORT"
echo "bind=$BIND"
echo "host=$PUBLIC_HOST"
