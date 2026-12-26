# shellcheck shell=sh
# Creates a user (or adds keys to one): container rcc-NAME, gateway account.
# An existing container is brought up to date, or stays pending while sessions
# run in it (WORKER_B64 then does it).
: "${DIR:?}" "${NAME:?}" "${KEYS_B64?}" "${COMPOSE_B64:?}"
lock_server
load_server
valid_name "$NAME" || { echo "rcc: invalid user name $NAME" >&2; exit 2; }
u="$DATA/users/$NAME"; k="$DATA/keys/$NAME"
owned_by "rcc-$NAME" "$DIR/users/$NAME"
umask 022
# Only the mount points themselves are made here: what is inside them belongs
# to the user's container (see lib/docker.sh). /root/.ssh is made by its
# entrypoint, the key file by add_keys below.
mkdir -p "$u/root" "$u/ssh" "$k" "$DIR/users/$NAME"
chmod 700 "$u" "$u/root" "$u/ssh"; chmod 755 "$k"
replace_file "$DIR/users/$NAME/.env" <<ENV
RCC_NAME=rcc-$NAME
RCC_DATA=$u
RCC_KEYS=$k
RCC_IMAGE=$IMAGE
RCC_NETWORK=$NET
RCC_EGRESS_DIR=$DATA/egress/users/$NAME
COMPOSE_PROJECT_NAME=rcc-$NAME
ENV
mkdir -p "$DATA/egress/users/$NAME"
if ! user_names | grep -qx "$NAME"; then
  { user_names; echo "$NAME"; } | set_users
fi
docker exec "$GW" rcc-gateway-sync >&2
compose=$(printf '%s' "$COMPOSE_B64" | base64 -d)
current=1
user_current "$NAME" "$compose" "$(image_id "$IMAGE")" || { current=0; stage_user "$NAME" "$compose"; }
start_worker
if [ "$current" = 1 ]; then ensure_up "rcc-$NAME"; else renew_user "$NAME"; fi
[ -z "$failed" ] || exit 4
[ -z "$pending" ] || echo "rcc: sessions run in rcc-$NAME; it gets the server's current version once they end" >&2
wait_up "rcc-$NAME" "$GW" || { docker logs --tail 30 "rcc-$NAME" >&2; exit 4; }
printf '%s' "$KEYS_B64" | base64 -d | add_user_keys "$NAME"
echo "port=$PORT"
echo "host=$PUBLIC_HOST"
echo "gwkey=$(hostkey "$GW")"
echo "ukey=$(hostkey "rcc-$NAME")"
echo "keys=$(count_keys "rcc-$NAME")"
