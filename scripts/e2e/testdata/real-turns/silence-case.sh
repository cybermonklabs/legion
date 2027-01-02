#!/bin/bash
set -euo pipefail
umask 077
pin=d7d2e97f787bf3c8d3c3c126726a505ffcf18b11
program_commit=${CASE_PROGRAM_COMMIT:-$pin}
[[ $program_commit =~ ^[a-f0-9]{40}$ ]]
out=/work/out/case
cd /work/src
[[ ${CASE_NAME:-} == silence-live && ${CASE_KIND:-} == system && ${CASE_PROGRAM:-} == omp &&
   ${CASE_COMMIT:-} == "$pin" && $(git rev-parse HEAD) == "$pin" && $(sed -n 1p /work/binaries/commit) == "$program_commit" ]]
[[ ${STAGING_RUN_TARGET:-scratch} == scratch ]]
export STAGING_RUN_TARGET=scratch HOME=/work/home BUN_INSTALL_CACHE_DIR=/work/tmp/bun
export MODEL_TOKEN_COMMAND=/work/bin/model-token
: "${MODEL_GATEWAY_URL:?set the isolated runner model gateway}"
export MODEL_GATEWAY_URL
export TMPDIR=/work/tmp/system
mkdir -p "$TMPDIR" "$out"
roles=architect
if [[ ${CASE_OBSERVATION:-} == converted-wake ]]; then
  roles='architect, planner'
fi
if [[ $program_commit != "$pin" ]]; then
  install -m 0755 /work/binaries/legion/preload/not-dumpable.ts /work/binaries/legion/bin/not-dumpable.ts
  sha256sum /work/binaries/legion/bin/not-dumpable.ts | tee "$out/worker-preload.sha256"
fi
printf 'acp_roles: [%s]\ncontroller: daemon\n' "$roles" >/work/silence-settings.yaml

python3 -I -c '
from pathlib import Path
source = Path("/work/src/scripts/e2e/agent-system.ts").read_text()
site = "await startDoors(cluster, kubectl, image, planned);"
assert source.count(site) == 1
source = source.replace(site, "await startDoors(cluster, kubectl, image, { ...planned, entries: await traceDoors(planned.entries) });")
source = source.replace("import {", "import { traceDoors } from \"/work/trace.ts\";\nimport {", 1)
Path("/work/src/scripts/e2e/agent-system.silence-live.ts").write_text(source)
'
bun install --frozen-lockfile
set +e
timeout --kill-after=60 18000 bun /work/src/scripts/e2e/agent-system.silence-live.ts \
  --program omp --binaries /work/binaries --settings /work/silence-settings.yaml \
  -- python3 -I /work/observe.py 2>&1 | tee "$out/case.log"
status=${PIPESTATUS[0]}
set -e
for system in "$TMPDIR"/agent-system.*; do
  [[ -d $system ]] || continue
  mkdir -p "$out/system/node" "$out/system/broker"
  cp -R "$system/logs" "$out/system/" 2>/dev/null || true
  cp -R "$system/node/logs" "$out/system/node/" 2>/dev/null || true
  for log in "$system"/broker/*.log; do [[ ! -f $log ]] || cp "$log" "$out/system/broker/"; done
done
case $status in
  0) verdict=PASS ;;
  1) verdict=FAIL ;;
  *) verdict=UNKNOWN ;;
esac
printf 'CASE-RESULT %s %s %s (exit %s)\n' "$CASE_NAME" "$CASE_PROGRAM" "$verdict" "$status"
exit "$status"
