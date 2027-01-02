#!/usr/bin/env bash
# remote-head.sh <head commit> <sample|all> <tag> <cpus>
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
script=$(sed -e "s/TEXTS/$2/" -e "s/JOBS/$4/" "$here/head.sh")
exec "$LEGION_REMOTE_TEST" --ref "$1" \
  --input "bundle=legion/infra-10563-page-writer/bundle-1.tar.gz#1798861905941971@5d2e1eea90d8e3281743b6e3260a0780054aa6b2ed80e698039d7bb0c45d0e99" \
  --cpus "$4" --cpu-request "$(($4 * 3 / 4))" --mem "$(($4 * 5 / 2))Gi" --mem-request "$(($4 * 3 / 2))Gi" --work-disk 48Gi --artifacts /work/out/rows \
  --title "INFRA-10563 editor-lists: the page's writer on the $2 texts" --kind legion-pmdoc-writer-compare --expect-secs 3000 --out "$TMPDIR/el/remote-$3.log" --tail 90 \
  --sh "$script"
