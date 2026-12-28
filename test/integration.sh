#!/bin/sh
# End-to-end test of a remote-cc server, client and admin commands on one
# machine. CI ONLY: it installs packages, creates Linux users, Docker
# containers and networks, and edits ~/.ssh. Needs passwordless sudo, Docker,
#   RCC    the rcc binary to test
#   IMAGE  the server image (built locally)
# The machine is the Docker host (reached as $USER@localhost over ssh), the
# first user's machine (this account) and two more "machines" (Linux users
# alice and alice2).
set -eu
RCC=$(readlink -f "${RCC:?}")
TESTDIR=$(cd "$(dirname "$0")" && pwd)
IMAGE=${IMAGE:?}
ME=$(id -un)
ADMIN="$ME@localhost"

step() { printf '\n=== %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
as() { u=$1; shift; sudo -iu "$u" "$@"; }
expect_fail() { if "$@"; then fail "should have failed: $*"; fi; }
# rcc's session wants a terminal; script(1) provides one.
tty_run() { script -qefc "$*" /dev/null; }

step "prerequisites"
sudo apt-get install -y -qq openssh-server ripgrep >/dev/null
sudo systemctl start ssh 2>/dev/null || sudo service ssh start
chmod 755 "$HOME"
mkdir -p ~/.ssh && chmod 700 ~/.ssh
[ -f ~/.ssh/id_ed25519 ] || ssh-keygen -q -t ed25519 -N '' -f ~/.ssh/id_ed25519
cat ~/.ssh/id_ed25519.pub >> ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys
ssh-keyscan -t ed25519 localhost >> ~/.ssh/known_hosts 2>/dev/null
ssh -o BatchMode=yes "$ADMIN" true
sudo install -m 755 "$RCC" /usr/local/bin/remote-cc
for u in alice alice2 mallory; do id "$u" >/dev/null 2>&1 || sudo useradd -m -s /bin/bash "$u"; done
cat > /tmp/fake-claude <<'EOF'
#!/bin/sh
# Stands in for Claude Code: checks the mounted project and the command
# channel, then exits with the code given as "exit=N".
set -e
code=0
for a; do case $a in exit=*) code=${a#exit=} ;; esac; done
test "$(cat from-a.txt)" = hello-from-a
echo hello-from-b > from-b.txt
"$CLAUDE_CODE_SHELL_PREFIX" 'uname -n > ran-on.txt; pwd > pwd-on-a.txt'
test "$(cat ran-on.txt)" != "$(uname -n)"
exit "$code"
EOF
chmod 755 /tmp/fake-claude

step "server setup (through sudo)"
remote-cc server setup --image "$IMAGE" --user owner "$ADMIN"
alias=localhost-cc
[ "$(ssh -o BatchMode=yes "$alias" hostname)" = rcc-owner ] || fail "alias does not reach rcc-owner"
grep -q "Include remote-cc/config" ~/.ssh/config || fail "no Include in ~/.ssh/config"

step "session: files from here, commands run here, exit code"
sudo docker cp /tmp/fake-claude rcc-owner:/usr/local/bin/fake-claude
proj=$HOME/proj
mkdir -p "$proj" && echo hello-from-a > "$proj/from-a.txt"
tty_run "cd '$proj' && remote-cc --claude /usr/local/bin/fake-claude $alias"
[ "$(cat "$proj/from-b.txt")" = hello-from-b ] || fail "write through the mount"
[ "$(cat "$proj/ran-on.txt")" = "$(uname -n)" ] || fail "command did not run here"
[ "$(cat "$proj/pwd-on-a.txt")" = "$proj" ] || fail "command ran in the wrong directory"
set +e
tty_run "cd '$proj' && remote-cc --claude /usr/local/bin/fake-claude $alias -- exit=7"
rc=$?
set -e
[ "$rc" = 7 ] || fail "exit code $rc, want 7"
remote-cc account list "$alias"

step "session: the appended prompt; ~/.claude is the account's config dir; doctor"
cat > /tmp/fake-claude-env <<'EOF'
#!/bin/sh
# Records its arguments and what ~/.claude is, for itself and for a
# process it starts (as an MCP server would be).
set -e
for a; do printf '%s\n--rcc-arg--\n' "$a"; done > argv.txt
echo marker > "$CLAUDE_CONFIG_DIR/rcc-marker"
{
  [ "$(stat -c %d:%i "$HOME/.claude")" = "$(stat -c %d:%i "$CLAUDE_CONFIG_DIR")" ] && echo home-claude=config-dir
  cat "$HOME/.claude/settings.json"
  sh -c 'cat ~/.claude/rcc-marker'
} > env.txt
EOF
sudo docker cp /tmp/fake-claude-env rcc-owner:/usr/local/bin/fake-claude-env
sudo docker exec rcc-owner chmod 755 /usr/local/bin/fake-claude-env
# Shared settings with a statusLine script on the server: wrong, it runs here.
sudo docker exec rcc-owner sh -c 'mkdir -p /root/.claude && echo "{\"statusLine\": {\"type\": \"command\", \"command\": \"bash /root/.claude/sl.sh\"}}" > /root/.claude/settings.json'
rm -f "$proj/argv.txt" "$proj/env.txt"
tty_run "cd '$proj' && remote-cc --claude /usr/local/bin/fake-claude-env $alias -- -p 'it'\''s a prompt'"
[ "$(sed -n 1p "$proj/argv.txt")" = --append-system-prompt ] || fail "no appended prompt: $(head -3 "$proj/argv.txt")"
grep -qF -- "- $proj is the user's project directory" "$proj/argv.txt" || fail "the prompt does not name the project"
grep -q "hooks, the statusLine command" "$proj/argv.txt" || fail "the prompt does not say where hooks run"
grep -qx "it's a prompt" "$proj/argv.txt" || fail "claude's own arguments: $(cat "$proj/argv.txt")"
grep -qx home-claude=config-dir "$proj/env.txt" || fail "the container's .claude is not the account's config dir: $(cat "$proj/env.txt")"
grep -q statusLine "$proj/env.txt" || fail "shared settings unreadable through the covered .claude: $(cat "$proj/env.txt")"
[ "$(tail -1 "$proj/env.txt")" = marker ] || fail "a process claude starts does not see the covered .claude"
expect_fail sudo docker exec rcc-owner test -e /root/.claude/rcc-marker
tty_run "cd '$proj' && RCC_PROMPT=0 remote-cc --claude /usr/local/bin/fake-claude-env $alias"
expect_fail grep -q append-system-prompt "$proj/argv.txt"
remote-cc doctor "$alias" "$proj" | tee /tmp/doctor.out
grep -q "/root/.claude/sl.sh is a path on the server" /tmp/doctor.out || fail "doctor missed the server path"
sudo docker exec rcc-owner sh -c 'echo "{}" > /root/.claude/settings.json'

step "session: a command survives a dropped connection"
cat > /tmp/fake-claude-slow <<'EOF'
#!/bin/sh
# Its command is still running on this machine when the connection drops.
set -e
"$CLAUDE_CODE_SHELL_PREFIX" 'sleep 5; echo survived > survived.txt'
test "$(cat survived.txt)" = survived
EOF
sudo docker cp /tmp/fake-claude-slow rcc-owner:/usr/local/bin/fake-claude-slow
sudo docker exec rcc-owner chmod 755 /usr/local/bin/fake-claude-slow
rm -f "$proj/survived.txt"
# The shared ssh connection's process is titled "ssh: <ControlPath> [mux]".
( sleep 2; pkill -KILL -f '^ssh: .*/rcc/cm/[0-9a-f]+ \[mux\]' ) &
tty_run "cd '$proj' && remote-cc --claude /usr/local/bin/fake-claude-slow $alias" | tee /tmp/drop.out
wait
# A quick reconnect prints nothing on the terminal; the session log has it.
grep -q "connection lost" ~/.cache/rcc/last.log || fail "the dropped connection went unnoticed"
grep -q "reconnected after" ~/.cache/rcc/last.log || fail "no reconnect"
[ "$(cat "$proj/survived.txt")" = survived ] || fail "the command was lost in the reconnect"
[ "$(sudo docker exec rcc-owner sh -c 'ls /root/.cache/rcc/run | wc -l')" = 0 ] || fail "the session left its run directory"

step "real Claude Code (mock API): Bash tool, cwd, --worktree through local git, Grep through local rg"
gwip=$(sudo docker network inspect remote-cc -f '{{(index .IPAM.Config 0).Gateway}}')
rm -f /tmp/mock-results
python3 "$TESTDIR/mockapi.py" --listen "$gwip:8765" --log /tmp/mock-results \
  --command 'uname -n; pwd' --command 'mkdir -p sub && cd sub && git rev-parse --abbrev-ref HEAD' --command pwd \
  --command 'echo rcc-needle > found.txt' --tool 'Grep {"pattern": "rcc-needl[e]"}' \
  > /tmp/mockapi.log 2>&1 &
mock=$!
printf '#!/bin/sh\nexport ANTHROPIC_BASE_URL=http://%s:8765 ANTHROPIC_API_KEY=sk-ant-test CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1\nexec claude "$@"\n' "$gwip" > /tmp/claude-mock
chmod 755 /tmp/claude-mock
sudo docker cp /tmp/claude-mock rcc-owner:/usr/local/bin/claude-mock
repo=$HOME/repo
mkdir -p "$repo" && git -C "$repo" init -q && git -C "$repo" -c user.email=t@example.com -c user.name=t commit -q --allow-empty -m init
tty_run "cd '$repo' && remote-cc --claude /usr/local/bin/claude-mock $alias -- -w wt1 -p go --dangerously-skip-permissions --allowedTools Grep"
kill "$mock" 2>/dev/null || true
cat /tmp/mock-results
wt="$repo/.claude/worktrees/wt1"
r1=$(sed -n 1p /tmp/mock-results)
r2=$(sed -n 2p /tmp/mock-results)
r3=$(sed -n 3p /tmp/mock-results)
case "$r1" in *"$(uname -n)"*"$wt"*) ;; *) fail "Bash tool did not run here, in the worktree: $r1" ;; esac
case "$r2" in *worktree-wt1*) ;; *) fail "git in the worktree: $r2" ;; esac
case "$r3" in *"$wt/sub"*) ;; *) fail "cwd not kept between commands: $r3" ;; esac
git -C "$repo" worktree list | grep -q "$wt" || fail "worktree not created on this machine"
grep -q "cmd=git " ~/.cache/rcc/last.log || fail "Claude Code's git calls did not run here"
r5=$(sed -n 5p /tmp/mock-results)
case "$r5" in *'"is_error": false'*found.txt*) ;; *) fail "Grep tool: $r5" ;; esac
grep -q "cmd=rg .*rcc-needl" ~/.cache/rcc/last.log || fail "Claude Code's Grep did not run here"

step "claude install: rcc as claude for a program, no terminal; the API on this machine's loopback"
rm -f /tmp/mock-results2
python3 "$TESTDIR/mockapi.py" --listen 127.0.0.1:8766 --log /tmp/mock-results2 --command 'uname -n; pwd' \
  > /tmp/mockapi2.log 2>&1 &
mock=$!
remote-cc claude install --dir "$HOME/rcc-bin" >/dev/null
(cd "$repo" && remote-cc host use "$alias" >/dev/null)
out=$(cd "$repo" && RCC_FORWARD_AUTH=1 ANTHROPIC_BASE_URL=http://127.0.0.1:8766 ANTHROPIC_API_KEY=sk-ant-test \
  CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 "$HOME/rcc-bin/claude" -p go --output-format json --dangerously-skip-permissions </dev/null)
kill "$mock" 2>/dev/null || true
case "$out" in '{'*'"result":"DONE"'*) ;; *) fail "claude through remote-cc, stdout: $out" ;; esac
case "$(cat /tmp/mock-results2)" in *"$(uname -n)"*"$repo"*) ;; *) fail "claude through remote-cc: $(cat /tmp/mock-results2)" ;; esac
(cd "$repo" && "$HOME/rcc-bin/claude" --version) | grep -q "(Claude Code)" || fail "claude --version through remote-cc"
[ "$(cd / && RCC_REAL_CLAUDE=/bin/echo "$HOME/rcc-bin/claude" local-one)" = local-one ] || fail "outside a host use directory: not the local claude"
(cd "$repo" && remote-cc host use --clear >/dev/null)

step "server user add: invite, device join on another machine"
inv=$(remote-cc server user add "$ADMIN" alice | grep '^rcc1\.')
as alice remote-cc device join "$inv"
[ "$(as alice ssh -o BatchMode=yes "$alias" hostname)" = rcc-alice ] || fail "alice"
expect_fail as mallory remote-cc device join "$inv"
remote-cc server user list "$ADMIN" | grep -q alice || fail "server user list"

step "isolation"
expect_fail as alice ssh -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
  -J "$alias-gw" root@rcc-owner true
expect_fail as alice ssh -o BatchMode=yes "$alias-gw" true
expect_fail as alice ssh -o BatchMode=yes "$alias-gw" "invite ssh-ed25519 x 0123456789abcdef 1; id"
as alice ssh -o BatchMode=yes "$alias-gw" hostkey | grep -q '^ssh-ed25519 ' || fail "hostkey"

step "self-service devices"
dinv=$(as alice remote-cc device invite --ttl 2h "$alias" | grep '^rcc1\.')
as alice remote-cc device list "$alias" | tee /tmp/devs | grep -qi invite || fail "pending invite not listed"
as alice2 remote-cc device join "$dinv"
[ "$(as alice2 ssh -o BatchMode=yes "$alias" hostname)" = rcc-alice ] || fail "alice2"
expect_fail as mallory remote-cc device join "$dinv"
fp=$(as alice2 ssh-keygen -lf ".ssh/remote-cc/${alias}_ed25519" | awk '{print $2}')
as alice remote-cc device list "$alias" | grep -qF "$fp" || fail "device not listed"
as alice remote-cc device remove "$alias" "$fp"
expect_fail as alice2 ssh -o BatchMode=yes "$alias" true
[ "$(as alice ssh -o BatchMode=yes "$alias" hostname)" = rcc-alice ] || fail "alice lost access"
# Invites are capped per user.
for _ in 1 2 3 4 5; do as alice remote-cc device invite "$alias" >/dev/null 2>&1 || true; done
expect_fail as alice remote-cc device invite "$alias"

step "server user config / remove"
remote-cc server user config "$ADMIN" alice >/dev/null
remote-cc server user remove --purge "$ADMIN" alice
expect_fail as alice ssh -o BatchMode=yes "$alias" true
expect_fail sudo docker inspect rcc-alice >/dev/null 2>&1

step "server user rebuild: a fresh container, same user"
before=$(sudo docker inspect -f '{{.Id}}' rcc-owner)
remote-cc server user rebuild "$ADMIN" owner
[ "$(sudo docker inspect -f '{{.Id}}' rcc-owner)" != "$before" ] || fail "rcc-owner was not recreated"
[ "$(ssh -o BatchMode=yes "$alias" hostname)" = rcc-owner ] || fail "the rebuilt container is unreachable"
expect_fail remote-cc server user rebuild "$ADMIN" nobody

step "a stopped container: clear error, server update starts it"
sudo docker stop rcc-owner >/dev/null
if out=$(cd "$proj" && remote-cc --claude /usr/local/bin/fake-claude "$alias" 2>&1); then fail "connected to a stopped container"; fi
case "$out" in *"could not reach your container"*) ;; *) fail "no hint for a stopped container: $out" ;; esac
remote-cc server update --image "$IMAGE" "$ADMIN" | tee /tmp/upd
grep -q "started stopped container(s): rcc-owner" /tmp/upd || fail "server update did not start rcc-owner"
[ "$(ssh -o BatchMode=yes "$alias" hostname)" = rcc-owner ] || fail "after start"

step "server update"
remote-cc server update --image "$IMAGE" "$ADMIN"
[ "$(ssh -o BatchMode=yes "$alias" hostname)" = rcc-owner ] || fail "after update"

step "server require-exit: no way out of the container but the egress host's"
expect_fail remote-cc server require-exit "$ADMIN" on
# Stands in for the egress host: only sessions with --rcb would need a real one.
sudo docker run -d --name remote-cc-egress --entrypoint sleep "$IMAGE" infinity >/dev/null
online() { ssh -o BatchMode=yes "$alias" 'exec 3<>/dev/tcp/github.com/443' 2>/dev/null; }
online || fail "rcc-owner has no network to begin with"
remote-cc server require-exit "$ADMIN" on
remote-cc server user list "$ADMIN" | grep -Eq '^owner .* yes$' || fail "server user list does not show the exit"
[ "$(ssh -o BatchMode=yes "$alias" hostname)" = rcc-owner ] || fail "rcc-owner is unreachable on the exit-only network"
expect_fail online
if out=$(cd "$proj" && remote-cc --claude /usr/local/bin/fake-claude "$alias" 2>&1); then fail "a session without --rcb started"; fi
case "$out" in *"requires an exit"*) ;; *) fail "no word about the exit: $out" ;; esac
sudo touch /opt/remote-cc/update-pending   # the next update makes the gateway again
remote-cc server update --image "$IMAGE" "$ADMIN"
[ "$(sudo docker inspect -f '{{.HostConfig.NetworkMode}}' remote-cc-gateway)" = remote-cc ] || fail "the exit-only network is the gateway's main one"
[ "$(ssh -o BatchMode=yes "$alias" hostname)" = rcc-owner ] || fail "rcc-owner is unreachable through the new gateway"
remote-cc server user require-exit "$ADMIN" owner off
online || fail "the user's own setting did not give the network back"
remote-cc server require-exit "$ADMIN" off
remote-cc server user require-exit "$ADMIN" owner default
sudo docker rm -f remote-cc-egress >/dev/null
expect_fail sudo docker network inspect remote-cc-exit-only >/dev/null 2>&1
sudo docker restart remote-cc-gateway >/dev/null
for _ in $(seq 30); do online && break; sleep 1; done
online || fail "the gateway does not start without the exit-only network"

step "server require-version: a remote-cc that does not say its version is too old"
expect_fail remote-cc server require-version "$ADMIN" 0.12.0
remote-cc server require-version "$ADMIN" 0.13.0
if out=$(ssh -o BatchMode=yes "$alias" 'RCC_SOCK=x claude -p hi' 2>&1); then fail "it started Claude Code"; fi
case "$out" in *"needs remote-cc 0.13.0 or newer"*) ;; *) fail "no word about the version: $out" ;; esac
ssh -o BatchMode=yes "$alias" claude --version | grep -q "(Claude Code)" || fail "claude --version outside a session"
# The container is a new one.
sudo docker cp /tmp/fake-claude rcc-owner:/usr/local/bin/fake-claude
tty_run "cd '$proj' && remote-cc --claude /usr/local/bin/fake-claude $alias"
remote-cc server require-version "$ADMIN" off

step "server update during a session: gateway now, the user's container once the session ends"
printf 'FROM %s\nRUN echo v2 > /etc/rcc-image-mark\n' "$IMAGE" | sudo docker build -q -t rcc-test:v2 - >/dev/null
cat > /tmp/fake-long <<'EOF'
#!/bin/sh
# N seconds of work through the mount and the command channel, noting the
# image it runs on. N is the last argument (remote-cc puts its prompt first).
set -e
for n; do :; done
rm -f ticks.txt cmds.txt
i=0
while [ $i -lt "$n" ]; do
  i=$((i+1))
  echo "$i $(cat /etc/rcc-image-mark 2>/dev/null || echo v1)" >> ticks.txt
  if [ $((i % 5)) = 0 ]; then "$CLAUDE_CODE_SHELL_PREFIX" "echo $i >> cmds.txt"; fi
  sleep 1
done
echo done >> ticks.txt
EOF
# In /root: kept when the container is recreated.
sudo docker cp /tmp/fake-long rcc-owner:/root/fake-long
sudo docker exec rcc-owner chmod 755 /root/fake-long
gw0=$(sudo docker inspect -f '{{.Id}}' remote-cc-gateway)
u0=$(sudo docker inspect -f '{{.Id}}' rcc-owner)
rm -f "$proj/ticks.txt" /tmp/long.rc
( rc=0; tty_run "cd '$proj' && remote-cc --claude /root/fake-long $alias -- 40" > /tmp/long.out 2>&1 || rc=$?; echo "$rc" > /tmp/long.rc ) &
long=$!
for _ in $(seq 60); do [ -s "$proj/ticks.txt" ] && break; sleep 1; done
[ -s "$proj/ticks.txt" ] || fail "the long session did not start"
remote-cc server update --image rcc-test:v2 "$ADMIN" | tee /tmp/upd2
grep -q "pending: owner has 1 active session" /tmp/upd2 || fail "owner not reported pending"
[ "$(sudo docker inspect -f '{{.Id}}' remote-cc-gateway)" != "$gw0" ] || fail "the gateway was not recreated"
[ "$(sudo docker inspect -f '{{.Id}}' rcc-owner)" = "$u0" ] || fail "rcc-owner was recreated during its session"
remote-cc server user list "$ADMIN" | tee /tmp/users
grep -Eq '^owner .*pending' /tmp/users || fail "server user list does not show the pending update"
wait "$long" || true
cat /tmp/long.out
[ "$(cat /tmp/long.rc)" = 0 ] || fail "the session did not survive the update"
[ "$(tail -1 "$proj/ticks.txt")" = "done" ] || fail "the session's work was cut short"
[ "$(wc -l < "$proj/cmds.txt")" = 8 ] || fail "commands lost: $(cat "$proj/cmds.txt")"
grep -q "reconnected after" ~/.cache/rcc/last.log || fail "no reconnect through the new gateway"
grep -q "^40 v1$" "$proj/ticks.txt" || fail "the session moved images"
# The worker applies the pending update once the session has ended.
for _ in $(seq 60); do
  [ "$(sudo docker inspect -f '{{.Config.Image}}' rcc-owner)" = rcc-test:v2 ] && break; sleep 1
done
[ "$(sudo docker inspect -f '{{.Config.Image}}' rcc-owner)" = rcc-test:v2 ] || fail "the pending update was not applied"
tty_run "cd '$proj' && remote-cc --claude /root/fake-long $alias -- 2"
grep -q "^2 v2$" "$proj/ticks.txt" || fail "the next session is not on the new image"
remote-cc server user list "$ADMIN" | grep -Eq '^owner .*pending' && fail "still pending"

step "server migrate: a 0.4 single-container deployment"
ssh-keygen -q -t ed25519 -N '' -f ~/.ssh/single_ed25519
sdir=/opt/rcc-single sdata=/var/lib/rcc-single
sudo mkdir -p "$sdir"
sudo cp "$TESTDIR/testdata/compose.single.yml" "$sdir/compose.yml"
printf 'RCC_IMAGE=%s\nRCC_NAME=rccsingle\nRCC_DATA=%s\nRCC_PORT=2223\nRCC_PUBLISH=2223:22\nAUTHORIZED_KEYS=%s\n' \
  "$IMAGE" "$sdata" "$(cat ~/.ssh/single_ed25519.pub)" | sudo tee "$sdir/.env" >/dev/null
(cd "$sdir" && sudo docker compose up -d)
cat > ~/.ssh/single.conf <<EOF
Host single-old
    HostName localhost
    Port 2223
    User root
    HostKeyAlias single
Host single-gw
    HostName localhost
    Port 2223
    User bob
    HostKeyAlias single
Host single
    HostName rcc-bob
    User root
    ProxyJump single-gw
Host *
    IdentityFile ~/.ssh/single_ed25519
    IdentitiesOnly yes
    BatchMode yes
    UserKnownHostsFile ~/.ssh/single_known
    StrictHostKeyChecking accept-new
EOF
for _ in $(seq 30); do ssh -F ~/.ssh/single.conf single-old true 2>/dev/null && break; sleep 1; done
ssh -F ~/.ssh/single.conf single-old 'echo kept > /root/marker'
expect_fail remote-cc server init --install-dir "$sdir" "$ADMIN"
remote-cc server migrate --install-dir "$sdir" --name rccs --user bob --image "$IMAGE" "$ADMIN"
# Same host key (StrictHostKeyChecking would refuse a changed one), same data.
[ "$(ssh -F ~/.ssh/single.conf single cat /root/marker)" = kept ] || fail "migrated data"

step "server update --all (the main and the migrated server)"
remote-cc server list | tee /tmp/servers
[ "$(grep -c "$ADMIN" /tmp/servers)" = 2 ] || fail "server list should list both installs"
remote-cc server update --all --image "$IMAGE"
[ "$(ssh -o BatchMode=yes "$alias" hostname)" = rcc-owner ] || fail "after update --all"
[ "$(ssh -F ~/.ssh/single.conf single cat /root/marker)" = kept ] || fail "migrated server after update --all"
remote-cc server remove --purge --install-dir "$sdir" "$ADMIN"

step "server remove (it removes the image too, so it comes last)"
remote-cc server remove --purge "$ADMIN"
expect_fail sudo docker inspect remote-cc-gateway >/dev/null 2>&1
expect_fail sudo docker inspect rcc-owner >/dev/null 2>&1
remote-cc server list | grep -q "no servers" || fail "server remove should forget the server"

step "all passed"
