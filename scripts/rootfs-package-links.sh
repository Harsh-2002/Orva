#!/bin/sh
# Remove only known packaging links whose targets cannot exist in the sealed tree.
set -eu

root=${1:?usage: rootfs-package-links.sh ROOTFS}

if [ "$(readlink "$root/etc/mtab" || true)" = /proc/mounts ]; then
    rm "$root/etc/mtab"
fi

while read -r name target; do
    link="$root/etc/alternatives/$name"
    if [ "$(readlink "$link" || true)" = "$target" ] && [ ! -e "$root$target" ]; then
        rm "$link"
    fi
done <<'EOF'
awk.1.gz /usr/share/man/man1/mawk.1.gz
nawk.1.gz /usr/share/man/man1/mawk.1.gz
rmt.8.gz /usr/share/man/man8/rmt-tar.8.gz
pager.1.gz /usr/share/man/man1/more.1.gz
builtins.7.gz /usr/share/man/man7/bash-builtins.7.gz
which.1.gz /usr/share/man/man1/which.debianutils.1.gz
which.es1.gz /usr/share/man/es/man1/which.debianutils.1.gz
which.pl1.gz /usr/share/man/pl/man1/which.debianutils.1.gz
which.ja1.gz /usr/share/man/ja/man1/which.debianutils.1.gz
which.de1.gz /usr/share/man/de/man1/which.debianutils.1.gz
which.sl1.gz /usr/share/man/sl/man1/which.debianutils.1.gz
which.it1.gz /usr/share/man/it/man1/which.debianutils.1.gz
which.fr1.gz /usr/share/man/fr/man1/which.debianutils.1.gz
EOF

# Runtime roots are read-only; only the two empty scratch mountpoints keep
# their sticky, writable modes.
find "$root" -xdev \( -type d -o -type f \) -perm /022 \
    ! -path "$0" ! -path "${root%/}/tmp" ! -path "${root%/}/var/tmp" \
    -exec chmod go-w {} +
