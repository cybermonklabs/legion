#!/usr/bin/env bash
set -u
out=$1
workers=$2
mkdir -p "$out"
export out
one() {
  IFS='|' read -r name file settings <<<"$1"
  eval "export $settings"
  export DIFFERENT=$out/$name.different.jsonl
  bun test "./tests-window/$file.test.ts" >"$out/$name.txt" 2>&1
  echo "$(date -u +%H:%M:%S) $name ended with $?"
}
export -f one
{
  for check in "fault-beside|BESIDE=0" "fault-nearest|NEAREST=1" "fault-unseen|UNSEEN=1"; do
    echo "${check%%|*}|zz-live|PADS=30 FROM=61001 RUNS=6 ${check#*|} OPTS='[{\"N\":3,\"merge\":true},{\"N\":3,\"merge\":true,\"table\":true}]'"
  done
  for part in $(seq 0 "${LIVE_PARTS:-11}"); do
    from=$((62001 + part * 10))
    for pads in 30 0; do
      echo "live-three-$pads-$part|zz-live|PADS=$pads FROM=$from RUNS=8 OPTS='[{\"N\":3,\"merge\":true}]'"
      echo "live-six-$pads-$part|zz-live|PADS=$pads FROM=$from RUNS=4 OPTS='[{\"N\":6,\"agent\":true,\"merge\":true}]'"
      echo "live-table-$pads-$part|zz-live|PADS=$pads FROM=$from RUNS=8 OPTS='[{\"N\":3,\"merge\":true,\"table\":true}]'"
      echo "live-structure-$pads-$part|zz-live|PADS=$pads FROM=$from RUNS=8 OPTS='[{\"N\":3,\"calm\":true,\"structure\":0.5,\"merge\":true}]'"
    done
    for doc in first three head inner nested asks; do
      echo "pairs-$doc-$part|zz-pairs|DOC=$doc MERGE=1 PADS=24 PART=$part/12 EVERY=${PAIRS_EVERY:-7}"
      echo "undo-$doc-$part|zz-pairs|DOC=$doc MERGE=1 UNDO=1 PADS=24 PART=$part/12 EVERY=${UNDO_EVERY:-13}"
    done
  done
} | tr '\n' '\0' | xargs -0 -P "$workers" -I{} bash -c 'one "$1"' _ {}
bun speed/proof.ts "$out"
