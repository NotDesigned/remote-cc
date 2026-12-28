# shellcheck shell=sh
# Sets the oldest remote-cc that may start sessions on this server: VERSION,
# X.Y.Z, or "" for any. Containers are recreated with it, or stay pending while
# sessions run in them (WORKER_B64 then does it). There it holds at once, too,
# but not in one that still waits for an image with deploy/rcc-claude (later=).
: "${DIR:?}" "${VERSION?}" "${COMPOSE_B64:?}"
lock_server
load_server
compose=$(printf '%s' "$COMPOSE_B64" | base64 -d)
if [ -n "$VERSION" ]; then
  # The gateway runs the users' image.
  in_container "$GW" test -x /usr/local/sbin/claude || { echo "rcc: this server's image cannot check versions yet; run server update first" >&2; exit 3; }
  release=$(docker inspect -f '{{index .Config.Labels "org.opencontainers.image.version"}}' "$GW")
  # A deployer's own image may not say which release it is.
  if printf '%s' "$release" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' && older "$release" "$VERSION"; then
    echo "rcc: this server runs remote-cc $release: it cannot ask for a newer one; run server update first" >&2; exit 3
  fi
  overrides_free || exit 3
  echo "$VERSION" | replace_file "$DIR/require-version"
else
  rm -f "$DIR/require-version"
fi
# shellcheck disable=SC2046 # one name per word
apply_settings "$compose" $(user_names)
later=""
if [ -n "$VERSION" ]; then
  for n in $(user_names); do
    [ -f "$DIR/users/$n/update-pending" ] || continue
    in_container "rcc-$n" test -x /usr/local/sbin/claude 2>/dev/null || later="$later $n"
  done
fi
echo "later=$later"
