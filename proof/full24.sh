# Runs inside the Job: the whole timed test of c-lock-background, with production's row counts, on the processor that the check names.
set -uo pipefail
grep -m1 'model name' /proc/cpuinfo
grep -q 8481C /proc/cpuinfo || { echo 'NOT THE MACHINE'; exit 3; }
mkdir -p /work/out; echo "head $(git rev-parse HEAD) $(date -u +%FT%TZ)"
cd packages/envoy
LOCK_HOLDS_COPIES=1000 LOCK_HOLDS_REPEAT=3 go test -count=1 -tags testhooks -v -timeout 345m -run '^TestMeasureLockHolds$' ./internal/dispatch/docs 2>&1 | tee /work/out/output.log
code=$?; echo "=== full exit $code $(date -u +%FT%TZ)"; exit $code
