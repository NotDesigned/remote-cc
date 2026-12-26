#!/bin/sh
# Prepare persistent state, then run sshd in the foreground.
set -e

# Host keys live in a volume so the fingerprint survives image rebuilds.
for t in ed25519 ecdsa rsa; do
  k=/etc/ssh/keys/ssh_host_${t}_key
  [ -f "$k" ] || ssh-keygen -q -t "$t" -N '' -f "$k"
done
chmod 600 /etc/ssh/keys/*_key

if [ "${RCC_ROLE:-}" = gateway ]; then
  # Readable by the gateway accounts (rcc-gateway-cmd hostkey); keys/ is 0700.
  install -m 644 /etc/ssh/keys/ssh_host_ed25519_key.pub /etc/ssh/rcc_gateway_hostkey.pub
  mkdir -p /etc/remote-cc/gateway /etc/remote-cc/keys
  # An sshd that was killed leaves its pid file, which a restart keeps: the
  # pid is this script's now (or nobody's), and the sync would end it.
  rm -f /run/sshd-gateway.pid
  rcc-gateway-sync
  exec /usr/sbin/sshd -D -e -f /etc/ssh/sshd_gateway_config -o PidFile=/run/sshd-gateway.pid
fi

# Authorized keys: from $AUTHORIZED_KEYS (added if missing) and/or a file
# already present in the /root volume.
mkdir -p /root/.ssh && chmod 700 /root/.ssh
touch /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys
if [ -n "${AUTHORIZED_KEYS:-}" ]; then
  printf '%s\n' "$AUTHORIZED_KEYS" | while IFS= read -r key; do
    [ -n "$key" ] || continue
    grep -qxF "$key" /root/.ssh/authorized_keys || printf '%s\n' "$key" >> /root/.ssh/authorized_keys
  done
fi
# A user's container authenticates with the key file the host mounts at
# /etc/remote-cc/userkeys. Only a single-container deployment (before
# server migrate, or restored by its rollback) depends on this file alone.
if [ ! -d /etc/remote-cc/userkeys ] && [ ! -s /root/.ssh/authorized_keys ]; then
  echo "remote-cc: no authorized keys; set AUTHORIZED_KEYS or put keys in <data>/root/.ssh/authorized_keys" >&2
fi
[ -e /dev/fuse ] || echo "remote-cc: /dev/fuse missing; start the container with the fuse device" >&2

exec /usr/sbin/sshd -D -e
