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
  for d in "$DIR" "$DIR"/users/*; do
    [ ! -f "$d/compose.override.yml" ] || exit_file "$d" || { echo "rcc: $d/compose.override.yml is not remote-cc's, and this setting needs a file of that name; nothing was changed" >&2; exit 3; }
  done
  exit_net || { echo "rcc: this host cannot make the network for it (Docker's macvlan driver); nothing was changed" >&2; exit 4; }
fi
if [ "$VALUE" = default ]; then rm -f "$f"; else echo "$VALUE" | replace_file "$f"; fi
moved=""
for n in ${NAME:-$(user_names)}; do
  [ -d "$DIR/users/$n" ] || continue
  # One that is pending already is told what it is to become.
  if [ ! -f "$DIR/users/$n/update-pending" ] && on_user_net "$n"; then continue; fi
  stage_user "$n" "$compose"
  moved="$moved $n"
done
start_worker
for n in $moved; do renew_user "$n"; done
# shellcheck disable=SC2154 # set by renew_user (lib/docker.sh)
echo "updated=$updated"
# shellcheck disable=SC2154
echo "pending=$pending"
if [ -n "$failed" ]; then echo "rcc: recreating failed:$failed (see the docker output above); it is retried in the background" >&2; exit 4; fi
