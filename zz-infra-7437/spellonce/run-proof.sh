#!/bin/bash
# Runs INFRA-7437's one-spelling export proof at the workspace head over the candidate versions and
# the 1,000 seeded others, in this pod (the export may not leave it). Prints ids and counts only.
set -uo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-7437
D=/legion/scratch/tmp/i7437/spellonce
A=/legion/scratch/tmp/i7437/a4
L=/legion/scratch/tmp/i7437/build.lock
cd "$R/packages/envoy" || exit 1
flock "$L" env GOMAXPROCS=2 go test -c -overlay "$D/overlay.json" -o "$D/docs.test" ./internal/dispatch/docs || exit 1
cd "$R/packages/envoy/internal/dispatch/docs" || exit 1
for f in candidates others; do
  echo "== $f"
  flock "$L" python3 - "$D/docs.test" "$A/$f.jsonl.gz" > "$D/proof-$f.log" 2>&1 <<'PY'
import os, resource, subprocess, sys, time
start = time.time()
env = dict(os.environ, GOMAXPROCS="2", ZZ_EXPORT=sys.argv[2])
code = subprocess.run([sys.argv[1], "-test.count=1", "-test.timeout=0", "-test.run", "^TestZZOneSpellingPerTree$", "-test.v"], env=env).returncode
print(f"ZZRUN exit={code} seconds={time.time()-start:.0f} maxrss_kib={resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss}", flush=True)
PY
  grep -E '^(ZZSUMMARY|ZZRUN|ZZDIFF|ZZLINES|ZZFITTED|--- (PASS|FAIL))' "$D/proof-$f.log" | cut -c1-300 | head -40
done
