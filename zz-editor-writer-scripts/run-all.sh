#!/usr/bin/env bash
# run-all.sh <head commit> <tag>: all texts, base against head, in one remote Job
set -uo pipefail
T=$TMPDIR/ew
for try in 1 2 3; do
  "$LEGION_REMOTE_TEST" --ref "$1" --second-ref 6204760017589826d12a6093ddf14f083da8ae8e --title "INFRA-10563 editor-writer: all texts" --input "bundle.tgz=$(cat $T/bundle.ref)" --artifacts /work/out/rows --cpus 16 --cpu-request 12 --mem 48Gi --work-disk 64Gi --out $T/remote-$2.log --tail 120 --sh 'b=$(mktemp -d) && tar -xzf "$RT_INPUTS/bundle.tgz" -C "$b" && head -200 "$b/all.jsonl" > "$b/smoke.jsonl" && bash "$b/both.sh" smoke 14 && echo SMOKE-DONE && wc -l "$b/all.jsonl" && bash "$b/both.sh" all 14' > $T/remote-$2.out 2>&1
  code=$?
  [ $code = 70 ] && grep -q 'handshake timeout\|refused the Job' $T/remote-$2.out || break
done
echo "exit $code"; grep -v '^$' $T/remote-$2.out | tail -70 | cut -c1-300
