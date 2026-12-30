#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git eb09e9fcb03ef0167f241ac4391e6b8eb5827834 && mkdir -p $W/main && git archive eb09e9fcb03ef0167f241ac4391e6b8eb5827834 | tar -x -C $W/main || echo "no main"
T='^TestTheDaemonStopsItsTaskConfirmationBeforeClosingItsStore$'
side() { local d=$2/packages/daemon/internal/daemon; sed -i -E 's/(stepRecordsWait *= *).*/\125 * time.Second/' $(grep -rlE 'stepRecordsWait *= ' $d | head -1); grep -rnE 'stepRecordsWait *= ' $d | head -2 | cut -c1-160; (cd $d && go test -vet=off -c -o $W/$1.test . ) || { echo "build failed $1"; return; }; mkdir -p $W/r-$1; seq $3 | (cd $d && xargs -P $4 -I{} sh -c "timeout 200 $W/$1.test -test.run '$T' -test.count=1 -test.v -test.timeout 150s > $W/r-$1/{} 2>&1 || touch $W/r-$1/{}.bad"); echo "$1: $3 runs, $4 at a time, failed $(ls $W/r-$1/*.bad 2>/dev/null | wc -l)"; }
show() { for b in $(ls $W/r-$1/*.bad 2>/dev/null | head -$2); do echo "---- $1 $b"; grep -aE '_test.go:[0-9]+: ' ${b%.bad} | head -4 | cut -c1-400; grep -aE '^\s*\{"time"' ${b%.bad} | cut -c1-520 | head -90; done; }
echo "== H1"; side h1 . 80 6; show h1 2
echo "== main"; side main $W/main 80 6; show main 1
echo "== a good run of H1"; for g in $(ls $W/r-h1 | grep -v bad | head -1); do grep -ac . $W/r-h1/$g; done
echo "== end"
