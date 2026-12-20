#!/bin/bash
# INFRA-7437 throwaway: the loss lines each write logs on a real docs service (settlement, snapshot,
# named version, and an upload's seed for the two lossy export versions), built at the base without
# the cut (454ca430) and at the window head (bfbaecb9), in this pod (the export may not leave it).
# The goldens are the head's testdata/basebytes, the same at both commits. Prints ids and counts.
set -uo pipefail
D=/legion/scratch/tmp/i7437/spellonce
A=/legion/scratch/tmp/i7437/a4
L=/legion/scratch/tmp/i7437/build.lock
GOLDENS=/legion/scratch/tmp/i7437/head-bfbaecb9/packages/envoy/internal/dispatch/pmdoc/testdata/basebytes
printf '%s\n' 6462f464-6f80-41d8-a3cc-73f6f1fd5dce@v16 b0cd6730-9fbd-49fc-8ba9-d95433258a24@v1 > "$D/lossy.ids"
for tag in ${ZZ_TAGS:-base head}; do
  case $tag in
    base) E=/legion/scratch/tmp/i7437/base-454ca430/packages/envoy ;;
    head) E=/legion/scratch/tmp/i7437/head-bfbaecb9/packages/envoy ;;
  esac
  python3 - "$E" "$D" "$tag" <<'PY'
import json, sys
e, d, tag = sys.argv[1:]
json.dump({"Replace": {
    e + "/internal/dispatch/docs/zz_loss_lines_test.go": d + "/zz_loss_lines_test.go",
    e + "/internal/dispatch/pmdoc/zz_json.go": d + "/zz_json.go",
}}, open(f"{d}/overlay-loss-{tag}.json", "w"))
PY
  (cd "$E" && flock "$L" env GOWORK=off GOMAXPROCS=2 go test -c -overlay "$D/overlay-loss-$tag.json" -o "$D/loss-$tag.test" ./internal/dispatch/docs) || { echo "build $tag failed"; exit 1; }
  (cd "$E/internal/dispatch/docs" && flock "$L" python3 - "$D/loss-$tag.test" "$A/candidates.jsonl.gz" "$D/lossy.ids" "$GOLDENS" > "$D/loss-$tag.log" 2>&1 <<'PY'
import os, resource, subprocess, sys, time
start = time.time()
env = dict(os.environ, GOMAXPROCS="2", ZZ_EXPORT=sys.argv[2], ZZ_LOSSY=sys.argv[3], ZZ_GOLDENS=sys.argv[4],
           DISPATCH_TEST_DATABASE_URL=os.environ["LEGION_TEST_PG_DSN"])
code = subprocess.run([sys.argv[1], "-test.count=1", "-test.timeout=0", "-test.run", "^TestZZLossLines$"], env=env).returncode
print(f"ZZRUN exit={code} seconds={time.time()-start:.0f} maxrss_kib={resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss}", flush=True)
PY
  )
  rm -f -- "$D/loss-$tag.test"
  echo "== $tag"
  grep -E '^(ZZRUN|ZZGOLDENS|ZZSKIP|--- FAIL|FAIL|PASS|ok)' "$D/loss-$tag.log" | cut -c1-200 | head -20
  grep -c '^ZZLOSSLINES' "$D/loss-$tag.log"
done
for tag in base head; do grep '^ZZLOSSLINES' "$D/loss-$tag.log" | sort > "$D/loss-$tag.lines"; done
echo "== compare"
echo "base lines: $(wc -l < "$D/loss-base.lines") head lines: $(wc -l < "$D/loss-head.lines")"
echo "writes differing: $(diff "$D/loss-base.lines" "$D/loss-head.lines" | grep -c '^[<>]')"
for tag in base head; do
  awk -v t=$tag '{split($4,n,"="); k=$2; c[k]+=n[2]; w[k]++; if (n[2]>0) l[k]++} END {for (k in c) printf "%s %s writes=%d lossy=%d lines=%d\n", t, k, w[k], l[k], c[k]}' "$D/loss-$tag.lines" | sort
done
diff "$D/loss-base.lines" "$D/loss-head.lines" | grep '^[<>]' | awk '{print $1, $2, $3, $4}' | head -20
