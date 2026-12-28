# shellcheck shell=sh
# Docker helpers shared by the server scripts (run as root on the host).
# The host's sh may be dash, bash or busybox.
LC_ALL=C; export LC_ALL   # [a-z] means ASCII

if ! command -v docker >/dev/null; then
  if [ "${INSTALL_DOCKER:-0}" = 1 ]; then
    echo "rcc: installing Docker with the official script (get.docker.com) …" >&2
    command -v curl >/dev/null || { apt-get update -qq && apt-get install -y -qq curl; } >&2
    curl -fsSL https://get.docker.com | sh >&2
  else
    echo "rcc: docker is not installed on this host (rerun with --install-docker)" >&2; exit 3
  fi
fi
docker compose version >/dev/null 2>&1 || { echo "rcc: the docker compose plugin is missing on this host" >&2; exit 3; }

# lock_server: from here on, no other admin command and not the pending-update
# worker changes the server in $DIR. Held until the script ends.
lock_server() {
  command -v flock >/dev/null || { echo "rcc: flock (util-linux) is missing on this host" >&2; exit 3; }
  [ -d "$DIR" ] || return 0
  ( umask 077; : >> "$DIR/.lock" )
  exec 7>"$DIR/.lock"
  flock -n 7 || {
    echo "rcc: waiting for another remote-cc command on this server …" >&2
    flock -w "${LOCK_WAIT:-900}" 7 || { echo "rcc: that command is still running; try again later" >&2; exit 3; }
  }
}

# in_container CONTAINER COMMAND...: docker exec with a time limit. A user is
# root in their container, so what runs there may hang and may print anything:
# its output is data to be checked (count, hostkey), never evaluated, not even
# as a number: bash's arithmetic runs the command in a[$(command)].
in_container() { timeout 60 docker exec "$@"; }

# count [DEFAULT]: the number on stdin's first line, or DEFAULT (0).
count() {
  c=$(head -c 64 | sed -n '1s/^0*\([0-9]\{1,6\}\)$/\1/p')
  echo "${c:-${1:-0}}"
}

# compose_dir CONTAINER: the dir of its compose project ("" when it has none or
# does not exist).
compose_dir() { docker inspect -f '{{index .Config.Labels "com.docker.compose.project.working_dir"}}' "$1" 2>/dev/null || true; }

# owned_by CONTAINER DIR: fail unless CONTAINER is absent or was created by
# the compose project in DIR. Never touch containers of other deployments or
# unrelated projects.
owned_by() {
  wd=$(compose_dir "$1")
  if [ -n "$wd" ] && [ "$wd" != "$2" ]; then
    echo "rcc: a container named $1 already exists and belongs to $wd; refusing to touch it (choose another name)" >&2
    exit 3
  fi
  if [ -z "$wd" ] && docker inspect "$1" >/dev/null 2>&1; then
    echo "rcc: a container named $1 already exists (not created by remote-cc); refusing to touch it" >&2
    exit 3
  fi
}

# count_sh: shell code, run inside a user container, that sets n to its
# live rcc sessions and r to those of them with --rcb (which use the egress
# host). A daemon pid counts only while its command line still names the run
# dir (pids are reused after a restart); older rcc left only Claude's pid.
count_sh() {
  cat <<'EOF'
n=0; r=0
for d in /root/.cache/rcc/run/*/; do
  live=0
  if [ -f "$d/daemon.pid" ]; then
    p=$(cat "$d/daemon.pid"); kill -0 "$p" 2>/dev/null && tr "\0" "\n" < "/proc/$p/cmdline" 2>/dev/null | grep -qxF "${d%/}" && live=1
  elif [ -f "$d/pid" ]; then
    kill -0 "$(cat "$d/pid")" 2>/dev/null && live=1
  fi
  [ "$live" = 1 ] || continue
  n=$((n+1))
  # The launch script names the session's remote-claude-browser node.
  grep -q "^RCB_NODE='[^']" "$d/launch.sh" 2>/dev/null && r=$((r+1))
done
EOF
}

# active_sessions CONTAINER: number of live rcc sessions in it (0 if absent).
# shellcheck disable=SC2016 # expanded by the container's sh
active_sessions() { in_container "$1" sh -c "$(count_sh)"'; echo $n' 2>/dev/null | count; }

# rcb_sessions CONTAINER: number of live --rcb sessions in it (0 if absent).
# shellcheck disable=SC2016 # expanded by the container's sh
rcb_sessions() { in_container "$1" sh -c "$(count_sh)"'; echo $r' 2>/dev/null | count; }

# Deferred updates. The update-pending mark of a user (users/NAME/), of the
# egress host (egress/) or of the gateway (the install dir itself) says that
# its container must be recreated from the compose file next to it. It is set
# before that file changes and cleared once the new container is up, so neither
# a failure nor a run cut short is lost. Containers in use keep their mark; a
# worker on the host (server/pending.sh) recreates them once nothing uses them
# any more.
#
# A script marks everything it will recreate and starts the worker before it
# recreates the first: when the admin's connection goes away, the next write
# to it ends docker compose or the script, wherever it is, and the worker,
# which waits for the lock, does the rest.
#
# Inside a user container, /run/rcc-start.lock (flock) orders the two sides:
# a session start (client/session.sh) holds it from its check until its
# daemon runs; claim_user holds it while it counts sessions and, if there
# are none, writes /run/rcc-updating, which turns later session starts away
# until the container is replaced (/run is not kept across a recreate).
# /run/rcc-update-pending tells the user's sessions an update is waiting.

# claim_sh: run inside a user container; exit 0 = claimed (no sessions,
# new ones turned away), 1 = sessions running (count printed), 2 = timeout.
claim_sh() {
  cat <<'EOF'
if command -v flock >/dev/null; then
  exec 9>/run/rcc-start.lock
  flock -w 30 9 || exit 2
fi
EOF
  count_sh
  cat <<'EOF'
if [ "$n" -gt 0 ]; then echo "$n"; exit 1; fi
date +%s > /run/rcc-updating
EOF
}

# claim_user NAME: claim_sh in rcc-NAME; prints its session count ("?" when it
# gave none) if it could not be claimed. A container that is not running runs
# no session: claimed.
claim_user() {
  running "rcc-$1" || return 0
  cu=$({ in_container "rcc-$1" sh -c "$(claim_sh)" && echo claimed; } | head -c 64)
  [ "$cu" != claimed ] || return 0
  printf '%s\n' "$cu" | count '?'
  return 1
}

# mark_pending DIR: DIR's container must be recreated from its compose file.
mark_pending() { date +%s > "$DIR/$1/update-pending"; }

# recreate_user NAME: replace rcc-NAME with a container from its compose
# file (and the image it names). It ends the sessions in it: see renew_user.
recreate_user() {
  mark_pending "users/$1"
  ru_p=$(compose_project "rcc-$1")
  if [ -n "$ru_p" ] && [ "$ru_p" != "rcc-$1" ]; then docker rm -f "rcc-$1" >/dev/null; fi   # rcc <= 0.4.0 project name
  if { ! must_exit "$1" || exit_net; } && (cd "$DIR/users/$1" && docker compose up -d --force-recreate --quiet-pull >&2); then
    rm -f "$DIR/users/$1/update-pending"
  else
    in_container "rcc-$1" rm -f /run/rcc-updating 2>/dev/null || true
    return 1
  fi
}

# stage_user NAME COMPOSE: rcc-NAME is to be recreated from the compose file
# COMPOSE, as the settings (below) say.
stage_user() {
  mark_pending "users/$1"
  printf '%s\n' "$2" | replace_file "$DIR/users/$1/compose.yml"
  su_env=""; su_net=""
  if must_exit "$1"; then
    su_env="
      RCC_EXIT_REQUIRED: '1'"   # for client/probe.sh
    su_net="
networks:
  remote-cc:
    name: $NET-exit-only"
  fi
  su_v=$(required_version)
  [ -z "$su_v" ] || su_env="$su_env
      RCC_REQUIRE_VERSION: '$su_v'"   # for deploy/rcc-claude
  if [ -n "$su_env" ]; then
    replace_file "$DIR/users/$1/compose.override.yml" <<YML
$own_mark
services:
  remote-cc:
    environment:$su_env$su_net
YML
  elif own_override "$DIR/users/$1"; then
    rm -f "$DIR/users/$1/compose.override.yml"
  fi
}

# data_owner: the gateway of another server whose data is $DATA, if there is
# one; it fails when Docker does not tell.
data_owner() {
  do_names=$(docker ps -a --filter "volume=$DATA/gateway/ssh" --format '{{.Names}}') || return 1
  for do_c in $do_names; do
    [ "$(compose_dir "$do_c")" = "$DIR" ] || { echo "$do_c"; return 0; }
  done
}

# renew_user NAME: recreate the staged rcc-NAME, unless sessions run in it (and
# FORCE is not 1): then it stays pending. Adds NAME to updated, pending or
# failed.
renew_user() {
  if [ "${FORCE:-0}" = 1 ] || rn_n=$(claim_user "$1"); then
    if recreate_user "$1"; then updated="$updated $1"; else failed="$failed rcc-$1"; fi
  else
    in_container "rcc-$1" touch /run/rcc-update-pending 2>/dev/null || true   # tells their sessions
    if must_exit "$1"; then rn_do='touch'; else rn_do='rm'; fi
    in_container "rcc-$1" "$rn_do" -f /run/rcc-exit-required 2>/dev/null || true   # and those to come
    required_version | in_container -i "rcc-$1" sh -c 'cat > /run/rcc-require-version' 2>/dev/null || true
    pending="$pending $1($rn_n)"
  fi
}
updated=""; pending=""; failed=""

# user_current NAME COMPOSE IMAGE_ID: whether rcc-NAME already is what
# stage_user and renew_user would make it.
user_current() {
  [ ! -f "$DIR/users/$1/update-pending" ] && [ "$(docker inspect -f '{{.Image}}' "rcc-$1" 2>/dev/null)" = "$3" ] &&
    [ "$2" = "$(cat "$DIR/users/$1/compose.yml" 2>/dev/null)" ] && [ "$(compose_project "rcc-$1")" = "rcc-$1" ] &&
    [ "$(egress_src "rcc-$1")" = "$DATA/egress/users/$1" ] && as_set "$1"
}

# The deployer's settings are files with one word: require-exit (on or off;
# also a user's own, in users/NAME/) and require-version (the oldest remote-cc
# that starts sessions). They reach a container in a compose.override.yml, which
# docker compose adds to the compose.yml beside it: rcc <= 0.12 writes only that
# one, so its server update leaves them in force.

own_mark='# remote-cc: from server require-exit and require-version'   # their first line

# own_override DIR: whether DIR has such a file (and not one of the deployer's).
own_override() { [ "$(head -1 "$1/compose.override.yml" 2>/dev/null)" = "$own_mark" ]; }

# overrides_free: fail if the deployer has files of that name.
overrides_free() {
  for of_d in "$DIR" "$DIR"/users/*; do
    [ ! -f "$of_d/compose.override.yml" ] || own_override "$of_d" ||
      { echo "rcc: $of_d/compose.override.yml is not remote-cc's, and this setting needs a file of that name; nothing was changed" >&2; return 1; }
  done
}

# required_version: the oldest remote-cc that may start sessions ("": any).
required_version() { cat "$DIR/require-version" 2>/dev/null || true; }

# older A B: whether release A is older than B (both X.Y.Z).
older() {
  awk -v a="$1" -v b="$2" 'BEGIN {
    split(a, x, "."); split(b, y, ".")
    for (i = 1; i <= 3; i++) if (x[i] + 0 != y[i] + 0) exit !(x[i] + 0 < y[i] + 0)
    exit 1
  }'
}

# as_set NAME: whether rcc-NAME was made with the settings as they are.
as_set() {
  on_user_net "$1" &&
    [ "$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "rcc-$1" 2>/dev/null | sed -n 's/^RCC_REQUIRE_VERSION=//p')" = "$(required_version)" ]
}

# apply_settings COMPOSE NAME...: recreate the containers of these users that
# are not as set, or leave them pending; print updated=, pending= and failed=.
apply_settings() {
  as_compose=$1; shift
  as_users=""
  for as_n in "$@"; do
    [ -d "$DIR/users/$as_n" ] || continue
    # One that is pending already is told what it is to become.
    if [ ! -f "$DIR/users/$as_n/update-pending" ] && as_set "$as_n"; then continue; fi
    stage_user "$as_n" "$as_compose"
    as_users="$as_users $as_n"
  done
  start_worker
  for as_n in $as_users; do renew_user "$as_n"; done
  keep_exit_net || true   # else the next server update does it
  echo "updated=$updated"
  echo "pending=$pending"
  echo "failed=$failed"
}

# Users who must go out through an exit have their container on the network
# $NET-exit-only instead of $NET. Only the gateway and the other such containers
# are on it, and nothing leads out of it: what is left to a session is the
# egress host's namespace, which it enters through the user's socket. It is a
# macvlan without a parent device, not a bridge: on a bridge, an internal one
# too, a container's root can reach whatever listens on this host (its IPv6
# link-local address is always there).

# must_exit NAME: whether this user must: their own setting, else the server's.
must_exit() {
  me_f="$DIR/users/$1/require-exit"
  [ -f "$me_f" ] || me_f="$DIR/require-exit"
  [ "$(cat "$me_f" 2>/dev/null)" = on ]
}

# net_mode CONTAINER: its main network ("" if there is no such container).
net_mode() { docker inspect -f '{{.HostConfig.NetworkMode}}' "$1" 2>/dev/null || true; }

# on_user_net NAME: whether rcc-NAME was made for the network it belongs on.
on_user_net() {
  case "$(net_mode "rcc-$1")" in
    "$NET-exit-only") must_exit "$1" ;;
    *) ! must_exit "$1" ;;
  esac
}

# exit_net_exists, make_exit_net: the network itself.
exit_net_exists() { docker network inspect "$NET-exit-only" >/dev/null 2>&1; }
make_exit_net() { exit_net_exists || docker network create -d macvlan --internal "$NET-exit-only" >/dev/null; }

# gateway_on_exit_net: whether the gateway is on it.
gateway_on_exit_net() {
  docker inspect -f '{{range $n, $_ := .NetworkSettings.Networks}}{{println $n}}{{end}}' "$GW" 2>/dev/null | grep -qxF "$NET-exit-only"
}

# exit_net: make sure that there is an exit-only network with the gateway on
# it, also the next gateway.
exit_net() {
  make_exit_net || return 1
  if [ -n "$(net_mode "$GW")" ] && ! gateway_on_exit_net; then
    docker network connect "$NET-exit-only" "$GW" || return 1
  fi
  # priority: never the gateway's main network (its NetworkMode).
  replace_file "$DIR/compose.override.yml" <<YML
$own_mark
services:
  gateway:
    networks:
      exit-only:
        priority: -1
networks:
  exit-only:
    name: $NET-exit-only
    external: true
YML
}

# keep_exit_net: exit_net while a user needs it: one who must exit, or whose
# container is still there. Else take the gateway off the network, which cuts
# nobody off, and remove it: a gateway that names a network that is gone does
# not start again.
keep_exit_net() {
  own_override "$DIR" || exit_net_exists || return 0
  for kn_n in $(user_names); do
    if must_exit "$kn_n" || ! on_user_net "$kn_n"; then exit_net; return; fi
  done
  if own_override "$DIR"; then rm -f "$DIR/compose.override.yml"; fi
  exit_net_exists || return 0
  if gateway_on_exit_net && { [ "$(net_mode "$GW")" = "$NET-exit-only" ] || ! docker network disconnect "$NET-exit-only" "$GW"; }; then
    recreate_gateway || return 1
  fi
  docker network rm "$NET-exit-only" >/dev/null
}

# recreate_gateway: replace the gateway with a container from its compose file.
# It keeps no session state and its host keys live in <data>/gateway/ssh, so
# sessions passing through it reconnect to the new one by themselves.
recreate_gateway() {
  mark_pending .
  { ! own_override "$DIR" || make_exit_net; } &&
    (cd "$DIR" && docker compose up -d --force-recreate >&2) && rm -f "$DIR/update-pending"
}

# recreate_egress: replace the egress host with a container from its compose
# file (compose alone misses a re-pulled :latest, hence --force-recreate).
# When compose fails it returns compose's status (and set -e stops a script).
recreate_egress() {
  mark_pending egress
  (cd "$DIR/egress" && docker compose up -d --pull missing --quiet-pull --force-recreate >&2) &&
    rm -f "$DIR/egress/update-pending"
}

# egress_busy: number of --rcb sessions across all users.
egress_busy() {
  eb=0
  for eb_n in $(user_names); do eb=$((eb + $(rcb_sessions "rcc-$eb_n"))); done
  echo "$eb"
}

# any_pending: whether the gateway, a user (in the list) or the egress host is
# pending.
any_pending() {
  [ ! -f "$DIR/update-pending" ] || return 0
  [ ! -f "$DIR/egress/update-pending" ] || return 0
  for ap_n in $(user_names); do [ ! -f "$DIR/users/$ap_n/update-pending" ] || return 0; done
  return 1
}

# start_worker: run server/pending.sh (WORKER_B64) in the background unless
# one runs already; it exits once nothing is pending.
start_worker() {
  [ -n "${WORKER_B64:-}" ] || return 0
  any_pending || return 0
  printf '%s' "$WORKER_B64" | base64 -d | replace_file "$DIR/pending-worker.sh"
  if command -v systemd-run >/dev/null && [ -d /run/systemd/system ]; then
    # Fails harmlessly while the unit (the worker) still runs.
    systemd-run --quiet --collect --unit "rcc-pending-$NET" sh "$DIR/pending-worker.sh" >/dev/null 2>&1 || true
  else
    # 7: without lock_server's lock, which would last as long as the worker.
    setsid nohup sh "$DIR/pending-worker.sh" >>"$DIR/pending-worker.log" 2>&1 </dev/null 7>&- &
  fi
}

# wait_up CONTAINER...: wait until each one's sshd answers (60s). A host key
# alone is not enough: the entrypoint generates more keys before sshd starts,
# and the gateway's sshd re-executes itself after rcc-gateway-sync.
wait_up() {
  i=0
  for c in "$@"; do
    until [ -n "$(in_container "$c" ssh-keyscan -T 2 -t ed25519 127.0.0.1 2>/dev/null)" ]; do
      i=$((i+1)); [ $i -gt 60 ] && { echo "rcc: container $c did not come up" >&2; return 1; }
      sleep 1
    done
  done
}

# Some host dirs are mounted writable into containers: a user's key dir,
# /root and /etc/ssh/keys (the user is root in their container), and the
# gateway's dirs. Root on the host never opens, writes or chmods a path
# inside them: a symlink, FIFO or device node planted there would aim it at
# the host's own files. Their files are read and written inside the container
# (docker exec), where a symlink reaches only that container's own files.

# valid_name NAME: a server user name (names become paths below $DATA). The
# gateway never lets root in.
valid_name() {
  case "$1" in ''|root|[!a-z]*|*[!a-z0-9-]*) return 1 ;; esac
  [ ${#1} -le 31 ]
}

# user_names: the users in the gateway's list, one per line. Lines that are
# not user names are skipped: the gateway can write that file.
user_names() {
  [ -f "$DATA/gateway/etc/users" ] || return 0
  while IFS= read -r n; do
    if valid_name "$n"; then echo "$n"; fi
  done < "$DATA/gateway/etc/users"
}

# replace_file FILE [TMPDIR]: replace FILE with stdin in one step, so a run cut
# short leaves the old file or the new one.
replace_file() {
  [ ! -L "$1" ] || rm -f "$1"   # busybox's mv -T refuses a link to a directory
  rf_tmp=$(mktemp "${2:-$(dirname "$1")}/.rcc.XXXXXX") || return 1
  if cat > "$rf_tmp" && chmod 644 "$rf_tmp" && mv -Tf "$rf_tmp" "$1"; then return 0; fi
  rm -f "$rf_tmp"
  return 1
}

# set_users: make stdin the gateway's list of users. The gateway can write that
# dir: the new file is made outside it, and the rename replaces a symlink
# planted there (mv -T: also one to a directory) instead of following it.
set_users() { replace_file "$DATA/gateway/etc/users" "$DATA"; }

# running CONTAINER: whether it is running. Docker also calls one that ends
# again and again "running" while it waits to start it once more.
running() { [ "$(docker inspect -f '{{.State.Running}} {{.State.Restarting}}' "$1" 2>/dev/null)" = "true false" ]; }

# compose_project CONTAINER: its compose project ("" when it has none or does
# not exist; never fails, so a missing container is no error under set -e).
compose_project() { docker inspect -f '{{index .Config.Labels "com.docker.compose.project"}}' "$1" 2>/dev/null || true; }

# egress_src CONTAINER: the host dir mounted at /run/rcc-egress ("" if none).
egress_src() { docker inspect -f '{{range .Mounts}}{{if eq .Destination "/run/rcc-egress"}}{{.Source}}{{end}}{{end}}' "$1" 2>/dev/null || true; }

# image_id IMAGE: the id of the local image ("" if there is none).
image_id() { docker image inspect -f '{{.Id}}' "$1" 2>/dev/null || true; }

# pull_image IMAGE: fetch it and print its id; an old copy will do.
pull_image() {
  docker pull -q "$1" >/dev/null 2>&1 || echo "rcc: warning: could not pull $1; using the local image" >&2
  image_id "$1"
}

# claude_version CONTAINER: what its claude --version says, as printable ASCII
# (busybox's tr knows no [:print:]).
claude_version() { in_container "$1" claude --version 2>/dev/null | head -c 80 | head -1 | tr -cd ' -~'; }

# env_set FILE KEY VALUE: make KEY=VALUE the one KEY line of the .env file
# FILE (left as it is when it has that exact line). KEY is a fixed name.
env_set() {
  [ -f "$1" ] || { echo "rcc: $1 is missing" >&2; return 1; }
  if grep -qxF "$2=$3" "$1"; then return 0; fi
  { sed "/^$2=/d" "$1"; echo "$2=$3"; } | replace_file "$1"
}

# ensure_up CONTAINER: start it if it exists but is stopped.
ensure_up() {
  running "$1" && return 0
  docker inspect "$1" >/dev/null 2>&1 || { echo "rcc: container $1 is missing (run server update)" >&2; return 1; }
  echo "rcc: starting $1 …" >&2
  docker start "$1" >/dev/null && wait_up "$1"
}

# hostkey CONTAINER: "ssh-ed25519 base64" of its ssh host key, read inside it.
hostkey() {
  # shellcheck disable=SC2016 # expanded by the container's sh
  in_container "$1" sh -c 'awk '\''{print $1" "$2; exit}'\'' /etc/ssh/keys/ssh_host_ed25519_key.pub' 2>/dev/null |
    head -c 200 | grep -m 1 -E '^ssh-ed25519 [A-Za-z0-9+/]{20,}={0,2}$' || true
}

# keys_sh: the script add_keys runs inside a container.
keys_sh() {
  cat <<'EOF'
set -eu
f=$1
if command -v flock >/dev/null; then exec 9>/run/rcc-keys.lock; flock -w 30 9; fi
[ -d "$(dirname "$f")" ] || { echo "rcc: $(dirname "$f") is missing in this container" >&2; exit 3; }
[ -f "$f" ] || : > "$f"
now=$(date +%Y%m%d%H%M)
tmp=$(mktemp "$f.XXXXXX")
awk -v now="$now" '{ if (match($0, /expiry-time="[0-9]+"/)) { t=substr($0, RSTART+13, 12); if (t < now) next } print }' "$f" > "$tmp"
while IFS= read -r l || [ -n "$l" ]; do
  [ -n "$l" ] || continue
  grep -qxF "$l" "$tmp" || printf '%s\n' "$l" >> "$tmp"
done
chmod 644 "$tmp"
mv -f "$tmp" "$f"
EOF
}

# add_keys CONTAINER FILE: inside CONTAINER (as its root), drop the lines of
# the authorized_keys file FILE whose expiry-time has passed and add the lines
# on stdin it lacks. Atomic and under /run/rcc-keys.lock, like everything that
# writes these files: rcc-enroll, rcc-self-invite, device/*.sh.
add_keys() { in_container -i "$1" sh -c "$(keys_sh)" sh "$2" >/dev/null; }

# userkeys: a user's key file, as their container sees it.
userkeys=/etc/remote-cc/userkeys/authorized_keys

# add_user_keys NAME: add_keys on NAME's key file, in rcc-NAME.
add_user_keys() { add_keys "rcc-$1" "$userkeys"; }

# count_keys CONTAINER: the plain keys (not invites) in its user key file.
count_keys() {
  # shellcheck disable=SC2016 # expanded by the container's sh
  in_container "$1" sh -c '{ grep -v rcc-invite- "$1" || true; } | grep -c " " || true' sh "$userkeys" 2>/dev/null | count -
}

# clean_path: the path on stdin in the form Docker reports it in. .env may hold
# one as it was typed (rcc <= 0.11).
clean_path() { sed 's#//*#/#g; s#\(.\)/$#\1#'; }

# load_server: read the multi-user deployment in $DIR into DATA IMAGE PORT GW
# NET PUBLIC_HOST ("": the address the admin uses).
# shellcheck disable=SC2034 # the variables are for the calling script
load_server() {
  if [ ! -f "$DIR/multi-user" ]; then
    if [ -f "$DIR/compose.yml" ]; then
      echo "rcc: $DIR holds a single-container deployment, which is no longer supported; convert it with 'server migrate --user NAME'" >&2
    else
      echo "rcc: no remote-cc server in $DIR (run server setup first)" >&2
    fi
    exit 3
  fi
  DATA=$(sed -n 's/^RCC_DATA=//p' "$DIR/.env" | clean_path)
  IMAGE=$(sed -n 's/^RCC_IMAGE=//p' "$DIR/.env")
  PORT=$(sed -n 's/^RCC_PORT=//p' "$DIR/.env"); PORT=${PORT:-2222}
  GW=$(sed -n 's/^RCC_GATEWAY=//p' "$DIR/.env"); GW=${GW:-remote-cc-gateway}
  NET=$(sed -n 's/^RCC_NETWORK=//p' "$DIR/.env"); NET=${NET:-remote-cc}
  PUBLIC_HOST=$(sed -n 's/^RCC_PUBLIC_HOST=//p' "$DIR/.env")
  [ -n "$DATA" ] || { echo "rcc: $DIR/.env has no RCC_DATA" >&2; exit 3; }
  mkdir -p "$DATA/invites"; chmod 755 "$DATA/invites"
}
