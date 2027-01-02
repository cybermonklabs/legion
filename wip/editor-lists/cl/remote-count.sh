#!/usr/bin/env bash
# remote-count.sh <commit> <tag> <cpus> <generation of sets-2>: runs count.sh at one commit on the cluster
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
exec "$LEGION_REMOTE_TEST" --ref "$1" \
  --input "sets=legion/infra-10563-editor-lists/sets-3.tar.gz#$4@$(sha256sum "$here/sets3.tar.gz" | cut -d' ' -f1)" \
  --cpus "$3" --cpu-request "$(($3 * 3 / 4))" --mem "$(($3 * 5 / 2))Gi" --mem-request "$(($3 * 3 / 2))Gi" --work-disk 48Gi --artifacts /work/out/rows \
  --title "INFRA-10563 editor-lists: lists that the page and the server write, at one commit" --kind legion-pmdoc-writer-compare --expect-secs 900 --out "$here/count-$2.log" --tail 40 \
  --sh "$(sed -e "s/JOBS/$3/" "$here/count.sh")"
