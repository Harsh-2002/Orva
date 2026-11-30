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

for _ in 1 2; do sh "$repo/scripts/rootfs-package-links.sh" "$root"; done
test ! -L "$root/etc/mtab"
test ! -L "$root/etc/alternatives/awk.1.gz"
test "$(readlink "$root/etc/alternatives/pager.1.gz")" = /usr/share/man/man1/more.1.gz
test "$(readlink "$root/etc/alternatives/nawk.1.gz")" = /different-target
test "$(readlink "$root/etc/alternatives/unrecognized")" = /missing
test -f "$root/etc/alternatives/rmt.8.gz"
echo 'PASS: rootfs packaging removes only reviewed incompatible links'
