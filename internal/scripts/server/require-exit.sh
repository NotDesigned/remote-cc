# shellcheck shell=sh
# Sets whether sessions must go out through an exit (--rcb): VALUE is on or
# off, for the server (NAME empty) or for one user; "default" drops the user's
# own setting. Containers that are then on the wrong network are recreated, or
# stay pending while sessions run in them (WORKER_B64 then does it).
: "${DIR:?}" "${NAME?}" "${VALUE:?}" "${COMPOSE_B64:?}"
lock_server
load_server
f="$DIR/require-exit"
if [ -n "$NAME" ]; then
  valid_name "$NAME" || { echo "rcc: invalid user name $NAME" >&2; exit 2; }
  [ -d "$DIR/users/$NAME" ] || { echo "rcc: no user $NAME" >&2; exit 3; }
  f="$DIR/users/$NAME/require-exit"
fi
compose=$(printf '%s' "$COMPOSE_B64" | base64 -d)
want=$VALUE
[ "$VALUE" != default ] || want=$(cat "$DIR/require-exit" 2>/dev/null || true)
if [ "$want" = on ]; then
  running "$NET-egress" || { echo "rcc: this server has no running egress host, so nobody would have a network; nothing was changed (install it with 'server egress --rcb URL')" >&2; exit 3; }
  overrides_free || exit 3
  exit_net || {
    keep_exit_net || true   # takes back what exit_net did
    echo "rcc: this host cannot make the network for it (Docker's macvlan driver); nothing was changed" >&2; exit 4
  }
fi
if [ "$VALUE" = default ]; then rm -f "$f"; else echo "$VALUE" | replace_file "$f"; fi
# shellcheck disable=SC2046,SC2086 # one name per word
apply_settings "$compose" ${NAME:-$(user_names)}
