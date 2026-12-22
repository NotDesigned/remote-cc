# shellcheck shell=sh
# Removes the gateway and all user containers (data kept unless PURGE=1). Of
# the install and data dirs it deletes only what remote-cc made: an admin may
# have pointed --install-dir or --data at a dir that holds more.
: "${DIR:?}" "${PURGE:?}"
lock_server
load_server
cd "$DIR" || exit 3
echo "port=$PORT"
for d in users/*/; do
  if [ -d "$d" ]; then (cd "$d" && docker compose down >&2); fi
done
if [ -d egress ]; then (cd egress && docker compose down >&2); fi
docker compose down --rmi all >&2 || docker compose down >&2
docker network rm "$NET" >/dev/null 2>&1 || true
rm -rf users egress update-pending pending-worker.* .single-* .rcc.* compose.yml .env multi-user .lock
cd /
echo "rcc: removed the gateway, all user containers and what $DIR held of them" >&2
rmdir "$DIR" 2>/dev/null || echo "rcc: kept $DIR: it holds other files" >&2
if [ "$PURGE" = 1 ]; then
  rm -rf "$DATA/gateway" "$DATA/keys" "$DATA/users" "$DATA/invites" "$DATA/egress" "$DATA"/.rcc.*
  echo "rcc: deleted all users' logins and history" >&2
  rmdir "$DATA" 2>/dev/null || echo "rcc: kept $DATA: it holds other files" >&2
else
  echo "rcc: kept $DATA (all users' data)" >&2
fi
