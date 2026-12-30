#!/bin/sh
# Builds amircd with the public m68k-amigaos cross compiler image.
# Set CROSS=1 when m68k-amigaos-gcc is already on the PATH.
set -e
# Pinned, so that the same source always gives the same program.
# Keep this the same as in .devcontainer/Dockerfile.
IMAGE=amigadev/crosstools:m68k-amigaos@sha256:99ae9b90163ed546feea162f4037b972be8db8617c3ef0c26ca277f35fc4be82
cd "$(dirname "$0")"
FLAGS="-m68000 -Os -Wall -Wextra -Wno-pointer-sign -fomit-frame-pointer -fno-builtin -fno-toplevel-reorder -nostdlib -nostartfiles"
python3 icon.py icon.info > icon.h
CMD="m68k-amigaos-gcc $FLAGS -o amircd amircd.c -s -lgcc
for i in 1 2; do vasmm68k_mot -Fbin -quiet -pic -o loader\$i.bin loader\$i.asm; done"
if [ -n "$CROSS" ]; then
    sh -ec "$CMD"
else
    docker run --rm -v "$PWD:/work" -w /work "$IMAGE" sh -ec "$CMD"
fi
mkdir -p ../internal/agentbin
cp amircd ../internal/agentbin/amircd
rm amircd
mv -f loader1.bin loader2.bin ../internal/wack/
ls -l ../internal/agentbin/amircd

# The bootable floppy image needs amitools: pip install amitools
OUT="$PWD/../internal/agentbin"
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
printf 'amircd DEMO\n' > "$TMP/startup-sequence"
xdftool "$TMP/amircd.adf" format amircd + boot install + write "$OUT/amircd" amircd + write icon.info amircd.info \
    + makedir S + write "$TMP/startup-sequence" S/startup-sequence
gzip -9n -c "$TMP/amircd.adf" > "$OUT/amircd.adf.gz"
rm icon.info icon.h
ls -l "$OUT/amircd.adf.gz"
