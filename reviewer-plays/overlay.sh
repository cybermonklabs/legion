#!/bin/bash
# overlay.sh <from> <to> <dir>
cd /legion/scratch/tmp/reviewer
P="packages/envoy-client packages/claude-envoy packages/pi-envoy packages/pi-shared packages/contracts"
mapfile -t F < <(./jg.sh diff --name-only --diff-filter=d "$1" "$2" -- $P)
./jg.sh archive "$2" "${F[@]}" | tar -x -C "$3"
for f in $(./jg.sh diff --name-only --diff-filter=D "$1" "$2" -- $P); do rm -f "$3/$f"; done
echo "$3: ${#F[@]} files"
