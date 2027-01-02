#!/bin/bash
# job.sh <name> <mode...>: writes controls/<name>.sh
set -e
cd /legion/scratch/tmp/rl/tenfold
{ cat <<'HEAD'
set +e
mkdir -p /work/tmp/out || exit 70
export LEGION_TEST_PG_DSN=${LEGION_TEST_PG_DSN:-$DISPATCH_TEST_DATABASE_URL}
echo "STEP|at $(git log -1 --format=%H)"; grep -m1 'model name' /proc/cpuinfo; df -h /pgdata | tail -1
HEAD
echo "echo $(gzip -9 <drive.py | base64 -w0) | base64 -d | gzip -d >/work/tmp/drive.py"
cat <<'BODY'
(cd packages/envoy && CGO_ENABLED=0 go build -tags testhooks -o /work/tmp/dispatch-after ./cmd/dispatch) || exit 70
export BIN=/work/tmp/dispatch-after OUT=/work/tmp/out
BODY
for m in "${@:2}"; do echo "echo 'STEP|drive.py $m'; python3 -I -u /work/tmp/drive.py $m; echo \"STEP|done, \$?\"; df -h /pgdata | tail -1"; done; } >../controls/$1.sh
bash -n ../controls/$1.sh && wc -c ../controls/$1.sh
