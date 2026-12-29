#!/bin/bash
# setup.sh: a runnable copy of 988ba579 in $1, whose @legion links stay inside the copy.
set -u
r=$1; W=$LEGION_WORKSPACE; N=849cd13508d56453563e63e6e5b2517e5057de7c
mkdir -p "$r"
git -C "$W" archive "$N" package.json bun.lock packages/contracts packages/test-fixtures packages/cipher-client packages/envoy-client packages/claude-envoy packages/pi-envoy packages/pi-shared bazel/bun | tar -x -C "$r"
mkdir -p "$r/node_modules"
for e in "$W"/node_modules/*; do n=$(basename "$e"); [ "$n" = @legion ] || ln -sfn "$e" "$r/node_modules/$n"; done
for p in "$r"/packages/*; do n=$(basename "$p"); [ -d "$W/packages/$n/node_modules" ] || continue
  mkdir -p "$p/node_modules"
  for e in "$W/packages/$n"/node_modules/*; do m=$(basename "$e"); [ "$m" = @legion ] || ln -sfn "$(readlink -f "$e")" "$p/node_modules/$m"; done
  for e in "$W/packages/$n"/node_modules/@legion/*; do m=$(basename "$e"); mkdir -p "$p/node_modules/@legion"; ln -sfn "$r/packages/$m" "$p/node_modules/@legion/$m"; done
done
ls "$r/packages" "$r/packages/claude-envoy/node_modules/@legion"
readlink -f "$r/packages/claude-envoy/node_modules/@legion/envoy-client"
