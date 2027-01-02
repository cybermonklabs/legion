#!/usr/bin/env bash
# start-heap.sh <full commit> <log>. STATES is the runner's --input value without its name: the private object of production's largest documents' rows, with its generation and sha256.
set -u
here=$(cd "$(dirname "$0")" && pwd)
pack=$(tar -cz -C "$here" zz_t4_real_heap_test.go heap.sh | base64 -w0)
exec "${RUNNER:?}" --ref "$1" --input "states=${STATES:?}" --project "${PROJECT:?}" --cpus 4 --mem 16Gi --deadline 7200 --artifacts /work/out --out "$2" \
  --sh "d=\$(mktemp -d) && echo $pack | base64 -d | tar -xz -C \$d && bash \$d/heap.sh \$d"
