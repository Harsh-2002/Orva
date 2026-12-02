#!/bin/sh
# Run inside the disposable WSL 2 guest, from the Windows checkout.
set -eu

workspace=$PWD
scratch=$(mktemp -d)
cleanup() {
    if [ -f "$scratch/test/e2e/CHECKLIST.md" ]; then
        cp "$scratch/test/e2e/CHECKLIST.md" "$workspace/orva-wsl-checklist.md"
    fi
    rm -rf -- "$scratch"
}
trap cleanup EXIT

tar -xf orva-wsl-source.tar -C "$scratch"
install -m 0755 orva-wsl-cli "$scratch/orva-cli"
cd "$scratch"
docker buildx build --load --build-arg VERSION=desktop-qualification \
    --build-arg COMMIT="$1" -t orva:desktop-hosted .
python3 test/e2e/desktop.py --image orva:desktop-hosted --cli ./orva-cli
