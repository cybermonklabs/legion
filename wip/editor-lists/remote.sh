#!/usr/bin/env bash
# remote.sh <head commit> <sample|all> <tag> <cpus>
set -euo pipefail
exec "$LEGION_REMOTE_TEST" --ref "$1" --second-ref 3e0f77b897b1e1204231ab288a267e395f95dcbf \
  --input "bundle=legion/infra-10563-page-writer/bundle-1.tar.gz#1798861905941971@5d2e1eea90d8e3281743b6e3260a0780054aa6b2ed80e698039d7bb0c45d0e99" \
  --cpus "$4" --cpu-request "$(($4 * 3 / 4))" --mem "$(($4 * 5 / 2))Gi" --mem-request "$(($4 * 3 / 2))Gi" --work-disk 48Gi --artifacts /work/out/rows \
  --title "INFRA-10563 editor-lists: both writers on the $2 texts" --kind legion-pmdoc-writer-compare --expect-secs 3000 --out "$TMPDIR/el/remote-$3.log" --tail 90 \
  --sh "P=\$(mktemp -d) && tar -C \$P -xzf \$RT_INPUTS/bundle && bash \$P/both.sh $2 $4"
