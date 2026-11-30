#!/bin/sh
# Orva container entrypoint.
#
# The rootfs + adapters are baked into the image. When users mount a volume
# at /var/lib/orva to persist their DB + function code, that volume shadows
# the image's /var/lib/orva/rootfs. On first start the volume is empty and
# we copy the rootfs in. On upgrades the runtimes are replaced when the image
# carries a different interpreter (see rootfs-sync.sh), and the adapters are
# always refreshed.

set -e

IMAGE_ROOTFS=/opt/orva/rootfs
VOLUME_ROOTFS=/var/lib/orva/rootfs

RUNTIMES="node python"

# shellcheck source=/dev/null
. /usr/local/bin/orva-rootfs-sync
# shellcheck disable=SC2086  # RUNTIMES is a word list on purpose
sync_runtime_rootfs "$IMAGE_ROOTFS" "$VOLUME_ROOTFS" $RUNTIMES

# Always refresh the adapters + bundled SDK so image upgrades roll out
# even when the user has an existing volume. Includes the orva module
# (kv / invoke / jobs) introduced in v0.2.
rt=node
mkdir -p "$VOLUME_ROOTFS/$rt/opt/orva"
cp "$IMAGE_ROOTFS/$rt/opt/orva/adapter.js" "$VOLUME_ROOTFS/$rt/opt/orva/adapter.js"
if [ -d "$IMAGE_ROOTFS/$rt/opt/orva/node_modules/orva" ]; then
  # Replace rather than merge: older images shipped orva.js under the name
  # index.js, and a merge would leave that stale copy in the volume forever.
  rm -rf "$VOLUME_ROOTFS/$rt/opt/orva/node_modules/orva"
  mkdir -p "$VOLUME_ROOTFS/$rt/opt/orva/node_modules/orva"
  cp -a "$IMAGE_ROOTFS/$rt/opt/orva/node_modules/orva/." "$VOLUME_ROOTFS/$rt/opt/orva/node_modules/orva/"
fi
rt=python
mkdir -p "$VOLUME_ROOTFS/$rt/opt/orva"
cp "$IMAGE_ROOTFS/$rt/opt/orva/adapter.py" "$VOLUME_ROOTFS/$rt/opt/orva/adapter.py"
if [ -f "$IMAGE_ROOTFS/$rt/opt/orva/orva.py" ]; then
  cp "$IMAGE_ROOTFS/$rt/opt/orva/orva.py" "$VOLUME_ROOTFS/$rt/opt/orva/orva.py"
fi
if [ -f "$IMAGE_ROOTFS/$rt/opt/orva/py.typed" ]; then
  cp "$IMAGE_ROOTFS/$rt/opt/orva/py.typed" "$VOLUME_ROOTFS/$rt/opt/orva/py.typed"
fi

mkdir -p /var/lib/orva/functions

# /dev/net/tun is required by nsjail's --user_net (nstun backend) which
# powers the per-function egress toggle. Containers don't get it by
# default; mknod it here so functions with network_mode=egress can spin
# up their userspace TCP/UDP stack. Failure is non-fatal — only egress
# functions need it, and operators may have already provided the device
# via `docker run --device /dev/net/tun`.
if [ ! -e /dev/net/tun ]; then
  mkdir -p /dev/net 2>/dev/null || true
  if mknod /dev/net/tun c 10 200 2>/dev/null; then
    chmod 0666 /dev/net/tun
    echo ">> created /dev/net/tun for egress sandboxes"
  else
    echo ">> WARN: could not create /dev/net/tun — egress functions will fail to spawn"
    echo "         (re-run docker with --device /dev/net/tun if you need egress)"
  fi
fi

touch /var/lib/orva/.setup-complete

# The daemon prepares its own daemon/worker leaves inside this container's
# cgroup. Move only the known tini supervisor into a sibling leaf first:
# cgroup-v2 domain controllers cannot be enabled while tini shares the parent
# with the daemon. Never create a group at the host cgroup root.
if [ "${1:-}" = /usr/local/bin/orva ] && [ "${2:-}" = serve ]; then
  export ORVA_MANAGED_WITNESS_PATH="${ORVA_MANAGED_WITNESS_PATH-/var/lib/orva-host/witness}"
  data_dir=${ORVA_DATA_DIR:-/var/lib/orva}
  if [ "$ORVA_MANAGED_WITNESS_PATH" = /var/lib/orva-host/witness ] &&
     [ ! -e "$ORVA_MANAGED_WITNESS_PATH" ] && [ ! -L "$ORVA_MANAGED_WITNESS_PATH" ] &&
     [ ! -e "$data_dir/.orva-serving-mode" ] && [ ! -L "$data_dir/.orva-serving-mode" ] &&
     [ ! -e "$data_dir/orva.db" ] && [ ! -L "$data_dir/orva.db" ]; then
    "$1" setup --managed-witness "$ORVA_MANAGED_WITNESS_PATH"
  fi
fi
if [ "${1:-}" = /usr/local/bin/orva ] && [ "${2:-}" = serve ] &&
   [ -r /proc/self/cgroup ] && [ "$(cat "/proc/$PPID/comm" 2>/dev/null)" = tini ]; then
  cgroup_rel=$(sed -n 's/^0:://p' /proc/self/cgroup)
  case "$cgroup_rel" in
    /*) if [ "$cgroup_rel" != / ]; then
          cgroup_base=/sys/fs/cgroup$cgroup_rel
          mkdir -p "$cgroup_base/orva.supervisor"
          printf '%s\n' "$PPID" > "$cgroup_base/orva.supervisor/cgroup.procs"
        fi ;;
  esac
fi

exec "$@"
