# shellcheck shell=sh
# Removes the gateway and all user containers (data kept unless PURGE=1). Of
# the install and data dirs it deletes only what remote-cc made: an admin may
# have pointed --install-dir or --data at a dir that holds more. .env, which
# says where the data is, goes last: with it alone a removal that kept the
# data, or was cut short, can be run again.
: "${DIR:?}" "${PURGE:?}"
lock_server
if [ -f "$DIR/.env" ] && [ ! -f "$DIR/compose.yml" ]; then touch "$DIR/multi-user"; fi
load_server
if [ "$PURGE" = 1 ]; then
  other=$(data_owner)
  [ -z "$other" ] || { echo "rcc: $DATA is the data of another server now (its gateway: $other); nothing was removed" >&2; exit 3; }
fi
cd "$DIR" || exit 3
echo "port=$PORT"
echo "host=$PUBLIC_HOST"
for d in users/*/; do
  if [ -d "$d" ]; then (cd "$d" && docker compose down >&2); fi
done
if [ -d egress ]; then (cd egress && docker compose down >&2); fi
if [ -f compose.yml ]; then docker compose down --rmi all >&2 || docker compose down >&2; fi
docker network rm "$NET" "$NET-exit-only" >/dev/null 2>&1 || true
if own_override .; then rm -f compose.override.yml; fi
rm -rf users egress require-exit require-version update-pending pending-worker.* .single-* .rcc.* compose.yml multi-user
echo "rcc: removed the gateway and all user containers" >&2
if [ "$PURGE" != 1 ]; then
  rm -f .lock
  echo "rcc: kept $DATA (all users' data) and $DIR/.env (delete them with --purge; 'server setup' uses them again)" >&2
  exit 0
fi
rm -rf "$DATA/gateway" "$DATA/keys" "$DATA/users" "$DATA/invites" "$DATA/egress" "$DATA"/.rcc.*
echo "rcc: deleted all users' logins and history" >&2
rmdir "$DATA" 2>/dev/null || echo "rcc: kept $DATA: it holds other files" >&2
rm -f .env .lock
cd /
rmdir "$DIR" 2>/dev/null || echo "rcc: kept $DIR: it holds other files" >&2
