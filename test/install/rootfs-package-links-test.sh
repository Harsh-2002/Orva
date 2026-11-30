#!/usr/bin/env bash
set -euo pipefail

repo=$(cd "$(dirname "$0")/../.." && pwd)
root=$(mktemp -d)
trap 'rm -r "$root"' EXIT
mkdir -p "$root/etc/alternatives" "$root/usr/share/man/man1"
ln -s /proc/mounts "$root/etc/mtab"
ln -s /usr/share/man/man1/mawk.1.gz "$root/etc/alternatives/awk.1.gz"
ln -s /usr/share/man/man1/more.1.gz "$root/etc/alternatives/pager.1.gz"
touch "$root/usr/share/man/man1/more.1.gz"
ln -s /different-target "$root/etc/alternatives/nawk.1.gz"
ln -s /missing "$root/etc/alternatives/unrecognized"
touch "$root/etc/alternatives/rmt.8.gz"
mkdir -p "$root/tmp" "$root/var/tmp" "$root/run/lock"
chmod 1777 "$root/tmp" "$root/var/tmp" "$root/run/lock"
chmod 0666 "$root/etc/alternatives/rmt.8.gz"

for _ in 1 2; do sh "$repo/scripts/rootfs-package-links.sh" "$root"; done
test ! -L "$root/etc/mtab"
test ! -L "$root/etc/alternatives/awk.1.gz"
test "$(readlink "$root/etc/alternatives/pager.1.gz")" = /usr/share/man/man1/more.1.gz
test "$(readlink "$root/etc/alternatives/nawk.1.gz")" = /different-target
test "$(readlink "$root/etc/alternatives/unrecognized")" = /missing
test "$(stat -c %a "$root/etc/alternatives/rmt.8.gz")" = 644
test "$(stat -c %a "$root/run/lock")" = 1755
test "$(stat -c %a "$root/tmp")" = 1777
test "$(stat -c %a "$root/var/tmp")" = 1777
echo 'PASS: rootfs packaging removes reviewed incompatible links and normalizes writable modes'
