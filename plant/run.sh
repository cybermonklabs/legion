set -uo pipefail
root=$PWD
work=$(mktemp -d "${TMPDIR:-/work/tmp}/plant.XXXXXX") || exit 70
export PLANT_ROOT=$root PLANT_WORK=$work
(cd packages/envoy && go build -o $work/nats-server github.com/nats-io/nats-server/v2 && go build -tags natslive -o $work/catchuprig ./internal/catchup/catchuptest/cmd/catchuprig) || exit 71
$work/nats-server --version
/work/bin/rt-npm-cache bun install --frozen-lockfile > $work/install.log 2>&1 || { tail -20 $work/install.log; exit 72; }
(cd packages/contracts && bun scripts/gen-api.ts > $work/gen.log 2>&1) || { tail -20 $work/gen.log; exit 73; }
export LEGION_NATS_SERVER_BIN=$work/nats-server LEGION_CATCHUP_RIG_BIN=$work/catchuprig
unset LEGION_E2E
if [ "${1:-}" = probe ]; then shift; python3 plant/probe.py "$@"; elif [ "${1:-}" = parts ]; then shift; python3 plant/parts.py "$@"; else python3 plant/plant.py "$@"; fi
